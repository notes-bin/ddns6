// Package servercow 实现 Servercow DNS 的 ddns.DNSProvider。
//
// 使用 Servercow DNS API（https://api.servercow.de/dns/v1/domains），
// 以 X-Auth-Username / X-Auth-Password 请求头认证。
//
// Servercow 没有记录 ID：记录以 (name, type) 标识一个记录集，content 可为单值或多值，
// POST 会整体覆盖该记录集，DELETE 会删除整个记录集。因此 Add/Modify/Delete 采用
// 「读取现有值 → 修改 → 写回」流程，RecordInfo.ID 编码为 "name|value"，
// 并用互斥锁串行化同一客户端的读改写，避免并发丢失更新。
//
// 构造：NewClient(username, password, opts…)。
package servercow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

const (
	defaultBaseURL = "https://api.servercow.de/dns/v1/domains"
)

// Client Servercow DNS API 客户端。
type Client struct {
	username   string
	password   string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 串行化读改写，防止并发更新互相覆盖
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Servercow DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(username, password string, opts ...Option) *Client {
	c := &Client{
		username:   username,
		password:   password,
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

// apiRecord 表示 Servercow 返回的记录集；content 可能是字符串或字符串数组。
type apiRecord struct {
	Name    string          `json:"name"`
	TTL     int             `json:"ttl"`
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// values 解析 content 为值列表（兼容字符串与数组两种形式）。
func (r apiRecord) values() ([]string, error) {
	if len(r.Content) == 0 || string(r.Content) == "null" {
		return nil, nil
	}
	var one string
	if err := json.Unmarshal(r.Content, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(r.Content, &many); err != nil {
		return nil, fmt.Errorf("failed to decode record content: %w", err)
	}
	return many, nil
}

// writeBody 为 POST/DELETE 请求体。content 为 nil 时省略（DELETE 不需要）。
type writeBody struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content any    `json:"content,omitempty"`
	TTL     int    `json:"ttl,omitempty"`
}

// subName 返回记录相对 zone 的名称；apex 使用空字符串。
func subName(record ddns.RecordInfo) (zone, sub string) {
	zone, sub = domainutil.SplitDomain(record.Name, record.Zone)
	if sub == "@" {
		sub = ""
	}
	return zone, sub
}

// AddRecord 添加 DNS 记录：将新值并入现有同名同类型记录集（已存在则无操作）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, sub := subName(record)
	slog.Debug("adding Servercow DNS record", "module", "servercow", "zone", zone, "name", sub, "type", record.Type)

	err := c.updateSet(ctx, zone, sub, record.Type, ddns.RecordTTL(record.TTL), func(vals []string) []string {
		if slices.Contains(vals, record.Value) {
			return vals
		}
		return append(vals, record.Value)
	})
	if err != nil {
		return err
	}
	slog.Info("Servercow DNS record added successfully", "module", "servercow", "zone", zone, "name", sub, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录：将记录集中的旧值（取自 ID）替换为新值；找不到旧值则追加新值。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, sub := subName(record)
	oldValue := record.ValueFromID()
	slog.Debug("modifying Servercow DNS record", "module", "servercow", "zone", zone, "name", sub, "type", record.Type)

	err := c.updateSet(ctx, zone, sub, record.Type, ddns.RecordTTL(record.TTL), func(vals []string) []string {
		out := make([]string, 0, len(vals)+1)
		for _, v := range vals {
			if v != oldValue && v != record.Value {
				out = append(out, v)
			}
		}
		return append(out, record.Value)
	})
	if err != nil {
		return err
	}
	slog.Info("Servercow DNS record modified successfully", "module", "servercow", "zone", zone, "name", sub, "type", record.Type, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录：移除记录集中的指定值；记录集清空时删除整个记录集。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, sub := subName(record)
	value := record.ValueFromID()
	slog.Debug("deleting Servercow DNS record", "module", "servercow", "zone", zone, "name", sub, "type", record.Type)

	err := c.updateSet(ctx, zone, sub, record.Type, ddns.RecordTTL(record.TTL), func(vals []string) []string {
		return slices.DeleteFunc(slices.Clone(vals), func(v string) bool { return v == value })
	})
	if err != nil {
		return err
	}
	slog.Info("Servercow DNS record deleted successfully", "module", "servercow", "zone", zone, "name", sub, "type", record.Type)
	return nil
}

// GetRecords 查询 DNS 记录（GET zone 后按类型过滤，多值记录集展开为多条）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	slog.Debug("querying Servercow DNS records", "module", "servercow", "zone", zone, "type", recordType)

	sets, err := c.listZone(ctx, zone)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, s := range sets {
		if recordType != "" && s.Type != recordType {
			continue
		}
		vals, err := s.values()
		if err != nil {
			return nil, err
		}
		name := zone
		if s.Name != "" && s.Name != "@" {
			name = s.Name + "." + zone
		}
		for _, v := range vals {
			result = append(result, ddns.RecordInfo{
				ID:    name + "|" + v,
				Name:  name,
				Zone:  zone,
				Type:  s.Type,
				Value: v,
				TTL:   s.TTL,
			})
		}
	}
	return result, nil
}

// listZone 获取 zone 下全部记录集。
func (c *Client) listZone(ctx context.Context, zone string) ([]apiRecord, error) {
	body, err := c.doRequest(ctx, http.MethodGet, zone, nil)
	if err != nil {
		return nil, err
	}
	var sets []apiRecord
	if err := json.Unmarshal(body, &sets); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return sets, nil
}

// updateSet 对 (zone, sub, type) 记录集执行读改写：mutate 返回新值列表，
// 为空则 DELETE 整个记录集，否则 POST 覆盖写回；值不变时不写。
func (c *Client) updateSet(ctx context.Context, zone, sub, recordType string, ttl int, mutate func([]string) []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	sets, err := c.listZone(ctx, zone)
	if err != nil {
		return err
	}

	var current []string
	for _, s := range sets {
		if s.Type != recordType || (s.Name != sub && (sub != "" || s.Name != "@")) {
			continue
		}
		vals, err := s.values()
		if err != nil {
			return err
		}
		current = append(current, vals...)
	}

	next := mutate(slices.Clone(current))
	if slices.Equal(current, next) {
		return nil
	}

	if len(next) == 0 {
		payload, err := json.Marshal(writeBody{Type: recordType, Name: sub})
		if err != nil {
			return fmt.Errorf("failed to marshal record: %w", err)
		}
		_, err = c.doRequest(ctx, http.MethodDelete, zone, payload)
		return err
	}

	// 单值用字符串，多值用数组，与 Servercow 文档/acme.sh 的写法一致
	wb := writeBody{Type: recordType, Name: sub, TTL: ttl}
	if len(next) == 1 {
		wb.Content = next[0]
	} else {
		wb.Content = next
	}
	payload, err := json.Marshal(wb)
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	_, err = c.doRequest(ctx, http.MethodPost, zone, payload)
	return err
}

// doRequest 执行带认证头的 HTTP 请求；非 2xx 或响应含 error 字段时返回错误。
func (c *Client) doRequest(ctx context.Context, method, zone string, body []byte) ([]byte, error) {
	reqURL := c.baseURL + "/" + url.PathEscape(zone)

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
	req.Header.Set("X-Auth-Username", c.username)
	req.Header.Set("X-Auth-Password", c.password)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("servercow api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("servercow api error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(respBody)))
	}

	// 部分错误（如 no such domain in user context）以 JSON 对象的 error 字段返回
	var apiErr struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Error != "" {
		return nil, fmt.Errorf("servercow api error: %s", httputil.TruncateForLog(apiErr.Error))
	}
	return respBody, nil
}
