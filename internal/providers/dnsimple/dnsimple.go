// Package dnsimple 实现 DNSimple DNS API v2 的 ddns.DNSProvider。
//
// 使用 OAuth Bearer Token；未指定 account 时可通过 /whoami 解析。
//
// 构造：NewClient(oauthToken, opts…)，可选 account id。
package dnsimple

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://api.dnsimple.com/v2"
)

// Client DNSimple DNS API 客户端。
type Client struct {
	oauthToken string
	accountID  string
	accountMu  sync.Mutex // 保护 accountID 的惰性解析
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DNSimple 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(oauthToken string, opts ...Option) *Client {
	c := &Client{
		oauthToken: oauthToken,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(10 * time.Second),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// WithAccountID 设置 Account ID（可选；未设置时首次请求前调用 whoami 解析）。
func WithAccountID(id string) Option {
	return func(c *Client) {
		c.accountID = id
	}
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

// zoneRecord 表示 DNSimple zone 记录。
type zoneRecord struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Type    string `json:"type"`
}

// AddRecord 添加 DNS 记录（POST /{account}/zones/{zone}/records）。
// apex 主机名（SplitDomain 得 "@"）在 API 中以空字符串 name 表示。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	accountID, err := c.ensureAccountID(ctx)
	if err != nil {
		return err
	}

	zone, subDomain := domainutil.SplitDomain(record.Name, record.Zone)
	payload, err := json.Marshal(map[string]any{
		"name":    apiName(subDomain),
		"type":    record.Type,
		"content": record.Value,
		"ttl":     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	endpoint := fmt.Sprintf("%s/%s/zones/%s/records", c.baseURL, url.PathEscape(accountID), url.PathEscape(zone))
	slog.Debug("adding DNSimple DNS record", "module", "dnsimple", "zone", zone, "type", record.Type)

	_, err = c.doRequest(ctx, http.MethodPost, endpoint, payload)
	if err != nil {
		return err
	}

	slog.Info("DNSimple DNS record added successfully", "module", "dnsimple", "zone", zone, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PATCH /{account}/zones/{zone}/records/{record}）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	accountID, err := c.ensureAccountID(ctx)
	if err != nil {
		return err
	}

	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	payload, err := json.Marshal(map[string]any{
		"content": record.Value,
		"ttl":     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	endpoint := fmt.Sprintf("%s/%s/zones/%s/records/%s", c.baseURL, url.PathEscape(accountID), url.PathEscape(zone), url.PathEscape(record.ID))
	slog.Debug("modifying DNSimple DNS record", "module", "dnsimple", "zone", zone, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodPatch, endpoint, payload)
	if err != nil {
		return err
	}

	slog.Info("DNSimple DNS record modified successfully", "module", "dnsimple", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（DELETE /{account}/zones/{zone}/records/{record}）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	accountID, err := c.ensureAccountID(ctx)
	if err != nil {
		return err
	}

	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	endpoint := fmt.Sprintf("%s/%s/zones/%s/records/%s", c.baseURL, url.PathEscape(accountID), url.PathEscape(zone), url.PathEscape(record.ID))
	slog.Debug("deleting DNSimple DNS record", "module", "dnsimple", "zone", zone, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}

	slog.Info("DNSimple DNS record deleted successfully", "module", "dnsimple", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录。
// fulldomain 已是配置根域，整段作为 zone，不经 SplitDomain 取末两段。
// API 相对 name 与 zone 拼成 FQDN 返回。
// 跟随 pagination.total_pages，触顶 maxPages 仍有剩余时返回错误。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	accountID, err := c.ensureAccountID(ctx)
	if err != nil {
		return nil, err
	}

	zone := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	const maxPages = 1000
	result := make([]ddns.RecordInfo, 0)
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		if recordType != "" {
			q.Set("type", recordType)
		}
		q.Set("per_page", "100")
		q.Set("page", strconv.Itoa(page))

		endpoint := fmt.Sprintf("%s/%s/zones/%s/records?%s", c.baseURL, url.PathEscape(accountID), url.PathEscape(zone), q.Encode())
		slog.Debug("querying DNSimple DNS records", "module", "dnsimple", "zone", zone, "type", recordType, "page", page)

		respBody, err := c.doRequest(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}

		var apiResult struct {
			Data       []zoneRecord `json:"data"`
			Pagination struct {
				CurrentPage int `json:"current_page"`
				TotalPages  int `json:"total_pages"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(respBody, &apiResult); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}

		for _, r := range apiResult.Data {
			recordName := zone
			if r.Name != "" {
				recordName = r.Name + "." + zone
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%d", r.ID),
				Name:  recordName,
				Zone:  zone,
				Type:  r.Type,
				Value: r.Content,
				TTL:   r.TTL,
			})
		}
		totalPages := apiResult.Pagination.TotalPages
		if totalPages <= 0 {
			if len(apiResult.Data) < 100 {
				return result, nil
			}
			continue
		}
		if page >= totalPages {
			return result, nil
		}
	}
	return nil, fmt.Errorf("dnsimple: pagination exceeded maxPages=%d for %s", maxPages, zone)
}

// ensureAccountID 返回已配置或经 whoami 解析的 Account ID（并发安全，失败可重试）。
func (c *Client) ensureAccountID(ctx context.Context) (string, error) {
	c.accountMu.Lock()
	defer c.accountMu.Unlock()
	if c.accountID != "" {
		return c.accountID, nil
	}

	respBody, err := c.doRequest(ctx, http.MethodGet, c.baseURL+"/whoami", nil)
	if err != nil {
		return "", err
	}

	var resp struct {
		Data struct {
			Account struct {
				ID int `json:"id"`
			} `json:"account"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return "", fmt.Errorf("failed to decode whoami: %w", err)
	}
	if resp.Data.Account.ID == 0 {
		return "", fmt.Errorf("dnsimple whoami: account id missing")
	}

	c.accountID = fmt.Sprintf("%d", resp.Data.Account.ID)
	return c.accountID, nil
}

// apiName 将 SplitDomain 的子域名转为 DNSimple API name（"@" → ""）。
func apiName(subDomain string) string {
	if subDomain == "@" {
		return ""
	}
	return subDomain
}

// doRequest 执行 Bearer 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, endpoint string, body []byte) ([]byte, error) {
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

	req.Header.Set("Authorization", "Bearer "+c.oauthToken)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("dnsimple api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("dnsimple api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}
