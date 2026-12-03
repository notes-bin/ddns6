// Package vultr 实现 Vultr DNS API 服务。
//
// 认证方式：API Key（Bearer Token）。
// 必填参数：--api-key。
// 使用 RESTful JSON API；域名与记录 ID 路径段经 url.PathEscape 转义。
package vultr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://api.vultr.com/v2"
)

// Client Vultr DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Vultr DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(10 * time.Second),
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

// domainRecord 表示 Vultr DNS 记录（API 返回字段）。
type domainRecord struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

// createRecordBody 创建 DNS 记录请求体（不含 id）。
type createRecordBody struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
// apex（SplitDomain 得到 "@"）时，请求 name 使用空字符串。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := domainutil.SplitDomain(record.Name, record.Zone)
	name := subDomain
	if name == "@" {
		name = ""
	}

	body, err := json.Marshal(createRecordBody{
		Type: record.Type,
		Name: name,
		Data: record.Value,
		TTL:  ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	reqURL := fmt.Sprintf("%s/domains/%s/records", c.baseURL, url.PathEscape(domain))
	slog.Debug("adding Vultr DNS record", "module", "vultr", "domain", domain, "type", record.Type)

	_, err = c.doRequest(ctx, http.MethodPost, reqURL, body)
	if err != nil {
		return err
	}

	slog.Info("Vultr DNS record added successfully", "module", "vultr", "domain", domain, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PATCH data/ttl）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, _ := domainutil.SplitDomain(record.Name, record.Zone)

	payload := map[string]any{
		"data": record.Value,
		"ttl":  ddns.RecordTTL(record.TTL),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	reqURL := fmt.Sprintf("%s/domains/%s/records/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(record.ID))
	slog.Debug("modifying Vultr DNS record", "module", "vultr", "domain", domain, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodPatch, reqURL, body)
	if err != nil {
		return err
	}

	slog.Info("Vultr DNS record modified successfully", "module", "vultr", "domain", domain, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, _ := domainutil.SplitDomain(record.Name, record.Zone)

	reqURL := fmt.Sprintf("%s/domains/%s/records/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(record.ID))
	slog.Debug("deleting Vultr DNS record", "module", "vultr", "domain", domain, "record_id", record.ID)

	_, err := c.doRequest(ctx, http.MethodDelete, reqURL, nil)
	if err != nil {
		return err
	}

	slog.Info("Vultr DNS record deleted successfully", "module", "vultr", "domain", domain, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 domain 下全部记录后按类型过滤；路径经 PathEscape）。
// fulldomain 已是配置根域，整段作为注册 domain，不经 SplitDomain 取末两段。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))

	reqURL := fmt.Sprintf("%s/domains/%s/records", c.baseURL, url.PathEscape(domain))
	slog.Debug("querying Vultr DNS records", "module", "vultr", "domain", domain, "type", recordType)

	respBody, err := c.doRequest(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}

	var apiResult struct {
		Records []domainRecord `json:"records"`
	}
	if err := json.Unmarshal(respBody, &apiResult); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(apiResult.Records))
	for _, r := range apiResult.Records {
		if recordType != "" && r.Type != recordType {
			continue
		}

		// 构建完整记录名（含根域名），确保后续 DeleteRecord 能正确提取根域名
		recordName := domain
		if r.Name != "@" && r.Name != "" {
			recordName = r.Name + "." + domain
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  recordName,
			Zone:  domain,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// setAuth 设置 Bearer Token 认证头。
func (c *Client) setAuth(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
}

// doRequest 执行 Bearer 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, reqURL string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error

	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, bytes.NewBuffer(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	c.setAuth(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vultr api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("vultr api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}
