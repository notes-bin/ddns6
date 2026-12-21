// Package vercel 实现 Vercel DNS 的 ddns.DNSProvider。
//
// 使用 Bearer API Token 调用 REST API。
//
// 构造：NewClient(token, opts…)。
package vercel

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
	defaultBaseURL = "https://api.vercel.com"
)

// Client Vercel DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Vercel DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
		token:      token,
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

// dnsRecord 表示 Vercel DNS 记录（API 返回字段）。
type dnsRecord struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

// createRecordBody 创建 DNS 记录请求体。
type createRecordBody struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

// updateRecordBody 更新 DNS 记录请求体（仅 value、ttl）。
type updateRecordBody struct {
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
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
		Type:  record.Type,
		Name:  name,
		Value: record.Value,
		TTL:   ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	apiURL := fmt.Sprintf("%s/v2/domains/%s/records", c.baseURL, url.PathEscape(domain))
	slog.Debug("adding Vercel DNS record", "module", "vercel", "domain", domain, "type", record.Type)

	_, err = c.doRequest(ctx, http.MethodPost, apiURL, body)
	if err != nil {
		return err
	}

	slog.Info("Vercel DNS record added successfully", "module", "vercel", "domain", domain, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PATCH /v1/domains/records/{recordId}）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	body, err := json.Marshal(updateRecordBody{
		Value: record.Value,
		TTL:   ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	apiURL := fmt.Sprintf("%s/v1/domains/records/%s", c.baseURL, url.PathEscape(record.ID))
	slog.Debug("modifying Vercel DNS record", "module", "vercel", "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodPatch, apiURL, body)
	if err != nil {
		return err
	}

	slog.Info("Vercel DNS record modified successfully", "module", "vercel", "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, _ := domainutil.SplitDomain(record.Name, record.Zone)

	apiURL := fmt.Sprintf("%s/v2/domains/%s/records/%s", c.baseURL, url.PathEscape(domain), url.PathEscape(record.ID))
	slog.Debug("deleting Vercel DNS record", "module", "vercel", "domain", domain, "record_id", record.ID)

	_, err := c.doRequest(ctx, http.MethodDelete, apiURL, nil)
	if err != nil {
		return err
	}

	slog.Info("Vercel DNS record deleted successfully", "module", "vercel", "domain", domain, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 domain 下全部记录后按类型过滤；路径经 PathEscape）。
// fulldomain 已是配置根域，整段作为注册 domain，不经 SplitDomain 取末两段。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	const (
		limit    = 100
		maxPages = 1000
	)
	result := make([]ddns.RecordInfo, 0)
	until := ""
	for page := 1; page <= maxPages; page++ {
		apiURL := fmt.Sprintf("%s/v5/domains/%s/records?limit=%d", c.baseURL, url.PathEscape(domain), limit)
		if until != "" {
			apiURL += "&until=" + url.QueryEscape(until)
		}
		slog.Debug("querying Vercel DNS records", "module", "vercel", "domain", domain, "type", recordType, "page", page)

		respBody, err := c.doRequest(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			return nil, err
		}

		var apiResult struct {
			Records    []dnsRecord `json:"records"`
			Pagination struct {
				Next json.RawMessage `json:"next"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(respBody, &apiResult); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}

		for _, r := range apiResult.Records {
			if recordType != "" && !strings.EqualFold(r.Type, recordType) {
				continue
			}
			recordName := domain
			if r.Name != "@" && r.Name != "" {
				recordName = r.Name + "." + domain
			}
			result = append(result, ddns.RecordInfo{
				ID:    r.ID,
				Name:  recordName,
				Zone:  domain,
				Type:  r.Type,
				Value: r.Value,
				TTL:   r.TTL,
			})
		}

		next := strings.Trim(string(apiResult.Pagination.Next), `"`)
		if next == "" || next == "null" {
			if len(apiResult.Records) < limit {
				return result, nil
			}
			if len(apiResult.Records) == 0 {
				return result, nil
			}
			until = apiResult.Records[len(apiResult.Records)-1].ID
			if until == "" {
				return result, nil
			}
			continue
		}
		until = next
	}
	return nil, fmt.Errorf("vercel: pagination exceeded maxPages=%d for %s", maxPages, domain)
}

// setAuth 设置 Bearer Token 认证头。
func (c *Client) setAuth(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.token)
}

// doRequest 执行 Bearer 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, apiURL string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error

	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, apiURL, bytes.NewBuffer(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, apiURL, nil)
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
		return nil, fmt.Errorf("vercel api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("vercel api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}
