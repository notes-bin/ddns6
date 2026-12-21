// Package godaddy 实现 GoDaddy DNS 的 ddns.DNSProvider。
//
// 使用 API Key/Secret；生产环境有频率限制，写操作经互斥锁串行化。
//
// 构造：NewClient(apiKey, apiSecret, opts…)。
package godaddy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// Client GoDaddy DNS API 客户端。
type Client struct {
	apiKey     string
	apiSecret  string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 保护记录 RMW（Add/Modify/Delete）并发安全
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 GoDaddy DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey, apiSecret string, options ...Option) *Client {
	client := &Client{
		apiKey:     apiKey,
		apiSecret:  apiSecret,
		baseURL:    "https://api.godaddy.com/v1",
		httpClient: httputil.NewHTTPClient(30 * time.Second),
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

// dnsRecord 表示 GoDaddy DNS 记录。
type dnsRecord struct {
	Data string `json:"data"`
	Name string `json:"name,omitempty"`
	Type string `json:"type,omitempty"`
	TTL  int    `json:"ttl,omitzero"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	subDomain, domain, err := c.getRootDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get root domain: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existingRecords, err := c.getRecords(ctx, domain, subDomain, record.Type)
	if err != nil {
		return fmt.Errorf("failed to get existing records: %w", err)
	}

	if slices.ContainsFunc(existingRecords, func(r dnsRecord) bool {
		return r.Data == record.Value
	}) {
		return nil
	}

	newRecord := dnsRecord{
		Data: record.Value,
		Type: record.Type,
		Name: subDomain,
		TTL:  ddns.RecordTTL(record.TTL),
	}
	newRecords := append(existingRecords, newRecord)

	return c.updateRecords(ctx, domain, subDomain, record.Type, newRecords)
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	subDomain, domain, err := c.getRootDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get root domain: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existingRecords, err := c.getRecords(ctx, domain, subDomain, record.Type)
	if err != nil {
		return fmt.Errorf("failed to get existing records: %w", err)
	}

	// record.ID 在 GoDaddy 中用作旧记录值匹配（无独立记录 ID）。
	i := slices.IndexFunc(existingRecords, func(r dnsRecord) bool {
		return r.Data == record.ID
	})
	if i < 0 {
		return fmt.Errorf("record not found")
	}
	existingRecords[i].Data = record.Value
	existingRecords[i].TTL = ddns.RecordTTL(record.TTL)

	return c.updateRecords(ctx, domain, subDomain, record.Type, existingRecords)
}

// DeleteRecord 删除 DNS 记录；record.ID 作为匹配值（GoDaddy 无 ID 概念）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	subDomain, domain, err := c.getRootDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get root domain: %w", err)
	}

	// 按值匹配删除指定类型记录
	rtype := record.Type
	if rtype == "" {
		rtype = "AAAA"
	}
	return c.deleteRecordsByValue(ctx, domain, subDomain, rtype, record.ID)
}

// deleteRecordsByValue 按值删除指定类型的记录。
func (c *Client) deleteRecordsByValue(ctx context.Context, domain, subDomain, rtype, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	existingRecords, err := c.getRecords(ctx, domain, subDomain, rtype)
	if err != nil {
		return fmt.Errorf("failed to get existing records: %w", err)
	}

	newRecords := slices.DeleteFunc(slices.Clone(existingRecords), func(r dnsRecord) bool {
		return r.Data == value
	})
	if len(newRecords) == len(existingRecords) {
		return nil // 未找到匹配值
	}
	if len(newRecords) == 0 {
		return c.deleteRecords(ctx, domain, subDomain, rtype)
	}
	return c.updateRecords(ctx, domain, subDomain, rtype, newRecords)
}

// GetRecords 查询 DNS 记录（列出 zone 下指定类型的全部记录）。
// 编排层传入的通常是根域，但即使传入 FQDN 也返回整区，由调用方按子域名过滤。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	_, domain, err := c.getRootDomain(ctx, fulldomain, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get root domain: %w", err)
	}

	// subDomain 为 "@" 时不带 name 路径，返回该类型在 zone 内的全部记录
	records, err := c.getRecords(ctx, domain, "@", recordType)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		// 构建完整记录名（含根域名），确保后续 DeleteRecord 能正确提取根域名
		recordName := domain
		if r.Name != "@" && r.Name != "" {
			recordName = r.Name + "." + domain
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.Data, // GoDaddy 无 ID 概念，用值作为标识
			Name:  recordName,
			Zone:  domain,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// getRecords 获取指定类型的记录。空 rtype 且 subDomain 为 @ 时列出 zone 全部记录。
func (c *Client) getRecords(ctx context.Context, domain, subDomain, rtype string) ([]dnsRecord, error) {
	var reqURL string
	switch {
	case rtype == "" && subDomain == "@":
		reqURL = fmt.Sprintf("%s/domains/%s/records", c.baseURL, url.PathEscape(domain))
	case subDomain == "@":
		reqURL = fmt.Sprintf("%s/domains/%s/records/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(rtype))
	default:
		reqURL = fmt.Sprintf("%s/domains/%s/records/%s/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(rtype), url.PathEscape(subDomain))
	}
	var records []dnsRecord
	err := c.makeRequest(ctx, "GET", reqURL, nil, &records)
	return records, err
}

// updateRecords 更新指定子域名的记录集。
func (c *Client) updateRecords(ctx context.Context, domain, subDomain, rtype string, records []dnsRecord) error {
	url := fmt.Sprintf("%s/domains/%s/records/%s/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(rtype), url.PathEscape(subDomain))
	body, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.makeRequest(ctx, "PUT", url, bytes.NewBuffer(body), nil)
}

// deleteRecords 删除指定子域名的全部记录。
func (c *Client) deleteRecords(ctx context.Context, domain, subDomain, rtype string) error {
	url := fmt.Sprintf("%s/domains/%s/records/%s/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(rtype), url.PathEscape(subDomain))
	return c.makeRequest(ctx, "DELETE", url, nil, nil)
}

// getRootDomain 解析根域名与子域名，返回 (subDomain, root)。
// 有 zoneHint 时直接拆分，跳过 API 探测。
func (c *Client) getRootDomain(ctx context.Context, domain, zoneHint string) (string, string, error) {
	if zoneHint != "" {
		root, sub := domainutil.SplitDomain(domain, zoneHint)
		return sub, root, nil
	}

	parts := strings.Split(domain, ".")
	for i := range len(parts) - 1 {
		h := strings.Join(parts[i+1:], ".")
		slog.Debug("probing GoDaddy root domain", "module", "godaddy", "domain", h)

		err := c.getDomain(ctx, h)
		if err == nil {
			subDomain := strings.Join(parts[:i+1], ".")
			slog.Info("GoDaddy root domain found", "module", "godaddy", "root", h, "subdomain", subDomain)
			return subDomain, h, nil
		}
		if !isGoDaddyNotFound(err) {
			return "", "", err
		}
	}

	// 兜底：完整域名即为根域名，使用 @ 表示 apex 记录
	err := c.getDomain(ctx, domain)
	if err == nil {
		return "@", domain, nil
	}
	if !isGoDaddyNotFound(err) {
		return "", "", err
	}

	return "", "", fmt.Errorf("could not find root domain for %s", domain)
}

// isGoDaddyNotFound 判断 getDomain 失败是否为 HTTP 404。
func isGoDaddyNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "status 404")
}

// getDomain 检查域名是否存在于 GoDaddy 账户。
func (c *Client) getDomain(ctx context.Context, domain string) error {
	url := fmt.Sprintf("%s/domains/%s", c.baseURL, url.PathEscape(domain))
	return c.makeRequest(ctx, "GET", url, nil, nil)
}

// makeRequest 向 GoDaddy API 发送 HTTP 请求。
func (c *Client) makeRequest(ctx context.Context, method, url string, body io.Reader, result any) error {
	slog.Debug("GoDaddy API request", "module", "godaddy", "method", method, "url", url)

	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", fmt.Sprintf("sso-key %s:%s", c.apiKey, c.apiSecret))
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Debug("GoDaddy API request failed", "module", "godaddy", "method", method, "url", url, "err", err)
		return err
	}
	defer resp.Body.Close()

	slog.Debug("GoDaddy API response", "module", "godaddy", "method", method, "status", resp.StatusCode)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, readErr := httputil.ReadBody(resp.Body)
		if readErr != nil {
			return fmt.Errorf("failed to read error response body: %w", readErr)
		}
		slog.Debug("GoDaddy API returned error status",
			"module", "godaddy",
			"method", method, "status", resp.StatusCode)
		return fmt.Errorf("http request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	if result != nil {
		if err := json.NewDecoder(httputil.LimitBody(resp.Body)).Decode(result); err != nil {
			return err
		}
	}

	return nil
}
