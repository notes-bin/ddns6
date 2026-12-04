// Package namecom 实现 Name.com DNS API v4 的 ddns.DNSProvider。
//
// 认证为 HTTP Basic（用户名 + API Token）。
// 调用方 IP 须加入 Name.com API 白名单，否则可能 401/403。
//
// zone 经 GET /domains/{domain} 按 ZoneCandidates 探测；
// 记录位于 /domains/{domain}/records（支持分页）。
// TTL 低于 300 时会提升到 API 下限。
//
// 构造：NewClient(username, token, opts…)。
package namecom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// defaultBaseURL 为 Name.com API v4 基址。
	defaultBaseURL = "https://api.name.com/v4"
	// minTTL 为 Name.com 允许的最小 TTL（秒）。
	minTTL = 300
	// pageSize 为列出记录时每页条数（API 上限 1000）。
	pageSize = 1000
	// maxPages 为分页上限，防止异常响应导致无限循环。
	maxPages = 100
)

// Client Name.com DNS API 客户端。
type Client struct {
	username   string
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // 查询域名 -> 已探测到的 zone 名称
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Name.com 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(username, token string, opts ...Option) *Client {
	c := &Client{
		username:   username,
		token:      token,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(15 * time.Second),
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

// apiRecord 为 Name.com 记录（响应字段）。
type apiRecord struct {
	ID     int64  `json:"id"`
	Host   string `json:"host"`
	Type   string `json:"type"`
	Answer string `json:"answer"`
	TTL    int    `json:"ttl"`
}

// recordBody 为创建 / 更新记录请求体。
type recordBody struct {
	Host   string `json:"host"`
	Type   string `json:"type"`
	Answer string `json:"answer"`
	TTL    int    `json:"ttl"`
}

// httpStatusError 表示 Name.com API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("namecom api error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// AddRecord 添加 DNS 记录（POST /domains/{domain}/records）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, host, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(newRecordBody(host, record))
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("adding Name.com record", "module", "namecom", "domain", domain, "host", host, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, recordsPath(domain), payload); err != nil {
		return err
	}
	slog.Info("Name.com record added", "module", "namecom", "domain", domain, "host", host, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 按记录 ID 修改 DNS 记录（PUT /domains/{domain}/records/{id}）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, host, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(newRecordBody(host, record))
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("modifying Name.com record", "module", "namecom", "domain", domain, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPut, recordPath(domain, record.ID), payload); err != nil {
		return err
	}
	slog.Info("Name.com record modified", "module", "namecom", "domain", domain, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 按记录 ID 删除 DNS 记录（DELETE /domains/{domain}/records/{id}）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, _, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	slog.Debug("deleting Name.com record", "module", "namecom", "domain", domain, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(domain, record.ID), nil); err != nil {
		return err
	}
	slog.Info("Name.com record deleted", "module", "namecom", "domain", domain, "record_id", record.ID)
	return nil
}

// GetRecords 查询 fulldomain 所在域名下指定类型的记录（自动翻页）；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}

	var result []ddns.RecordInfo
	page := 1
	for range maxPages {
		body, err := c.doRequest(ctx, http.MethodGet, fmt.Sprintf("%s?perPage=%d&page=%d", recordsPath(domain), pageSize, page), nil)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Records  []apiRecord `json:"records"`
			NextPage int         `json:"nextPage"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode namecom records: %w", err)
		}
		for _, r := range resp.Records {
			if recordType != "" && !strings.EqualFold(r.Type, recordType) {
				continue
			}
			name := domain
			if r.Host != "" && r.Host != "@" {
				name = r.Host + "." + domain
			}
			result = append(result, ddns.RecordInfo{
				ID:    strconv.FormatInt(r.ID, 10),
				Name:  name,
				Zone:  domain,
				Type:  r.Type,
				Value: r.Answer,
				TTL:   r.TTL,
			})
		}
		if resp.NextPage <= page {
			return result, nil
		}
		page = resp.NextPage
	}
	return nil, fmt.Errorf("namecom: pagination exceeded maxPages=%d for %s", maxPages, domain)
}

// resolve 解析域名与相对主机名（apex 为空串）。zoneHint 非空时直接信任；为空则探测域名。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (domain, host string, err error) {
	if zoneHint == "" {
		zoneHint, err = c.findZone(ctx, name)
		if err != nil {
			return "", "", err
		}
	}
	domain, host = domainutil.SplitDomain(name, zoneHint)
	if host == "@" {
		host = ""
	}
	return domain, host, nil
}

// findZone 按 ZoneCandidates 从长到短探测 fulldomain 所属域名（404 继续，其他错误立即返回）并缓存。
func (c *Client) findZone(ctx context.Context, fulldomain string) (string, error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if v, ok := c.zoneCache.Load(fulldomain); ok {
		if zone, ok := v.(string); ok {
			return zone, nil
		}
	}
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		_, err := c.doRequest(ctx, http.MethodGet, "/domains/"+url.PathEscape(candidate), nil)
		if err == nil {
			c.zoneCache.Store(fulldomain, candidate)
			return candidate, nil
		}
		if !isNotFound(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("namecom domain not found for %s", fulldomain)
}

// newRecordBody 构造请求体；TTL 低于 Name.com 最小值时提升到 300。
func newRecordBody(host string, record ddns.RecordInfo) recordBody {
	return recordBody{
		Host:   host,
		Type:   record.Type,
		Answer: record.Value,
		TTL:    max(ddns.RecordTTL(record.TTL), minTTL),
	}
}

// recordsPath 返回域名下记录集合路径。
func recordsPath(domain string) string {
	return "/domains/" + url.PathEscape(domain) + "/records"
}

// recordPath 返回单条记录路径。
func recordPath(domain, id string) string {
	return recordsPath(domain) + "/" + url.PathEscape(id)
}

// doRequest 执行 Basic 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.username, c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("namecom api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read namecom response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}
