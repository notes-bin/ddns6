// Package linode 实现 Linode（Akamai）DNS Manager API v4 的 ddns.DNSProvider。
//
// 使用 Personal Access Token（Bearer）；Domain 按 ZoneCandidates + X-Filter 解析。
//
// 构造：NewClient(apiKey, opts…)。
package linode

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

const defaultBaseURL = "https://api.linode.com/v4/domains"

// Client Linode DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Linode DNS 客户端。
func NewClient(apiKey string, options ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(15 * time.Second),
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

// domain 表示 Linode DNS 域名。
type domain struct {
	ID     int    `json:"id"`
	Domain string `json:"domain"`
}

// domainRecord 表示 Linode DNS 记录。
type domainRecord struct {
	ID     int    `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Target string `json:"target"`
	TTL    int    `json:"ttl_sec"`
}

// listResponse 为 Linode 分页列表响应。
type listResponse struct {
	Data []json.RawMessage `json:"data"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domainID, sub, err := c.resolveDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(map[string]any{
		"type":    record.Type,
		"name":    sub,
		"target":  record.Value,
		"ttl_sec": ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	slog.Debug("adding Linode DNS record", "module", "linode", "domain_id", domainID, "name", sub, "type", record.Type)
	_, err = c.doRequest(ctx, http.MethodPost, fmt.Sprintf("/%d/records", domainID), payload)
	if err != nil {
		return err
	}
	slog.Info("Linode DNS record added", "module", "linode", "domain_id", domainID, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT，recordID 经 PathEscape）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	domainID, _, err := c.resolveDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(map[string]any{
		"target":  record.Value,
		"ttl_sec": ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	slog.Debug("modifying Linode DNS record", "module", "linode", "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodPut, fmt.Sprintf("/%d/records/%s", domainID, url.PathEscape(record.ID)), payload)
	return err
}

// DeleteRecord 删除 DNS 记录（DELETE，recordID 经 PathEscape）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domainID, _, err := c.resolveDomain(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	slog.Debug("deleting Linode DNS record", "module", "linode", "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodDelete, fmt.Sprintf("/%d/records/%s", domainID, url.PathEscape(record.ID)), nil)
	return err
}

// GetRecords 查询 DNS 记录（列出 domain 下全部记录，可按类型过滤）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domainID, zone, err := c.findDomainID(ctx, fulldomain)
	if err != nil {
		return nil, err
	}

	const (
		pageSize = 500
		maxPages = 1000
	)
	records := make([]domainRecord, 0)
	for page := 1; page <= maxPages; page++ {
		body, err := c.doRequest(ctx, http.MethodGet, fmt.Sprintf("/%d/records?page=%d&page_size=%d", domainID, page, pageSize), nil)
		if err != nil {
			return nil, err
		}

		var resp struct {
			Data    []json.RawMessage `json:"data"`
			Page    int               `json:"page"`
			Pages   int               `json:"pages"`
			Results int               `json:"results"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			var pageRecords []domainRecord
			if err2 := json.Unmarshal(body, &pageRecords); err2 != nil {
				return nil, fmt.Errorf("failed to decode linode records: %w", err)
			}
			return c.filterRecords(pageRecords, zone, recordType), nil
		}

		for _, raw := range resp.Data {
			var r domainRecord
			if err := json.Unmarshal(raw, &r); err != nil {
				slog.Debug("skipping invalid linode record", "module", "linode", "err", err)
				continue
			}
			records = append(records, r)
		}
		if resp.Pages > 0 {
			if page >= resp.Pages {
				return c.filterRecords(records, zone, recordType), nil
			}
			continue
		}
		if len(resp.Data) < pageSize {
			return c.filterRecords(records, zone, recordType), nil
		}
	}
	return nil, fmt.Errorf("linode: pagination exceeded maxPages=%d for domain %d", maxPages, domainID)
}

// filterRecords 按类型过滤，并将相对主机名拼成含 zone 的完整 Name。
func (c *Client) filterRecords(records []domainRecord, zone, recordType string) []ddns.RecordInfo {
	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		name := zone
		if r.Name != "" && r.Name != "@" {
			name = r.Name + "." + zone
		}
		result = append(result, ddns.RecordInfo{
			ID:    fmt.Sprintf("%d", r.ID),
			Name:  name,
			Zone:  zone,
			Type:  r.Type,
			Value: r.Target,
			TTL:   r.TTL,
		})
	}
	return result
}

// resolveDomain 结合 zoneHint 拆分子域，并解析 Linode domain ID。
func (c *Client) resolveDomain(ctx context.Context, name, zone string) (domainID int, sub string, err error) {
	_, sub = domainutil.SplitDomain(name, zone)
	id, _, err := c.findDomainID(ctx, name)
	if err != nil {
		return 0, "", err
	}
	// Linode apex 主机名为空字符串，不接受 "@"
	if sub == "@" {
		sub = ""
	}
	return id, sub, nil
}

// findDomainID 按 ZoneCandidates 逐级探测，经 X-Filter 匹配 Linode domain。
func (c *Client) findDomainID(ctx context.Context, fulldomain string) (int, string, error) {
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		filterBytes, err := json.Marshal(map[string]string{"domain": candidate})
		if err != nil {
			return 0, "", fmt.Errorf("failed to marshal linode filter: %w", err)
		}
		// X-Filter 必须是原始 JSON，不能 QueryEscape
		body, err := c.doRequestWithFilter(ctx, string(filterBytes))
		if err != nil {
			return 0, "", err
		}

		var resp listResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			var domains []domain
			if err2 := json.Unmarshal(body, &domains); err2 != nil {
				return 0, "", fmt.Errorf("failed to decode linode domains: %w", err)
			}
			for _, d := range domains {
				if strings.EqualFold(d.Domain, candidate) {
					return d.ID, candidate, nil
				}
			}
			continue
		}

		for _, raw := range resp.Data {
			var d domain
			if err := json.Unmarshal(raw, &d); err != nil {
				continue
			}
			if strings.EqualFold(d.Domain, candidate) {
				return d.ID, candidate, nil
			}
		}
	}
	return 0, "", fmt.Errorf("linode domain not found for %s", fulldomain)
}

// doRequestWithFilter 带 X-Filter 头的域名列表查询（filter 为原始 JSON）。
func (c *Client) doRequestWithFilter(ctx context.Context, filter string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"?page_size=500", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Filter", filter)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("linode api request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(body)}
	}
	return body, nil
}

// doRequest 执行 Linode DNS HTTP 请求。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error
	endpoint := c.baseURL + path
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("linode api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read linode response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}

// httpStatusError 表示 Linode API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Linode API error: status %d, body: %s", e.status, e.body)
}
