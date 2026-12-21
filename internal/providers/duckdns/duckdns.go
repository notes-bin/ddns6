// Package duckdns 实现 DuckDNS 的 ddns.DNSProvider（update-only）。
//
// 仅支持 *.duckdns.org；经 HTTP GET 更新 IPv6。
//
// GetRecords 恒为空，并实现 ListsRemoteRecords()=false。
//
// 构造：NewClient(token, opts…)。
package duckdns

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://www.duckdns.org"
	updatePath     = "/update"
)

// Client DuckDNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DuckDNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, options ...Option) *Client {
	c := &Client{
		token:      token,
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

// AddRecord 添加或更新 DNS 记录。
// DuckDNS 无独立添加接口，调用 update 覆盖设置。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record.Name, record.Value, false)
}

// ModifyRecord 修改 DNS 记录。
// DuckDNS 无独立修改接口，调用 update 覆盖设置。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record.Name, record.Value, false)
}

// DeleteRecord 删除 DNS 记录。
// DuckDNS 须带 clear=true 才会清空记录；该参数会同时清除 IPv4 与 IPv6。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record.Name, "", true)
}

// GetRecords 查询 DNS 记录。
// DuckDNS 不提供记录查询 API，返回空列表。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	slog.Debug("DuckDNS does not support querying records, returning empty list",
		"module", "duckdns",
		"domain", fulldomain)
	return []ddns.RecordInfo{}, nil
}

// ListsRemoteRecords 标明 GetRecords 非权威（仅 update API）。
func (c *Client) ListsRemoteRecords() bool { return false }

// update 执行 DuckDNS 更新请求（domains/token/ipv6 经 url.Values 编码）。
// clear 为 true 时发送 clear=true，忽略 ip 并清空该域名的 A/AAAA。
func (c *Client) update(ctx context.Context, domain, ip string, clear bool) error {
	// 从 fulldomain 中提取 DuckDNS 域名（去掉 .duckdns.org 后缀）
	domainName, ok := strings.CutSuffix(domain, ".duckdns.org")
	if !ok {
		return fmt.Errorf("duckdns domain must end with .duckdns.org, got: %s", domain)
	}
	// DuckDNS 不支持多级子域名（如 www.mydomain.duckdns.org），验证是否有额外层级
	if strings.Contains(domainName, ".") {
		slog.Warn("DuckDNS does not support multi-level subdomains, API may reject the request",
			"module", "duckdns", "domain", domain, "extracted", domainName)
	}

	query := url.Values{}
	query.Set("domains", domainName)
	query.Set("token", c.token)
	if clear {
		query.Set("clear", "true")
	} else if ip != "" {
		query.Set("ipv6", ip)
	}
	// 设置 verbose 以获取明确的成功/失败响应
	query.Set("verbose", "true")

	reqURL := c.baseURL + updatePath + "?" + query.Encode()
	slog.Debug("updating DuckDNS record", "module", "duckdns", "domain", domain, "ipv6", ip)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Debug("DuckDNS API request failed", "module", "duckdns", "domain", domain, "err", httputil.ErrForLog(err))
		return httputil.WrapRequestError("duckdns request failed", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("duckdns update failed: HTTP %d: %s", resp.StatusCode, httputil.TruncateForLog(string(body)))
	}

	response := strings.TrimSpace(string(body))
	// verbose=true 时响应为多行（OK\nip\nUPDATED），非 verbose 时为单行 OK
	if response == "OK" || strings.HasPrefix(response, "OK\n") || strings.HasPrefix(response, "OK\r\n") {
		slog.Info("DuckDNS record updated successfully", "module", "duckdns", "domain", domain, "ipv6", ip)
		return nil
	}

	slog.Debug("DuckDNS API returned unexpected response",
		"module", "duckdns",
		"domain", domain, "response", response)
	return fmt.Errorf("duckdns update failed: %s", httputil.TruncateForLog(response))
}
