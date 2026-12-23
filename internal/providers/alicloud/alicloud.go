// Package alicloud 实现阿里云 DNS（Alibaba Cloud DNS）的 ddns.DNSProvider。
//
// 通过 OpenAPI 对域名记录做查询与增删改；支持签名 V3（默认，ACS3-HMAC-SHA256）与 V1（HMAC-SHA1）。
//
// 构造：NewClient(accessKeyID, accessKeySecret, opts…)。可选 WithSignVersion。
package alicloud

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// Client 阿里云 DNS API 客户端。
type Client struct {
	accessKeyID     string
	accessKeySecret string
	baseURL         string
	httpClient      *http.Client
	signVersion     string // 签名版本："v1"（HMAC-SHA1）或 "v3"（默认，ACS3-HMAC-SHA256）
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建阿里云 DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制），签名版本默认 v3。
func NewClient(accessKeyID, accessKeySecret string, options ...Option) *Client {
	client := &Client{
		accessKeyID:     accessKeyID,
		accessKeySecret: accessKeySecret,
		baseURL:         "https://alidns.aliyuncs.com/",
		httpClient:      httputil.NewHTTPClient(30 * time.Second),
		signVersion:     "v3",
	}

	for _, option := range options {
		option(client)
	}

	return client
}

// WithBaseURL 设置自定义 API 地址（测试用）。
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		c.baseURL = baseURL
	}
}

// WithHTTPClient 设置自定义 HTTP 客户端。
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// WithSignVersion 设置签名版本："v1"（HMAC-SHA1）或 "v3"（默认，ACS3-HMAC-SHA256）。
func WithSignVersion(version string) Option {
	return func(c *Client) {
		c.signVersion = version
	}
}

// dnsRecord 表示阿里云 DNS 记录。
type dnsRecord struct {
	RecordID string `json:"RecordId"`
	Domain   string `json:"DomainName"`
	RR       string `json:"RR"`
	Type     string `json:"Type"`
	Value    string `json:"Value"`
	TTL      int    `json:"TTL"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain, err := c.getRootDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get root domain: %w", err)
	}

	params := map[string]string{
		"Action":     "AddDomainRecord",
		"DomainName": domain,
		"RR":         subDomain,
		"Type":       record.Type,
		"Value":      record.Value,
		"TTL":        fmt.Sprintf("%d", ddns.RecordTTL(record.TTL)),
		"RecordLine": "default",
	}

	_, err = c.makeRequest(ctx, params)
	return err
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	_, subDomain, err := c.getRootDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get root domain: %w", err)
	}

	params := map[string]string{
		"Action":   "UpdateDomainRecord",
		"RecordId": record.ID,
		"RR":       subDomain,
		"Type":     record.Type,
		"Value":    record.Value,
		"TTL":      fmt.Sprintf("%d", ddns.RecordTTL(record.TTL)),
	}

	_, err = c.makeRequest(ctx, params)
	return err
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	params := map[string]string{
		"Action":   "DeleteDomainRecord",
		"RecordId": record.ID,
	}

	_, err := c.makeRequest(ctx, params)
	return err
}

// GetRecords 查询 DNS 记录。
// 根域名（subDomain 为 "@"）时不传 RRKeyWord，列出该域下指定类型的全部记录；
// 有明确子域名时再按 RR 过滤（API 的 RRKeyWord 为模糊匹配，客户端再精确比对）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain, subDomain, err := c.getRootDomain(ctx, fulldomain, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get root domain: %w", err)
	}

	const (
		pageSize = 500
		maxPages = 1000
	)
	records := make([]ddns.RecordInfo, 0)
	for page := 1; page <= maxPages; page++ {
		params := map[string]string{
			"Action":      "DescribeDomainRecords",
			"DomainName":  domain,
			"TypeKeyWord": recordType,
			"PageNumber":  strconv.Itoa(page),
			"PageSize":    strconv.Itoa(pageSize),
		}
		// 有明确的子域名时才传 RRKeyWord 过滤
		// subDomain 为 "@" 表示根域名（getRootDomain 的兜底返回值），
		// 此时不传 RRKeyWord 可获取该域名下所有记录
		if subDomain != "@" {
			params["RRKeyWord"] = subDomain
		}

		resp, err := c.makeRequest(ctx, params)
		if err != nil {
			return nil, err
		}

		var result struct {
			TotalCount    int `json:"TotalCount"`
			DomainRecords struct {
				Record []dnsRecord `json:"Record"`
			} `json:"DomainRecords"`
		}
		if err := json.Unmarshal(resp, &result); err != nil {
			return nil, err
		}

		for _, r := range result.DomainRecords.Record {
			// 客户端精确匹配 RR（API 的 RRKeyWord 是模糊匹配）
			// subDomain 为 "@" 时跳过此过滤以展示所有记录
			if subDomain != "@" && subDomain != "" && r.RR != subDomain {
				continue
			}
			if recordType != "" && !strings.EqualFold(r.Type, recordType) {
				continue
			}
			recordName := domain
			if r.RR != "" && r.RR != "@" {
				recordName = r.RR + "." + domain
			}
			records = append(records, ddns.RecordInfo{
				ID:    r.RecordID,
				Name:  recordName,
				Zone:  domain,
				Type:  r.Type,
				Value: r.Value,
				TTL:   r.TTL,
			})
		}
		if len(result.DomainRecords.Record) < pageSize {
			return records, nil
		}
		if result.TotalCount > 0 && page*pageSize >= result.TotalCount {
			return records, nil
		}
	}
	return nil, fmt.Errorf("alicloud: pagination exceeded maxPages=%d for %s", maxPages, domain)
}

// getDomainRecord 查询单条 DNS 记录详情。
func (c *Client) getDomainRecord(ctx context.Context, fulldomain, recordID string) (*dnsRecord, error) {
	params := map[string]string{
		"Action":   "DescribeDomainRecordInfo",
		"RecordId": recordID,
	}

	resp, err := c.makeRequest(ctx, params)
	if err != nil {
		return nil, err
	}

	var record dnsRecord
	if err := json.Unmarshal(resp, &record); err != nil {
		return nil, err
	}

	return &record, nil
}

// getRootDomain 逐级探测账户内根域名，返回根域名与主机记录（RR）。
// 有 zoneHint 时直接拆分；否则按 ZoneCandidates 从长到短调用 DescribeDomainRecords。
func (c *Client) getRootDomain(ctx context.Context, domain, zoneHint string) (string, string, error) {
	if zoneHint != "" {
		root, sub := domainutil.SplitDomain(domain, zoneHint)
		return root, sub, nil
	}

	for _, candidate := range domainutil.ZoneCandidates(domain) {
		slog.Debug("probing Alibaba root domain", "module", "alicloud", "domain", candidate)

		params := map[string]string{
			"Action":     "DescribeDomainRecords",
			"DomainName": candidate,
		}

		_, err := c.makeRequest(ctx, params)
		if err != nil {
			if isAliyunDomainMissing(err) {
				continue
			}
			return "", "", err
		}

		// 请求成功即表示该域名在账户中（含 TotalCount==0 的空 zone）
		_, subDomain := domainutil.SplitDomain(domain, candidate)
		slog.Info("Alibaba root domain found", "module", "alicloud", "root", candidate, "subdomain", subDomain)
		return candidate, subDomain, nil
	}

	// 兜底：完整域名即为根域名，使用 @ 表示记录主机名
	return domain, "@", nil
}

// isAliyunDomainMissing 判断探测失败是否仅为「域名不在账户中」。
func isAliyunDomainMissing(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "invaliddomainname") ||
		strings.Contains(msg, "domain not exist") ||
		strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "domainrecordnotbelongtouser")
}

// makeRequest 根据 signVersion 选择签名方式发起认证请求。
func (c *Client) makeRequest(ctx context.Context, params map[string]string) ([]byte, error) {
	if c.signVersion == "v3" {
		return c.makeV3Request(ctx, params)
	}
	return c.makeV1Request(ctx, params)
}

// makeV1Request 使用 V1 签名（HMAC-SHA1）发起认证请求。
//
// 签名方式：所有参数放入查询字符串，对整个查询字符串进行 HMAC-SHA1 签名，
// 签名结果附加在 URL 末尾。
func (c *Client) makeV1Request(ctx context.Context, params map[string]string) ([]byte, error) {
	action := params["Action"]
	slog.Debug("Alibaba Cloud API request", "module", "alicloud", "action", action)

	// 复制参数避免污染调用方 map
	reqParams := make(map[string]string, len(params)+8)
	maps.Copy(reqParams, params)
	reqParams["Format"] = "JSON"
	reqParams["Version"] = "2015-01-09"
	reqParams["AccessKeyId"] = c.accessKeyID
	reqParams["SignatureMethod"] = "HMAC-SHA1"
	reqParams["Timestamp"] = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	reqParams["SignatureVersion"] = "1.0"
	reqParams["SignatureNonce"] = fmt.Sprintf("%d", time.Now().UnixNano())

	var queryParts []string
	for _, k := range slices.Sorted(maps.Keys(reqParams)) {
		queryParts = append(queryParts, fmt.Sprintf("%s=%s", k, url.QueryEscape(reqParams[k])))
	}
	queryString := strings.Join(queryParts, "&")

	stringToSign := fmt.Sprintf("GET&%%2F&%s", url.QueryEscape(queryString))
	mac := hmac.New(sha1.New, []byte(c.accessKeySecret+"&"))
	mac.Write([]byte(stringToSign))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	signature = url.QueryEscape(signature)

	// 不记录完整 URL，以免泄露签名与 AccessKeyId
	fullURL := fmt.Sprintf("%s?%s&Signature=%s", c.baseURL, queryString, signature)

	req, err := http.NewRequestWithContext(ctx, "GET", fullURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Debug("Alibaba Cloud API request failed", "module", "alicloud", "action", action, "err", httputil.ErrForLog(err))
		return nil, httputil.WrapRequestError("alicloud api request failed", err)
	}
	defer resp.Body.Close()

	slog.Debug("Alibaba Cloud API response", "module", "alicloud", "action", action, "status", resp.StatusCode)

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		slog.Debug("Alibaba Cloud API returned non-200 status",
			"module", "alicloud",
			"action", action, "status", resp.StatusCode, "body", truncateString(string(body), 200))
		return nil, fmt.Errorf("api request failed with status %d, body: %s", resp.StatusCode, truncateString(string(body), 200))
	}

	var apiError struct {
		Message string `json:"Message"`
	}
	if err := json.Unmarshal(body, &apiError); err == nil && apiError.Message != "" {
		slog.Debug("Alibaba Cloud API business error",
			"module", "alicloud",
			"action", action, "message", apiError.Message)
		return nil, fmt.Errorf("api error: %s", apiError.Message)
	}

	return body, nil
}

// makeV3Request 使用 V3 签名（ACS3-HMAC-SHA256）发起认证请求。
//
// 签名方式：参数中的 Action 作为 x-acs-action 头，Version 作为 x-acs-version 头，
// 其余参数放入查询字符串，使用 HMAC-SHA256 对整个请求进行签名，
// 签名结果放在 Authorization 头中。
func (c *Client) makeV3Request(ctx context.Context, params map[string]string) ([]byte, error) {
	action := params["Action"]
	if action == "" {
		return nil, fmt.Errorf("makev3request: missing 'action' parameter")
	}
	slog.Debug("Alibaba Cloud API V3 request", "module", "alicloud", "action", action)

	u, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base url: %w", err)
	}

	headers := map[string]string{
		"x-acs-action":  action,
		"x-acs-version": "2015-01-09",
	}

	// Action/Version 走请求头，其余参数进查询串
	queryParams := make(map[string]string, len(params))
	for k, v := range params {
		switch k {
		case "Action":
		case "Version":
			headers["x-acs-version"] = v
		default:
			queryParams[k] = v
		}
	}

	v3Req := &V3Request{
		accessKeyID:     c.accessKeyID,
		accessKeySecret: c.accessKeySecret,
		Method:          "GET",
		Scheme:          u.Scheme,
		Host:            u.Host,
		Path:            u.Path,
		QueryParams:     queryParams,
		Headers:         headers,
	}

	httpReq, err := SignV3(ctx, v3Req)
	if err != nil {
		return nil, fmt.Errorf("failed to sign request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		slog.Debug("Alibaba Cloud API V3 request failed", "module", "alicloud", "action", action, "err", err)
		return nil, err
	}
	defer resp.Body.Close()

	slog.Debug("Alibaba Cloud API V3 response", "module", "alicloud", "action", action, "status", resp.StatusCode)

	if resp.StatusCode != http.StatusOK {
		body, readErr := httputil.ReadBody(resp.Body)
		if readErr != nil {
			return nil, fmt.Errorf("failed to read error response body: %w", readErr)
		}
		slog.Debug("Alibaba Cloud API V3 returned non-200 status",
			"module", "alicloud",
			"action", action, "status", resp.StatusCode, "body", truncateString(string(body), 200))
		return nil, fmt.Errorf("api request failed with status %d, body: %s", resp.StatusCode, truncateString(string(body), 200))
	}

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}

	// 检查 API 业务错误
	var apiError struct {
		Message string `json:"Message"`
	}
	if err := json.Unmarshal(body, &apiError); err == nil && apiError.Message != "" {
		slog.Debug("Alibaba Cloud API V3 business error",
			"module", "alicloud",
			"action", action, "message", apiError.Message)
		return nil, fmt.Errorf("api error: %s", apiError.Message)
	}

	return body, nil
}

// truncateString 截断字符串到指定长度，用于日志中避免泄露完整响应。
func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
