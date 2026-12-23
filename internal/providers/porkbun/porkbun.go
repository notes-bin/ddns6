// Package porkbun 实现 Porkbun DNS API v3 的 ddns.DNSProvider。
//
// API Key/Secret 写入 JSON 请求体；GetRecords 用 retrieve/{domain} 列出整区后再按类型过滤。
//
// 构造：NewClient(apiKey, secretAPIKey, opts…)。
package porkbun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	urlpkg "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://api.porkbun.com/api/json/v3/dns"
)

// Client Porkbun DNS API 客户端。
type Client struct {
	apiKey       string
	secretAPIKey string
	baseURL      string
	httpClient   *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Porkbun DNS 客户端。
func NewClient(apiKey, secretAPIKey string, options ...Option) *Client {
	c := &Client{
		apiKey:       apiKey,
		secretAPIKey: secretAPIKey,
		baseURL:      defaultBaseURL,
		httpClient:   httputil.NewHTTPClient(10 * time.Second),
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

// dnsRecord 表示 Porkbun DNS 记录；API 的 TTL 字段为字符串（如 "600"）。
type dnsRecord struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Type    string `json:"type,omitempty"`
	Content string `json:"content"`
	TTL     string `json:"ttl,omitempty"`
}

// apiResponse 表示 Porkbun API 通用响应。
type apiResponse struct {
	Status  string      `json:"status"`
	Records []dnsRecord `json:"records,omitempty"`
}

// AddRecord 添加 DNS 记录（POST create/{domain}，domain 经 PathEscape）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := splitDomain(record.Name, record.Zone)
	subDomain = porkbunHost(subDomain)

	dnsRecord := dnsRecord{
		Name:    subDomain,
		Type:    record.Type,
		Content: record.Value,
		TTL:     strconv.Itoa(ddns.RecordTTL(record.TTL)),
	}

	url := fmt.Sprintf("%s/create/%s", c.baseURL, urlpkg.PathEscape(domain))
	slog.Debug("adding Porkbun DNS record", "module", "porkbun", "domain", domain, "name", subDomain, "type", record.Type)

	var resp apiResponse
	err := c.post(ctx, url, &dnsRecord, &resp)
	if err != nil {
		return err
	}
	if resp.Status != "SUCCESS" {
		return fmt.Errorf("porkbun api error: status %s", resp.Status)
	}

	slog.Info("Porkbun DNS record added successfully", "module", "porkbun", "domain", domain, "name", subDomain, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（editByNameType，domain/type/name 均 PathEscape）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := splitDomain(record.Name, record.Zone)
	subDomain = porkbunHost(subDomain)

	dnsRecord := dnsRecord{
		Content: record.Value,
		TTL:     strconv.Itoa(ddns.RecordTTL(record.TTL)),
	}

	url := fmt.Sprintf("%s/editByNameType/%s/%s/%s", c.baseURL, urlpkg.PathEscape(domain), urlpkg.PathEscape(record.Type), urlpkg.PathEscape(subDomain))
	if record.ID != "" {
		url = fmt.Sprintf("%s/edit/%s/%s", c.baseURL, urlpkg.PathEscape(domain), urlpkg.PathEscape(record.ID))
	}
	slog.Debug("modifying Porkbun DNS record", "module", "porkbun", "domain", domain, "name", subDomain, "type", record.Type)

	var resp apiResponse
	err := c.post(ctx, url, &dnsRecord, &resp)
	if err != nil {
		return err
	}
	if resp.Status != "SUCCESS" {
		return fmt.Errorf("porkbun api error: status %s", resp.Status)
	}

	slog.Info("Porkbun DNS record modified successfully", "module", "porkbun", "domain", domain, "name", subDomain, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（deleteByNameType；类型缺省为 AAAA，路径段 PathEscape）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := splitDomain(record.Name, record.Zone)
	subDomain = porkbunHost(subDomain)

	rtype := record.Type
	if rtype == "" {
		rtype = "AAAA"
	}
	url := fmt.Sprintf("%s/deleteByNameType/%s/%s/%s", c.baseURL, urlpkg.PathEscape(domain), urlpkg.PathEscape(rtype), urlpkg.PathEscape(subDomain))
	if record.ID != "" {
		url = fmt.Sprintf("%s/delete/%s/%s", c.baseURL, urlpkg.PathEscape(domain), urlpkg.PathEscape(record.ID))
	}
	slog.Debug("deleting Porkbun DNS record", "module", "porkbun", "domain", domain, "name", subDomain, "type", rtype)

	var resp apiResponse
	err := c.post(ctx, url, nil, &resp)
	if err != nil {
		return err
	}
	if resp.Status != "SUCCESS" {
		return fmt.Errorf("porkbun api error: status %s", resp.Status)
	}

	slog.Info("Porkbun DNS record deleted successfully", "module", "porkbun", "domain", domain, "name", subDomain)
	return nil
}

// GetRecords 查询 DNS 记录。
// fulldomain 已是配置根域，整段作为 domain；retrieve 列出整区后按类型过滤。
// 空 recordType 返回全部类型。路径中的 domain 经 PathEscape。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))

	url := fmt.Sprintf("%s/retrieve/%s", c.baseURL, urlpkg.PathEscape(domain))
	slog.Debug("querying Porkbun DNS records", "module", "porkbun", "domain", domain, "type", recordType)

	var resp apiResponse
	err := c.post(ctx, url, nil, &resp)
	if err != nil {
		return nil, err
	}
	if resp.Status != "SUCCESS" {
		return nil, fmt.Errorf("porkbun api error: status %s", resp.Status)
	}

	result := make([]ddns.RecordInfo, 0, len(resp.Records))
	for _, r := range resp.Records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  strings.TrimSuffix(r.Name, "."),
			Zone:  domain,
			Type:  r.Type,
			Value: r.Content,
			TTL:   parseTTL(r.TTL),
		})
	}
	return result, nil
}

// apiRequest 表示 Porkbun API 请求体（自动注入 API Key 与 Secret Key）。
type apiRequest struct {
	APIKey       string `json:"apikey"`
	SecretAPIKey string `json:"secretapikey"`
	*dnsRecord
}

// post 执行 POST JSON 请求并自动注入认证信息。
func (c *Client) post(ctx context.Context, url string, record *dnsRecord, result any) error {
	apiReq := apiRequest{
		APIKey:       c.apiKey,
		SecretAPIKey: c.secretAPIKey,
		dnsRecord:    record,
	}

	body, err := json.Marshal(apiReq)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("porkbun api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("porkbun api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("failed to decode response: %w", err)
		}
	}

	return nil
}

// splitDomain 结合 zoneHint 拆分根域名与子域名（委托 domainutil.SplitDomain）。
func splitDomain(fulldomain, rootDomain string) (string, string) {
	return domainutil.SplitDomain(fulldomain, rootDomain)
}

// porkbunHost 将 apex 的 "@" 转为空字符串（Porkbun 用空白表示根记录）。
func porkbunHost(sub string) string {
	if sub == "@" {
		return ""
	}
	return sub
}

// parseTTL 将 Porkbun 字符串 TTL 转为 int，失败时使用默认值。
func parseTTL(s string) int {
	if s == "" {
		return ddns.DefaultTTL
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return ddns.DefaultTTL
	}
	return v
}
