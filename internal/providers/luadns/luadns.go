// Package luadns 实现 LuaDNS（luadns.com）的 ddns.DNSProvider。
//
// 认证：HTTP Basic（邮箱 + API Key），与 acme.sh dns_lua.sh 一致。
//
// API（https://api.luadns.com/v1）：
//
//	GET    /zones                              列出 zone（用于按名称查 zone ID）
//	GET    /zones/{zoneID}/records             列出记录
//	POST   /zones/{zoneID}/records             创建记录
//	PUT    /zones/{zoneID}/records/{recordID}  修改记录
//	DELETE /zones/{zoneID}/records/{recordID}  删除记录
//
// LuaDNS 记录名为带尾点的完整域名（如 www.example.com.），本包对外统一去掉尾点。
//
// 构造：NewClient(email, apiKey, opts…)。
package luadns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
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

// defaultBaseURL 为 LuaDNS API 基址。
const defaultBaseURL = "https://api.luadns.com/v1"

// Client LuaDNS API 客户端。
type Client struct {
	email      string
	apiKey     string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // 查询域名 -> 已探测到的 zone 名称
	zoneIDs    sync.Map // zone 名称 -> zone ID
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 LuaDNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(email, apiKey string, opts ...Option) *Client {
	c := &Client{
		email:      email,
		apiKey:     apiKey,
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

// zoneItem 为 zone 列表项（id 为数字，兼容字符串）。
type zoneItem struct {
	ID   json.Number `json:"id"`
	Name string      `json:"name"`
}

// recordItem 为 DNS 记录。
type recordItem struct {
	ID      json.Number `json:"id"`
	Name    string      `json:"name"`
	Type    string      `json:"type"`
	Content string      `json:"content"`
	TTL     int         `json:"ttl"`
}

// recordBody 为创建/修改记录的请求体。
type recordBody struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, body, err := writeTarget(record)
	if err != nil {
		return err
	}
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("adding LuaDNS record", "module", "luadns", "zone", zone, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, recordsPath(id), body); err != nil {
		return err
	}
	slog.Info("LuaDNS record added successfully", "module", "luadns", "zone", zone, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT 完整记录体）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, body, err := writeTarget(record)
	if err != nil {
		return err
	}
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("modifying LuaDNS record", "module", "luadns", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPut, recordPath(id, record.ID), body); err != nil {
		return err
	}
	slog.Info("LuaDNS record modified successfully", "module", "luadns", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("deleting LuaDNS record", "module", "luadns", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(id, record.ID), nil); err != nil {
		return err
	}
	slog.Info("LuaDNS record deleted successfully", "module", "luadns", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 fulldomain 所在 zone 下指定类型的记录；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := providerkit.ResolveZone(ctx, &c.zoneCache, fulldomain, c.lookupZone)
	if err != nil {
		return nil, err
	}
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return nil, err
	}

	slog.Debug("querying LuaDNS records", "module", "luadns", "zone", zone, "type", recordType)
	respBody, err := c.doRequest(ctx, http.MethodGet, recordsPath(id), nil)
	if err != nil {
		return nil, err
	}
	var items []recordItem
	if err := json.Unmarshal(respBody, &items); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(items))
	for _, r := range items {
		if recordType != "" && r.Type != recordType {
			continue
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID.String(),
			Name:  strings.ToLower(strings.TrimSuffix(r.Name, ".")),
			Zone:  zone,
			Type:  r.Type,
			Value: r.Content,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// writeTarget 解析写操作所需的 zone，并构造带尾点完整记录名的请求体。
func writeTarget(record ddns.RecordInfo) (zone string, body []byte, err error) {
	zone, sub := domainutil.SplitDomain(record.Name, record.Zone)
	fqdn := zone
	if sub != "@" {
		fqdn = sub + "." + zone
	}
	body, err = json.Marshal(recordBody{
		Name:    fqdn + ".",
		Type:    record.Type,
		Content: record.Value,
		TTL:     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to marshal record: %w", err)
	}
	return zone, body, nil
}

// lookupZone 列出账号下全部 zone 并缓存其 ID，返回 candidate 是否存在。
func (c *Client) lookupZone(ctx context.Context, candidate string) (bool, error) {
	respBody, err := c.doRequest(ctx, http.MethodGet, "/zones", nil)
	if err != nil {
		return false, err
	}
	var zones []zoneItem
	if err := json.Unmarshal(respBody, &zones); err != nil {
		return false, fmt.Errorf("failed to decode zones: %w", err)
	}
	found := false
	for _, z := range zones {
		name := strings.ToLower(strings.TrimSuffix(z.Name, "."))
		if z.ID.String() == "" {
			continue
		}
		c.zoneIDs.Store(name, z.ID.String())
		if name == candidate {
			found = true
		}
	}
	return found, nil
}

// zoneID 返回 zone 对应的 ID（带缓存，未命中时刷新 zone 列表）。
func (c *Client) zoneID(ctx context.Context, zone string) (string, error) {
	zone = strings.ToLower(zone)
	if v, ok := c.zoneIDs.Load(zone); ok {
		if id, ok := v.(string); ok {
			return id, nil
		}
	}
	found, err := c.lookupZone(ctx, zone)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("luadns zone not found for %s", zone)
	}
	v, _ := c.zoneIDs.Load(zone)
	id, _ := v.(string)
	return id, nil
}

// recordsPath 返回 zone records 集合路径。
func recordsPath(zoneID string) string {
	return "/zones/" + url.PathEscape(zoneID) + "/records"
}

// recordPath 返回单条记录路径。
func recordPath(zoneID, recordID string) string {
	return recordsPath(zoneID) + "/" + url.PathEscape(recordID)
}

// doRequest 执行 Basic 认证的 JSON 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.email, c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("luadns api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("luadns api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}
	return respBody, nil
}
