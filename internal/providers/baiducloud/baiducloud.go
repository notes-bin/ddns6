// Package baiducloud 实现百度云 DNS（BCD）API 服务。
//
// 认证方式：Access Key + Secret Key，使用 BCE（Baidu Cloud Engine）HMAC-SHA256 签名。
// 必填参数：--access-key、--secret-key。
// 删除备用路径对 zone/record ID 使用 url.PathEscape。
package baiducloud

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	urlpkg "net/url"
	"slices"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://bcd.baidubce.com"
)

// Client 百度云 DNS API 客户端。
type Client struct {
	accessKey  string
	secretKey  string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建百度云 DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(accessKey, secretKey string, options ...Option) *Client {
	c := &Client{
		accessKey:  accessKey,
		secretKey:  secretKey,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(10 * time.Second),
	}
	for _, opt := range options {
		opt(c)
	}
	return c
}

// WithBaseURL 设置自定义 API 地址（测试用）。
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		c.baseURL = strings.TrimSuffix(baseURL, "/")
	}
}

// WithHTTPClient 设置自定义 HTTP 客户端。
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// dnsRecord 百度云 DNS 记录。
type dnsRecord struct {
	RecordID string `json:"recordId,omitempty"`
	Domain   string `json:"domain"`
	RDType   string `json:"rdtype"`
	TTL      int    `json:"ttl,omitzero"`
	RData    string `json:"rdata"`
	View     string `json:"view"`
	ZoneName string `json:"zoneName"`
}

// baiduListResponse 为 resolve/list 接口响应。
type baiduListResponse struct {
	Result     []dnsRecord `json:"result"`
	TotalCount int         `json:"totalCount"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	rootDomain, subDomain := splitDomain(record.Name, record.Zone)

	payload := map[string]any{
		"domain":   subDomain,
		"rdType":   record.Type,
		"rdata":    record.Value,
		"ttl":      ddns.RecordTTL(record.TTL),
		"zoneName": rootDomain,
	}

	url := c.baseURL + "/v1/domain/resolve/add"
	slog.Debug("adding BaiduCloud DNS record", "module", "baiducloud", "zone", rootDomain, "domain", subDomain, "type", record.Type)

	_, err := c.request(ctx, http.MethodPost, url, payload)
	if err != nil {
		return err
	}

	slog.Info("BaiduCloud DNS record added successfully", "module", "baiducloud", "zone", rootDomain, "domain", subDomain, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录。
// 更新前会查询现有记录以获取 view（解析线路）字段。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	rootDomain, subDomain := splitDomain(record.Name, record.Zone)

	var recordView string
	listPayload := map[string]any{"domain": rootDomain, "pageNum": 1, "pageSize": 1000}
	raw, listErr := c.request(ctx, http.MethodPost, c.baseURL+"/v1/domain/resolve/list", listPayload)
	if listErr != nil {
		return fmt.Errorf("baiducloud list records before modify failed: %w", listErr)
	}
	var listResp baiduListResponse
	if err := json.Unmarshal(raw, &listResp); err != nil {
		return fmt.Errorf("baiducloud decode list response failed: %w", err)
	}
	if i := slices.IndexFunc(listResp.Result, func(r dnsRecord) bool {
		return r.RecordID == record.ID
	}); i >= 0 {
		recordView = listResp.Result[i].View
	}

	payload := map[string]any{
		"recordId": record.ID,
		"domain":   subDomain,
		"rdType":   record.Type,
		"rdata":    record.Value,
		"ttl":      ddns.RecordTTL(record.TTL),
		"zoneName": rootDomain,
		"view":     recordView,
	}

	url := c.baseURL + "/v1/domain/resolve/edit"
	slog.Debug("modifying BaiduCloud DNS record", "module", "baiducloud", "zone", rootDomain, "record_id", record.ID)

	_, err := c.request(ctx, http.MethodPost, url, payload)
	if err != nil {
		return err
	}

	slog.Info("BaiduCloud DNS record modified successfully", "module", "baiducloud", "zone", rootDomain, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
// 优先 POST 风格接口，失败时回退 RESTful 删除路径。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	rootDomain, _ := splitDomain(record.Name, record.Zone)

	payload := map[string]any{
		"recordId": record.ID,
		"zoneName": rootDomain,
	}

	url := c.baseURL + "/v1/domain/resolve/delete"
	slog.Debug("deleting BaiduCloud DNS record", "module", "baiducloud", "zone", rootDomain, "record_id", record.ID)

	_, err := c.request(ctx, http.MethodPost, url, payload)
	if err != nil {
		slog.Warn("BaiduCloud delete via POST failed, trying alternative endpoint",
			"module", "baiducloud", "error", err)

		altURL := fmt.Sprintf("%s/v1/dns/zone/%s/record/%s", c.baseURL, urlpkg.PathEscape(rootDomain), urlpkg.PathEscape(record.ID))
		_, err2 := c.request(ctx, http.MethodDelete, altURL, nil)
		if err2 != nil {
			return fmt.Errorf("baiducloud delete record failed: primary: %w, fallback: %w", err, err2)
		}
	}

	slog.Info("BaiduCloud DNS record deleted successfully", "module", "baiducloud", "zone", rootDomain, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 zone 下 resolve/list 返回的记录，再按类型过滤）。
// fulldomain 已是配置根域，整段作为 zone，不经 SplitDomain 取末两段。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneName := strings.ToLower(strings.TrimSuffix(fulldomain, "."))

	payload := map[string]any{
		"domain":   zoneName,
		"pageNum":  1,
		"pageSize": 1000,
	}

	url := c.baseURL + "/v1/domain/resolve/list"
	slog.Debug("querying BaiduCloud DNS records", "module", "baiducloud", "zone", zoneName)

	resp, err := c.request(ctx, http.MethodPost, url, payload)
	if err != nil {
		return nil, err
	}

	var listResp baiduListResponse
	if err := json.Unmarshal(resp, &listResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(listResp.Result))
	for _, r := range listResp.Result {
		if r.RDType != recordType {
			continue
		}
		recordName := zoneName
		if r.Domain != "@" && r.Domain != "" {
			recordName = r.Domain + "." + zoneName
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.RecordID,
			Name:  recordName,
			Zone:  zoneName,
			Type:  recordType,
			Value: r.RData,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// request 执行 BCE 签名 HTTP 请求并返回响应体。
func (c *Client) request(ctx context.Context, method, url string, payload any) ([]byte, error) {
	var bodyBytes []byte
	var err error
	if payload != nil {
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal payload: %w", err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Content-Type 须在签名前设置，BCE 规范将其纳入 canonical headers
	req.Header.Set("Content-Type", "application/json")

	c.signRequest(req, bodyBytes)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("baiducloud api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("baiducloud api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}

// signRequest 为请求添加 BCE v1 认证签名。
//
// 遵循百度云 BCE 签名规范：https://cloud.baidu.com/doc/Reference/s/Njwvz1wot
// 与 ddns-go 的 BaiduSigner 对齐，不包含 body hash。
func (c *Client) signRequest(req *http.Request, body []byte) {
	expirationSeconds := "1800"
	timestamp := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	authStringPrefix := fmt.Sprintf("bce-auth-v1/%s/%s/%s", c.accessKey, timestamp, expirationSeconds)

	canonicalURI := req.URL.Path

	req.Header.Set("x-bce-date", timestamp)
	signedHeaders := "host;x-bce-date"
	canonicalHost := cmp.Or(req.URL.Host, defaultBaseURL[8:])
	canonicalHeaders := fmt.Sprintf("host:%s\nx-bce-date:%s", canonicalHost, timestamp)
	canonicalQuery := ""

	canonicalRequest := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
		req.Method, canonicalURI, canonicalQuery, canonicalHeaders, signedHeaders)

	sum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := fmt.Sprintf("%s\n%s", authStringPrefix, hex.EncodeToString(sum[:]))

	mac := hmac.New(sha256.New, []byte(c.secretKey))
	mac.Write([]byte(authStringPrefix))
	signingKey := mac.Sum(nil)

	mac = hmac.New(sha256.New, signingKey)
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))

	authorization := fmt.Sprintf("%s/%s/%s", authStringPrefix, signedHeaders, signature)
	req.Header.Set("Authorization", authorization)
}

// splitDomain 将完整域名拆为根域名与子域名标签。
// rootDomain 为已知根域名（来自 --domain），为空时从 Name 推导。
func splitDomain(fulldomain, rootDomain string) (string, string) {
	return domainutil.SplitDomain(fulldomain, rootDomain)
}
