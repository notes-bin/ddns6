// Package gcore 实现 Gcore Managed DNS 的 ddns.DNSProvider。
//
// 认证为 Authorization: apikey <API Key>（无方案前缀时自动补全）。
// 基址 https://api.gcore.com/dns/v2。
//
// zone 经 GET /zones/{name} 按 ZoneCandidates 探测；仅 404 试下一候选。
// 记录以 RRset 管理：列表 GET /zones/{zone}/rrsets（offset/limit 分页）；
// 创建 POST、更新 PUT、删除 DELETE，路径为 /zones/{zone}/{fqdn}/{type}。
// rrset 名为 FQDN（无尾点）。RecordInfo.ID 编码为 "FQDN|类型|值"。
//
// Modify 读改写以保留同名其它值、disabled 记录、pickers 与 meta。
// GetRecords 跳过 enabled=false。Add 遇到同值 disabled 则重新启用。
// 写路径加锁，避免并发读改写覆盖。
//
// 构造：NewClient(apiKey, opts…)。
package gcore

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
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
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	// defaultBaseURL 为 Gcore DNS API v2 基址。
	defaultBaseURL = "https://api.gcore.com/dns/v2"
	// pageSize 为列出 RRset 时每页条数。
	pageSize = 100
)

// Client Gcore DNS API 客户端。
type Client struct {
	authorization string
	baseURL       string
	httpClient    *http.Client
	zoneCache     sync.Map   // 查询域名 -> 已探测到的 zone
	mu            sync.Mutex // 串行化 RRset 读改写
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Gcore DNS 客户端。
// apiKey 可带或不带 "apikey " 前缀。默认使用 httputil.NewHTTPClient。
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{
		authorization: normalizeAuthorization(apiKey),
		baseURL:       defaultBaseURL,
		httpClient:    httputil.NewHTTPClient(15 * time.Second),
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

// normalizeAuthorization 去除空白与引号；无方案前缀时补 "apikey "。
func normalizeAuthorization(key string) string {
	key = strings.Trim(strings.TrimSpace(key), `"`)
	if key == "" {
		return key
	}
	if strings.HasPrefix(strings.ToLower(key), "apikey ") {
		return key
	}
	return "apikey " + key
}

// resourceRecord 为 RRset 中的一条值；content 按类型为字符串或数字数组。
// Enabled 用指针区分缺省（视为启用）与显式 false。
type resourceRecord struct {
	Content []any          `json:"content"`
	Enabled *bool          `json:"enabled,omitzero"`
	Meta    map[string]any `json:"meta,omitzero"`
}

// rrset 为 Gcore RRset。
type rrset struct {
	Name            string           `json:"name"`
	Type            string           `json:"type"`
	TTL             int              `json:"ttl"`
	ResourceRecords []resourceRecord `json:"resource_records"`
	Meta            map[string]any   `json:"meta,omitzero"`
	Pickers         []map[string]any `json:"pickers,omitzero"`
}

// rrsetList 为 GET /zones/{zone}/rrsets 响应。
type rrsetList struct {
	RRSets      []rrset `json:"rrsets"`
	TotalAmount int     `json:"total_amount"`
}

// rrsetWrite 为创建/更新 RRset 的请求体。
type rrsetWrite struct {
	TTL             int              `json:"ttl"`
	ResourceRecords []resourceRecord `json:"resource_records"`
	Meta            map[string]any   `json:"meta,omitzero"`
	Pickers         []map[string]any `json:"pickers,omitzero"`
}

// httpStatusError 表示 Gcore API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("gcore api error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// AddRecord 向 RRset 追加一条记录；RRset 不存在则创建。已存在相同启用值则跳过。
// 同值曾被禁用则重新启用。写路径持有互斥锁。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	existing, found, err := c.getRRSet(ctx, zone, name, record.Type)
	if err != nil {
		return err
	}
	ttl := ddns.RecordTTL(record.TTL)
	recs := []resourceRecord{newEnabledRecord(record.Value)}
	if found {
		if existing.TTL > 0 {
			ttl = existing.TTL
		}
		recs = slices.Clone(existing.ResourceRecords)
		switch {
		case hasEnabledValue(recs, record.Value):
			return nil
		case enableValue(recs, record.Value):
			// 同值曾被禁用：重新启用，避免重复地址
		default:
			recs = append(recs, newEnabledRecord(record.Value))
		}
	}
	slog.Debug("adding Gcore DNS record", "module", "gcore", "zone", zone, "name", name, "type", record.Type)
	if err := c.putRRSet(ctx, zone, name, record.Type, ttl, recs, existing, found); err != nil {
		return err
	}
	slog.Info("Gcore DNS record added", "module", "gcore", "zone", zone, "name", name, "ipv6", record.Value)
	return nil
}

// ModifyRecord 将 RRset 中的旧值替换为新值，保留其它同名记录、disabled 值、pickers 与 meta。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	existing, found, err := c.getRRSet(ctx, zone, name, record.Type)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("gcore: rrset not found for %s %s", name, record.Type)
	}
	old := record.ValueFromID()
	recs := replaceRecord(slices.Clone(existing.ResourceRecords), old, record.Value)
	slog.Debug("modifying Gcore DNS record", "module", "gcore", "zone", zone, "name", name)
	if err := c.putRRSet(ctx, zone, name, record.Type, ddns.RecordTTL(record.TTL), recs, existing, true); err != nil {
		return err
	}
	slog.Info("Gcore DNS record modified", "module", "gcore", "zone", zone, "name", name, "ipv6", record.Value)
	return nil
}

// DeleteRecord 从 RRset 去掉目标值；空集则删除整个 RRset。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	rtype := record.Type
	if rtype == "" {
		rtype = "AAAA"
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	existing, found, err := c.getRRSet(ctx, zone, name, rtype)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	remain := removeRecord(existing.ResourceRecords, record.ValueFromID())
	path := rrsetPath(zone, name, rtype)
	if len(remain) == 0 {
		slog.Debug("deleting Gcore DNS rrset", "module", "gcore", "zone", zone, "name", name, "type", rtype)
		if _, err := c.doRequest(ctx, http.MethodDelete, path, nil); err != nil && !isNotFound(err) {
			return err
		}
		slog.Info("Gcore DNS record deleted", "module", "gcore", "zone", zone, "name", name, "type", rtype)
		return nil
	}
	if err := c.putRRSet(ctx, zone, name, rtype, existing.TTL, remain, existing, true); err != nil {
		return err
	}
	slog.Info("Gcore DNS record deleted", "module", "gcore", "zone", zone, "name", name, "type", rtype)
	return nil
}

// GetRecords 列出 zone 下指定类型的全部记录（自动翻页）；空 recordType 返回全部类型。
// 跳过 enabled=false 的值。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Gcore DNS records", "module", "gcore", "zone", zone, "type", recordType)

	sets, err := providerkit.CollectPages(ctx, func(ctx context.Context, page int) ([]rrset, bool, error) {
		offset := (page - 1) * pageSize
		path := fmt.Sprintf("/zones/%s/rrsets?limit=%d&offset=%d", url.PathEscape(zone), pageSize, offset)
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, false, err
		}
		var list rrsetList
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, false, fmt.Errorf("failed to decode gcore rrsets: %w", err)
		}
		hasMore := len(list.RRSets) > 0 && (offset+len(list.RRSets) < list.TotalAmount || (list.TotalAmount == 0 && len(list.RRSets) == pageSize))
		return list.RRSets, hasMore, nil
	}, 100)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, rs := range sets {
		if recordType != "" && !strings.EqualFold(rs.Type, recordType) {
			continue
		}
		name := strings.TrimSuffix(strings.ToLower(rs.Name), ".")
		for _, rec := range rs.ResourceRecords {
			if !recordEnabled(rec) {
				continue
			}
			v := recordContent(rec)
			if v == "" {
				continue
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%s|%s|%s", name, rs.Type, v),
				Name:  name,
				Zone:  zone,
				Type:  rs.Type,
				Value: v,
				TTL:   rs.TTL,
			})
		}
	}
	return result, nil
}

// resolve 解析 zone 与记录 FQDN。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zone, fqdn string, err error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if zoneHint != "" {
		zone = strings.ToLower(strings.TrimSuffix(zoneHint, "."))
	} else {
		zone, err = c.findZone(ctx, name)
		if err != nil {
			return "", "", err
		}
	}
	_, rel := domainutil.SplitDomain(name, zone)
	if rel == "" || rel == "@" {
		return zone, zone, nil
	}
	if name == zone || strings.HasSuffix(name, "."+zone) {
		return zone, name, nil
	}
	return zone, rel + "." + zone, nil
}

// findZone 按 ZoneCandidates 探测 zone；仅 404 继续下一候选。
func (c *Client) findZone(ctx context.Context, fulldomain string) (string, error) {
	return providerkit.ResolveZone(ctx, &c.zoneCache, fulldomain, func(ctx context.Context, candidate string) (bool, error) {
		_, err := c.doRequest(ctx, http.MethodGet, "/zones/"+url.PathEscape(candidate), nil)
		switch providerkit.ClassifyZoneHTTP(statusOf(err)) {
		case providerkit.ZoneFound:
			return true, nil
		case providerkit.ZoneTryNext:
			return false, nil
		default:
			if err == nil {
				return true, nil
			}
			return false, err
		}
	})
}

// getRRSet 读取单条 RRset；404 视为不存在。
func (c *Client) getRRSet(ctx context.Context, zone, name, recordType string) (rrset, bool, error) {
	body, err := c.doRequest(ctx, http.MethodGet, rrsetPath(zone, name, recordType), nil)
	if err != nil {
		if isNotFound(err) {
			return rrset{}, false, nil
		}
		return rrset{}, false, err
	}
	var rs rrset
	if err := json.Unmarshal(body, &rs); err != nil {
		return rrset{}, false, fmt.Errorf("failed to decode gcore rrset: %w", err)
	}
	return rs, true, nil
}

// putRRSet 写入 RRset；exists 为 true 时 PUT 覆盖，否则 POST 创建。回写原 pickers/meta。
func (c *Client) putRRSet(ctx context.Context, zone, name, recordType string, ttl int, recs []resourceRecord, existing rrset, exists bool) error {
	payload, err := json.Marshal(rrsetWrite{
		TTL:             ttl,
		ResourceRecords: recs,
		Meta:            existing.Meta,
		Pickers:         existing.Pickers,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal rrset: %w", err)
	}
	method := http.MethodPost
	if exists {
		method = http.MethodPut
	}
	_, err = c.doRequest(ctx, method, rrsetPath(zone, name, recordType), payload)
	return err
}

// rrsetPath 返回 RRset 资源路径。
func rrsetPath(zone, name, recordType string) string {
	return "/zones/" + url.PathEscape(zone) + "/" + url.PathEscape(name) + "/" + url.PathEscape(recordType)
}

// newEnabledRecord 构造一条启用的单值记录。
func newEnabledRecord(value string) resourceRecord {
	return resourceRecord{Content: []any{value}, Enabled: new(true)}
}

// recordEnabled 缺省视为启用。
func recordEnabled(rec resourceRecord) bool {
	return rec.Enabled == nil || *rec.Enabled
}

// recordContent 取出记录首个 content 字符串。
func recordContent(rec resourceRecord) string {
	if len(rec.Content) == 0 {
		return ""
	}
	return fmt.Sprint(rec.Content[0])
}

// hasEnabledValue 判断是否已有相同启用值。
func hasEnabledValue(recs []resourceRecord, value string) bool {
	return slices.ContainsFunc(recs, func(rec resourceRecord) bool {
		return recordEnabled(rec) && recordContent(rec) == value
	})
}

// enableValue 若存在相同禁用值则启用它，返回是否命中。
func enableValue(recs []resourceRecord, value string) bool {
	for i, rec := range recs {
		if recordContent(rec) == value && !recordEnabled(rec) {
			recs[i].Enabled = new(true)
			return true
		}
	}
	return false
}

// replaceRecord 将第一条匹配 old 的记录换成 new，并去掉多余的 new。
func replaceRecord(recs []resourceRecord, old, newVal string) []resourceRecord {
	out := make([]resourceRecord, 0, len(recs)+1)
	replaced := false
	for _, rec := range recs {
		v := recordContent(rec)
		if !replaced && v == old {
			rec.Content = []any{newVal}
			rec.Enabled = new(true)
			out = append(out, rec)
			replaced = true
			continue
		}
		if v == newVal {
			continue
		}
		out = append(out, rec)
	}
	if !replaced {
		out = append(out, newEnabledRecord(newVal))
	}
	return out
}

// removeRecord 去掉第一条匹配 target 的记录，保留其余（含 disabled）。
func removeRecord(recs []resourceRecord, target string) []resourceRecord {
	out := make([]resourceRecord, 0, len(recs))
	removed := false
	for _, rec := range recs {
		if !removed && recordContent(rec) == target {
			removed = true
			continue
		}
		out = append(out, rec)
	}
	return out
}

// replaceValue 将切片中的 old 换成 new；未找到 old 则追加 new，并去掉已等于 new 的项。
func replaceValue(values []string, old, newVal string) []string {
	out := make([]string, 0, len(values)+1)
	replaced := false
	for _, v := range values {
		if !replaced && v == old {
			out = append(out, newVal)
			replaced = true
			continue
		}
		if v == newVal {
			continue
		}
		out = append(out, v)
	}
	if !replaced {
		out = append(out, newVal)
	}
	return out
}

// removeValue 去掉切片中等于 target 的第一项。
func removeValue(values []string, target string) []string {
	out := make([]string, 0, len(values))
	removed := false
	for _, v := range values {
		if !removed && v == target {
			removed = true
			continue
		}
		out = append(out, v)
	}
	return out
}

// statusOf 从错误中提取 HTTP 状态；成功为 200。
func statusOf(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if he, ok := errors.AsType[*httpStatusError](err); ok {
		return he.status
	}
	return 0
}

// doRequest 执行带 Authorization 的 JSON 请求，检查 2xx 并返回响应体。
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
	req.Header.Set("Authorization", c.authorization)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("gcore api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read gcore response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: httputil.TruncateForLog(string(respBody))}
	}
	return respBody, nil
}
