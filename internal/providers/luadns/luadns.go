// Package luadns 实现 LuaDNS 的 ddns.DNSProvider。
//
// 认证为 HTTP Basic（邮箱 + API Key），基址 https://api.luadns.com/v1。
//
// 经 GET /zones 解析 zone ID 并缓存；记录 CRUD 在 /zones/{id}/records。
// 列表接口使用 limit/page 分页，依据 X-Total-Pages（或 X-Pages-Count）读完所有页。
// API 侧记录名为带尾点的 FQDN；本包对外统一去掉尾点。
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

// defaultBaseURL 为 LuaDNS API 基址。
const defaultBaseURL = "https://api.luadns.com/v1"

// pageLimit 为列表分页每页条数（API 允许 1..500）。
const pageLimit = 500

// maxPages 为分页安全上限，超出且仍有剩余页时返回错误，避免静默截断。
const maxPages = 100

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
	zone, body, err := c.writeTarget(ctx, record)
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
	zone, body, err := c.writeTarget(ctx, record)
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
	zone, err := c.resolveWriteZone(ctx, record)
	if err != nil {
		return err
	}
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
	items, err := c.listRecords(ctx, id)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(items))
	for _, r := range items {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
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
// Zone 为空时先经 ResolveZone 解析，避免 SplitDomain 仅按末两段猜测。
func (c *Client) writeTarget(ctx context.Context, record ddns.RecordInfo) (zone string, body []byte, err error) {
	zone, sub, err := c.splitWriteName(ctx, record)
	if err != nil {
		return "", nil, err
	}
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

// resolveWriteZone 返回写路径使用的 zone 名。
func (c *Client) resolveWriteZone(ctx context.Context, record ddns.RecordInfo) (string, error) {
	zone, _, err := c.splitWriteName(ctx, record)
	return zone, err
}

// splitWriteName 在 Zone 为空时先 ResolveZone，再 SplitDomain。
func (c *Client) splitWriteName(ctx context.Context, record ddns.RecordInfo) (zone, sub string, err error) {
	zoneHint := record.Zone
	if zoneHint == "" {
		zoneHint, err = providerkit.ResolveZone(ctx, &c.zoneCache, record.Name, c.lookupZone)
		if err != nil {
			return "", "", err
		}
	}
	zone, sub = domainutil.SplitDomain(record.Name, zoneHint)
	return zone, sub, nil
}

// lookupZone 列出账号下全部 zone 并缓存其 ID，返回 candidate 是否存在。
// 若 zoneIDs 缓存已含 candidate，直接命中，避免重复全量拉取。
func (c *Client) lookupZone(ctx context.Context, candidate string) (bool, error) {
	if _, ok := c.zoneIDs.Load(candidate); ok {
		return true, nil
	}
	if err := c.listZones(ctx); err != nil {
		return false, err
	}
	_, found := c.zoneIDs.Load(candidate)
	return found, nil
}

// listZones 分页拉取全部 zone 并写入 zoneIDs 缓存。
func (c *Client) listZones(ctx context.Context) error {
	for page := 1; page <= maxPages; page++ {
		path := paginatedPath("/zones", page)
		hdr, respBody, err := c.doRequestWithHeaders(ctx, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		var zones []zoneItem
		if err := json.Unmarshal(respBody, &zones); err != nil {
			return fmt.Errorf("failed to decode zones: %w", err)
		}
		for _, z := range zones {
			name := strings.ToLower(strings.TrimSuffix(z.Name, "."))
			if z.ID.String() == "" {
				continue
			}
			c.zoneIDs.Store(name, z.ID.String())
		}
		done, err := paginationDone(hdr, page, len(zones))
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
	return fmt.Errorf("luadns zones pagination exceeded max pages (%d) with more remaining", maxPages)
}

// listRecords 分页拉取指定 zone 下全部记录。
func (c *Client) listRecords(ctx context.Context, zoneID string) ([]recordItem, error) {
	var all []recordItem
	for page := 1; page <= maxPages; page++ {
		path := paginatedPath(recordsPath(zoneID), page)
		hdr, respBody, err := c.doRequestWithHeaders(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var items []recordItem
		if err := json.Unmarshal(respBody, &items); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		all = append(all, items...)
		done, err := paginationDone(hdr, page, len(items))
		if err != nil {
			return nil, err
		}
		if done {
			return all, nil
		}
	}
	return nil, fmt.Errorf("luadns records pagination exceeded max pages (%d) with more remaining", maxPages)
}

// paginatedPath 为列表路径附加 limit/page 查询参数。
func paginatedPath(base string, page int) string {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(pageLimit))
	q.Set("page", strconv.Itoa(page))
	return base + "?" + q.Encode()
}

// paginationDone 根据 X-Total-Pages / X-Pages-Count 或本页条数判断是否已读完。
// 若响应声明的总页数超过 maxPages 且当前页未到末页，返回错误。
func paginationDone(hdr http.Header, page, itemCount int) (bool, error) {
	if total := totalPages(hdr); total > 0 {
		if total > maxPages && page >= maxPages {
			return false, fmt.Errorf("luadns pagination total pages %d exceeds max (%d)", total, maxPages)
		}
		return page >= total, nil
	}
	// 无总页头时：本页未满一页则视为结束。
	return itemCount < pageLimit, nil
}

// totalPages 从响应头读取总页数；优先 X-Total-Pages，其次 X-Pages-Count。
func totalPages(hdr http.Header) int {
	for _, key := range []string{"X-Total-Pages", "X-Pages-Count"} {
		v := hdr.Get(key)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			continue
		}
		return n
	}
	return 0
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
	_, respBody, err := c.doRequestWithHeaders(ctx, method, path, body)
	return respBody, err
}

// doRequestWithHeaders 与 doRequest 相同，额外返回响应头（供分页读取）。
func (c *Client) doRequestWithHeaders(ctx context.Context, method, path string, body []byte) (http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.email, c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("luadns api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("luadns api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}
	return resp.Header.Clone(), respBody, nil
}
