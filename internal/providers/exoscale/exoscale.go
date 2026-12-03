// Package exoscale 实现 Exoscale DNS API v2 服务。
//
// 认证方式：API Key + Secret Key，EXO2-HMAC-SHA256 签名（自实现，不依赖 egoscale）。
// 必填参数：--api-key，--secret-key。
// domain-id 为 UUID；先通过 GET /dns-domain 将 zone 名解析为 id 并缓存。
//
// API 文档：https://community.exoscale.com/reference/api/dns/
package exoscale

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 Exoscale API v2 默认基址（日内瓦区域）。
const defaultBaseURL = "https://api-ch-gva-2.exoscale.com/v2"

// Client Exoscale DNS API 客户端。
type Client struct {
	apiKey     string
	secretKey  string
	baseURL    string
	httpClient *http.Client

	mu          sync.Mutex
	domainCache map[string]string // zone 名（小写）-> domain UUID
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Exoscale 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey, secretKey string, opts ...Option) *Client {
	c := &Client{
		apiKey:      apiKey,
		secretKey:   secretKey,
		baseURL:     defaultBaseURL,
		httpClient:  httputil.NewHTTPClient(30 * time.Second),
		domainCache: make(map[string]string),
	}
	for _, opt := range opts {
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

// dnsDomain 表示 Exoscale DNS zone。
// JSON 可能使用 unicode-name 或 name。
type dnsDomain struct {
	ID          string `json:"id"`
	UnicodeName string `json:"unicode-name"`
	Name        string `json:"name"`
}

// zoneName 返回 zone 显示名（优先 unicode-name）。
func (d dnsDomain) zoneName() string {
	return cmp.Or(d.UnicodeName, d.Name)
}

// dnsRecord 表示 Exoscale DNS 记录；内容字段为 content。
type dnsRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录（POST /dns-domain/{id}/record）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, sub, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	domainID, err := c.resolveDomainID(ctx, zone)
	if err != nil {
		return err
	}

	name := recordAPIName(sub)
	payload, err := json.Marshal(map[string]any{
		"name":    name,
		"type":    record.Type,
		"content": record.Value,
		"ttl":     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := "/dns-domain/" + url.PathEscape(domainID) + "/record"
	slog.Debug("adding Exoscale DNS record", "module", "exoscale", "zone", zone, "name", name, "type", record.Type)
	_, err = c.doRequest(ctx, http.MethodPost, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Exoscale DNS record added", "module", "exoscale", "zone", zone, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT content/ttl）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	domainID, err := c.resolveDomainID(ctx, zone)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(map[string]any{
		"content": record.Value,
		"ttl":     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := "/dns-domain/" + url.PathEscape(domainID) + "/record/" + url.PathEscape(record.ID)
	slog.Debug("modifying Exoscale DNS record", "module", "exoscale", "zone", zone, "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodPut, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Exoscale DNS record modified", "module", "exoscale", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	domainID, err := c.resolveDomainID(ctx, zone)
	if err != nil {
		return err
	}

	path := "/dns-domain/" + url.PathEscape(domainID) + "/record/" + url.PathEscape(record.ID)
	slog.Debug("deleting Exoscale DNS record", "module", "exoscale", "zone", zone, "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	slog.Info("Exoscale DNS record deleted", "module", "exoscale", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录列表。
// fulldomain 为配置根域；解析 domain id 后列出记录并按 type 过滤，Name 拼为 FQDN。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	domainID, err := c.resolveDomainID(ctx, zone)
	if err != nil {
		return nil, err
	}

	path := "/dns-domain/" + url.PathEscape(domainID) + "/record"
	slog.Debug("querying Exoscale DNS records", "module", "exoscale", "zone", zone, "type", recordType)
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	records, err := parseDNSRecords(body)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && r.Type != recordType {
			continue
		}
		name := zone
		if r.Name != "" && r.Name != "@" {
			name = r.Name + "." + zone
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  name,
			Zone:  zone,
			Type:  r.Type,
			Value: r.Content,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolveZone 从记录名与 zone 提示拆出根域与子域名。
func (c *Client) resolveZone(_ context.Context, name, zoneHint string) (zone, sub string, err error) {
	zone, sub = domainutil.SplitDomain(name, zoneHint)
	if zone == "" {
		return "", "", fmt.Errorf("empty zone for %s", name)
	}
	return strings.ToLower(zone), sub, nil
}

// resolveDomainID 将 zone 名解析为 domain UUID（带缓存）。
func (c *Client) resolveDomainID(ctx context.Context, zone string) (string, error) {
	zone = strings.ToLower(strings.TrimSuffix(zone, "."))

	c.mu.Lock()
	if id, ok := c.domainCache[zone]; ok {
		c.mu.Unlock()
		return id, nil
	}
	c.mu.Unlock()

	body, err := c.doRequest(ctx, http.MethodGet, "/dns-domain", nil)
	if err != nil {
		return "", err
	}
	domains, err := parseDNSDomains(body)
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range domains {
		name := strings.ToLower(strings.TrimSuffix(d.zoneName(), "."))
		if name == "" || d.ID == "" {
			continue
		}
		c.domainCache[name] = d.ID
	}
	if id, ok := c.domainCache[zone]; ok {
		return id, nil
	}
	return "", fmt.Errorf("exoscale domain not found for %s", zone)
}

// parseDNSDomains 解析域名列表；兼容 {"dns-domains":[...]} 与裸数组。
func parseDNSDomains(body []byte) ([]dnsDomain, error) {
	var wrapped struct {
		Domains []dnsDomain `json:"dns-domains"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Domains != nil {
		return wrapped.Domains, nil
	}
	var arr []dnsDomain
	if err := json.Unmarshal(body, &arr); err != nil {
		return nil, fmt.Errorf("failed to decode dns domains: %w", err)
	}
	return arr, nil
}

// parseDNSRecords 解析记录列表；兼容 {"dns-domain-records":[...]} 与裸数组。
func parseDNSRecords(body []byte) ([]dnsRecord, error) {
	var wrapped struct {
		Records []dnsRecord `json:"dns-domain-records"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Records != nil {
		return wrapped.Records, nil
	}
	var arr []dnsRecord
	if err := json.Unmarshal(body, &arr); err != nil {
		return nil, fmt.Errorf("failed to decode dns records: %w", err)
	}
	return arr, nil
}

// recordAPIName 将内部子域名转为 API name；apex 的 "@" 转为空串。
func recordAPIName(sub string) string {
	if sub == "@" {
		return ""
	}
	return sub
}

// httpStatusError 表示 Exoscale API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("exoscale api error: status %d, body: %s", e.status, e.body)
}

// doRequest 执行带 EXO2-HMAC-SHA256 签名的 HTTP 请求。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	endpoint := c.baseURL + path
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	expiration := time.Now().UTC().Add(defaultReqExpire)
	if err := signRequest(req, c.apiKey, c.secretKey, expiration); err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("exoscale request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}
