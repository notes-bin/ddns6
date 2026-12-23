// Package spaceship 实现 Spaceship DNS API 的 ddns.DNSProvider。
//
// 认证头为 X-API-Key 与 X-API-Secret。
// 基址 https://spaceship.dev/api/v1。
//
// zone 经 GET /dns/records/{domain}?take=1&skip=0 按 ZoneCandidates 探测；仅 404 试下一候选。
// 列表须带 take（1..500）与 skip 分页。PUT 保存记录（A/AAAA 用 address）；
// DELETE 按 type+name+address 删除。RecordInfo.ID 编码为 "相对名|类型|值"。
//
// 官方 PUT 不会替换不同 IP 的同名记录，Modify 先 PUT 新值再 DELETE 旧值。
// 写路径加锁，避免先增后删与并发交错。TTL 限制在 API 允许的 60..3600 秒。
//
// 构造：NewClient(apiKey, apiSecret, opts…)。
package spaceship

import (
	"bytes"
	"context"
	"encoding/json/v2"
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
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	// defaultBaseURL 为 Spaceship API 基址。
	defaultBaseURL = "https://spaceship.dev/api/v1"
	// pageSize 为列出记录时每页条数（API 上限 500）。
	pageSize = 500
	// minTTL / maxTTL 为 Spaceship 允许的 TTL 范围（秒）。
	minTTL = 60
	maxTTL = 3600
)

// Client Spaceship DNS API 客户端。
type Client struct {
	apiKey     string
	apiSecret  string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // 查询域名 -> 已探测到的 zone
	mu         sync.Mutex // 串行化先增后删，避免并发交错
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Spaceship DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey, apiSecret string, opts ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		apiSecret:  apiSecret,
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

// dnsRecord 为 Spaceship 资源记录；A/AAAA 内容在 address。
type dnsRecord struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	TTL     int    `json:"ttl,omitzero"`
	Address string `json:"address,omitempty"`
	CName   string `json:"cname,omitempty"`
	Value   string `json:"value,omitempty"`
}

// saveBody 为 PUT 保存记录的请求体。
type saveBody struct {
	Force bool        `json:"force"`
	Items []dnsRecord `json:"items"`
}

// listResponse 为 GET 记录列表响应。
type listResponse struct {
	Items []dnsRecord `json:"items"`
	Total int         `json:"total"`
}

// httpStatusError 表示 Spaceship API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("spaceship api error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// AddRecord 添加 DNS 记录（PUT /dns/records/{domain}）。写路径持有互斥锁。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addRecord(ctx, record)
}

// addRecord 写入一条记录；调用方须持有 mu。
func (c *Client) addRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(saveBody{Force: true, Items: []dnsRecord{recordItem(record, name)}})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("adding Spaceship DNS record", "module", "spaceship", "zone", zone, "name", name, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPut, recordsPath(zone), payload); err != nil {
		return err
	}
	slog.Info("Spaceship DNS record added", "module", "spaceship", "zone", zone, "name", name, "ipv6", record.Value)
	return nil
}

// ModifyRecord 先写入新值再删除旧值，降低解析中断窗口。旧值取自 RecordInfo.ID。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	oldVal := record.ValueFromID()
	if oldVal == "" {
		return fmt.Errorf("spaceship: current record value is required to modify")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.addRecord(ctx, record); err != nil {
		return err
	}
	old := record
	old.Value = oldVal
	if err := c.deleteRecord(ctx, old); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// DeleteRecord 按 type+name+内容删除 DNS 记录；值可取自 Record.Value 或 ID。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteRecord(ctx, record)
}

// deleteRecord 按 type+name+内容删除；调用方须持有 mu。
func (c *Client) deleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.Value == "" {
		record.Value = record.ValueFromID()
	}
	if record.Value == "" {
		return fmt.Errorf("spaceship: record value is required to delete")
	}
	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	item := recordItem(record, name)
	item.TTL = 0
	payload, err := json.Marshal([]dnsRecord{item})
	if err != nil {
		return fmt.Errorf("failed to marshal delete: %w", err)
	}
	slog.Debug("deleting Spaceship DNS record", "module", "spaceship", "zone", zone, "name", name, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordsPath(zone), payload); err != nil {
		return err
	}
	slog.Info("Spaceship DNS record deleted", "module", "spaceship", "zone", zone, "name", name)
	return nil
}

// GetRecords 列出 zone 下指定类型的全部记录（take/skip 分页）；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Spaceship DNS records", "module", "spaceship", "zone", zone, "type", recordType)

	items, err := providerkit.CollectPages(ctx, func(ctx context.Context, page int) ([]dnsRecord, bool, error) {
		skip := (page - 1) * pageSize
		q := url.Values{"take": {strconv.Itoa(pageSize)}, "skip": {strconv.Itoa(skip)}}
		body, err := c.doRequest(ctx, http.MethodGet, recordsPath(zone)+"?"+q.Encode(), nil)
		if err != nil {
			return nil, false, err
		}
		var resp listResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, false, fmt.Errorf("failed to decode spaceship records: %w", err)
		}
		hasMore := skip+len(resp.Items) < resp.Total && len(resp.Items) > 0
		return resp.Items, hasMore, nil
	}, 100)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(items))
	for _, r := range items {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		value := recordContent(r)
		name := fqdn(zone, r.Name)
		result = append(result, ddns.RecordInfo{
			ID:    fmt.Sprintf("%s|%s|%s", r.Name, r.Type, value),
			Name:  name,
			Zone:  zone,
			Type:  r.Type,
			Value: value,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolve 解析 zone 与相对记录名（apex 为 "@"）。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zone, rel string, err error) {
	if zoneHint != "" {
		zone = strings.ToLower(strings.TrimSuffix(zoneHint, "."))
	} else {
		zone, err = c.findZone(ctx, name)
		if err != nil {
			return "", "", err
		}
	}
	_, rel = domainutil.SplitDomain(name, zone)
	return zone, rel, nil
}

// findZone 按 ZoneCandidates 探测 zone；仅 404 继续下一候选。
func (c *Client) findZone(ctx context.Context, fulldomain string) (string, error) {
	return providerkit.ResolveZone(ctx, &c.zoneCache, fulldomain, func(ctx context.Context, candidate string) (bool, error) {
		q := url.Values{"take": {"1"}, "skip": {"0"}}
		_, err := c.doRequest(ctx, http.MethodGet, recordsPath(candidate)+"?"+q.Encode(), nil)
		if err == nil {
			return true, nil
		}
		if isNotFound(err) {
			return false, nil
		}
		return false, err
	})
}

// recordItem 将 RecordInfo 转为 Spaceship 记录对象。
func recordItem(record ddns.RecordInfo, name string) dnsRecord {
	item := dnsRecord{Type: record.Type, Name: name, TTL: clampTTL(record.TTL)}
	if item.Type == "" {
		item.Type = "AAAA"
	}
	switch strings.ToUpper(item.Type) {
	case "TXT":
		item.Value = record.Value
	case "CNAME":
		item.CName = record.Value
	default:
		item.Address = record.Value
	}
	return item
}

// recordContent 按类型取出记录内容。
func recordContent(r dnsRecord) string {
	switch strings.ToUpper(r.Type) {
	case "TXT":
		return r.Value
	case "CNAME":
		return r.CName
	default:
		if r.Address != "" {
			return r.Address
		}
		return r.Value
	}
}

// clampTTL 将 TTL 限制在 Spaceship 允许范围内。
func clampTTL(ttl int) int {
	return min(max(ddns.RecordTTL(ttl), minTTL), maxTTL)
}

// recordsPath 返回域名记录集合路径。
func recordsPath(zone string) string {
	return "/dns/records/" + url.PathEscape(zone)
}

// fqdn 由 zone 与相对名拼出完整记录名。
func fqdn(zone, rel string) string {
	rel = strings.ToLower(strings.TrimSuffix(rel, "."))
	if rel == "" || rel == "@" {
		return zone
	}
	return rel + "." + zone
}

// doRequest 执行带 API Key/Secret 的请求；204 视为成功。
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
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("X-API-Secret", c.apiSecret)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("spaceship api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read spaceship response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: httputil.TruncateForLog(string(respBody))}
	}
	return respBody, nil
}
