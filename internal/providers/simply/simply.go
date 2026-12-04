// Package simply 实现 Simply.com DNS 的 ddns.DNSProvider。
//
// 使用 API v2（https://api.simply.com/2），HTTP Basic（账号名 + API Key）。
// 记录路径为 my/products/{domain}/dns/records。
//
// apex 相对名使用 "@"。--domain 应对齐面板中的产品/域名对象名。
//
// 构造：NewClient(account, apiKey, opts…)。
package simply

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
	defaultBaseURL = "https://api.simply.com/2"
)

// Client Simply.com DNS API 客户端。
type Client struct {
	account    string
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Simply.com DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(account, apiKey string, opts ...Option) *Client {
	c := &Client{
		account:    account,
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

// dnsRecord 表示 Simply.com DNS 记录（API 返回字段）。
// record_id 为数字，用 json.Number 兼容数字与带引号数字两种形式。
type dnsRecord struct {
	RecordID json.Number `json:"record_id"`
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Data     string      `json:"data"`
	TTL      int         `json:"ttl"`
	Priority int         `json:"priority"`
}

// recordBody 为创建/更新记录的请求体。
type recordBody struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Data     string `json:"data"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
}

// recordsURL 返回 zone 下记录集合的 URL（末尾斜杠与官方示例一致）。
func (c *Client) recordsURL(zone string) string {
	return fmt.Sprintf("%s/my/products/%s/dns/records/", c.baseURL, url.PathEscape(zone))
}

// recordURL 返回单条记录的 URL。
func (c *Client) recordURL(zone, id string) string {
	return c.recordsURL(zone) + url.PathEscape(id) + "/"
}

// buildBody 将 RecordInfo 转为请求体；apex 使用 "@"。
func buildBody(record ddns.RecordInfo) (zone string, body []byte, err error) {
	zone, sub := domainutil.SplitDomain(record.Name, record.Zone)
	body, err = json.Marshal(recordBody{
		Name: sub,
		Type: record.Type,
		Data: record.Value,
		TTL:  ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to marshal record: %w", err)
	}
	return zone, body, nil
}

// AddRecord 添加 DNS 记录（POST）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, body, err := buildBody(record)
	if err != nil {
		return err
	}
	slog.Debug("adding Simply DNS record", "module", "simply", "zone", zone, "type", record.Type)

	if _, err := c.doRequest(ctx, http.MethodPost, c.recordsURL(zone), body); err != nil {
		return err
	}
	slog.Info("Simply DNS record added successfully", "module", "simply", "zone", zone, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT 整条记录）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("simply: record id is required to modify a record")
	}
	zone, body, err := buildBody(record)
	if err != nil {
		return err
	}
	slog.Debug("modifying Simply DNS record", "module", "simply", "zone", zone, "record_id", record.ID)

	if _, err := c.doRequest(ctx, http.MethodPut, c.recordURL(zone, record.ID), body); err != nil {
		return err
	}
	slog.Info("Simply DNS record modified successfully", "module", "simply", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("simply: record id is required to delete a record")
	}
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	slog.Debug("deleting Simply DNS record", "module", "simply", "zone", zone, "record_id", record.ID)

	if _, err := c.doRequest(ctx, http.MethodDelete, c.recordURL(zone, record.ID), nil); err != nil {
		return err
	}
	slog.Info("Simply DNS record deleted successfully", "module", "simply", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 zone 下全部记录后按类型过滤）。
// fulldomain 已是配置根域，整段作为 zone，不经 SplitDomain 取末两段。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	slog.Debug("querying Simply DNS records", "module", "simply", "zone", zone, "type", recordType)

	respBody, err := c.doRequest(ctx, http.MethodGet, c.recordsURL(zone), nil)
	if err != nil {
		return nil, err
	}

	var apiResult struct {
		Records []dnsRecord `json:"records"`
	}
	if err := json.Unmarshal(respBody, &apiResult); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(apiResult.Records))
	for _, r := range apiResult.Records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		// 构建完整记录名（含根域名），确保后续 Delete/Modify 能正确提取根域名
		recordName := zone
		if r.Name != "@" && r.Name != "" {
			recordName = r.Name + "." + zone
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.RecordID.String(),
			Name:  recordName,
			Zone:  zone,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// doRequest 执行 Basic 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, reqURL string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.account, c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("simply api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("simply api error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(respBody)))
	}
	return respBody, nil
}
