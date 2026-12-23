// Package hostinger 实现 Hostinger DNS API 的 ddns.DNSProvider。
//
// 认证为 Authorization: Bearer API Token。
// 基址 https://developers.hostinger.com/api/dns/v1。
//
// zone 经 GET /zones/{domain} 按 ZoneCandidates 探测；仅 404 试下一候选。
// 记录为 RRset：GET 列出整区；POST /zones/{domain}/records 新增单值；
// PATCH 按当前值替换；DELETE 须带 content，只删目标值。
// RecordInfo.ID 编码为 "相对名|类型|值"。GetRecords 跳过 is_disabled。
//
// 写路径加锁。同名存在 disabled 值时 PATCH/DELETE 返回 409，
// 回退 PUT overwrite 并保留 is_disabled。
//
// 构造：NewClient(token, opts…)。
package hostinger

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

// defaultBaseURL 为 Hostinger DNS API 基址。
const defaultBaseURL = "https://developers.hostinger.com/api/dns/v1"

// Client Hostinger DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // 查询域名 -> 已探测到的 zone
	mu         sync.Mutex // 串行化写路径，避免同名 RRset 并发覆盖
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Hostinger DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
		token:      strings.TrimSpace(strings.Trim(token, `"`)),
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

// zoneValue 为 RRset 中的一条值。
type zoneValue struct {
	Content    string `json:"content"`
	IsDisabled bool   `json:"is_disabled"`
}

// zoneRecord 为 GET /zones/{domain} 返回的一条 RRset。
type zoneRecord struct {
	Name    string      `json:"name"`
	Type    string      `json:"type"`
	TTL     int         `json:"ttl"`
	Records []zoneValue `json:"records"`
}

// addBody 为新增单条记录的请求体。
type addBody struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int    `json:"ttl,omitzero"`
}

// patchBody 为按当前值替换单条记录的请求体。
type patchBody struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Content    string `json:"content"`
	NewContent string `json:"new_content"`
	TTL        int    `json:"ttl,omitzero"`
}

// deleteBody 为按过滤器删除记录的请求体。
type deleteBody struct {
	Filters []deleteFilter `json:"filters"`
}

// deleteFilter 选中要删除的记录；带 content 时只删该值。省略 content 会删掉该 name+type 全部值。
type deleteFilter struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content,omitempty"`
}

// putZoneBody 为 PUT /zones/{domain} 覆盖指定 RRset 的请求体。
type putZoneBody struct {
	Overwrite bool         `json:"overwrite"`
	Zone      []zoneRecord `json:"zone"`
}

// httpStatusError 表示 Hostinger API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("hostinger api error: status %d, body: %s", e.status, e.body)
}

// AddRecord 添加 DNS 记录（POST /zones/{domain}/records）。写路径持有互斥锁。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(addBody{
		Name:    name,
		Type:    record.Type,
		Content: record.Value,
		TTL:     ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("adding Hostinger DNS record", "module", "hostinger", "zone", zone, "name", name, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, zonePath(zone)+"/records", payload); err != nil {
		return err
	}
	slog.Info("Hostinger DNS record added", "module", "hostinger", "zone", zone, "name", name, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 按当前值替换 DNS 记录（PATCH /zones/{domain}/records）。
// 旧值取自 RecordInfo.ID。同名存在 disabled 值导致 409 时，回退 PUT overwrite 并保留禁用标志。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("hostinger: current record value is required to modify")
	}
	old := record.ValueFromID()
	if old == "" {
		return fmt.Errorf("hostinger: current record value is required to modify")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(patchBody{
		Name:       name,
		Type:       record.Type,
		Content:    old,
		NewContent: record.Value,
		TTL:        ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("modifying Hostinger DNS record", "module", "hostinger", "zone", zone, "name", name)
	if _, err := c.doRequest(ctx, http.MethodPatch, zonePath(zone)+"/records", payload); err != nil {
		if !isConflict(err) {
			return err
		}
		if err := c.rewriteRRSet(ctx, zone, name, record.Type, record.TTL, func(recs []zoneValue) []zoneValue {
			return replaceValue(recs, old, record.Value)
		}); err != nil {
			return err
		}
	}
	slog.Info("Hostinger DNS record modified", "module", "hostinger", "zone", zone, "name", name, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（DELETE /zones/{domain}，须带 content 只删目标值）。
// 空值拒绝删除，避免清空整个 RRset。同名存在 disabled 值导致 409 时，回退 PUT overwrite。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	old := record.ValueFromID()
	if old == "" {
		return fmt.Errorf("hostinger: record value is required to delete")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	zone, name, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	rtype := record.Type
	if rtype == "" {
		rtype = "AAAA"
	}
	payload, err := json.Marshal(deleteBody{Filters: []deleteFilter{{
		Name:    name,
		Type:    rtype,
		Content: old,
	}}})
	if err != nil {
		return fmt.Errorf("failed to marshal delete: %w", err)
	}
	slog.Debug("deleting Hostinger DNS record", "module", "hostinger", "zone", zone, "name", name, "type", rtype)
	if _, err := c.doRequest(ctx, http.MethodDelete, zonePath(zone), payload); err != nil {
		if !isConflict(err) {
			return err
		}
		if err := c.rewriteRRSet(ctx, zone, name, rtype, record.TTL, func(recs []zoneValue) []zoneValue {
			return removeValue(recs, old)
		}); err != nil {
			return err
		}
	}
	slog.Info("Hostinger DNS record deleted", "module", "hostinger", "zone", zone, "name", name, "type", rtype)
	return nil
}

// GetRecords 查询 fulldomain 所属 zone 下指定类型的全部记录；空 recordType 返回全部类型。
// 跳过 is_disabled 的值。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Hostinger DNS records", "module", "hostinger", "zone", zone, "type", recordType)
	sets, err := c.listZoneRecords(ctx, zone)
	if err != nil {
		return nil, err
	}
	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, rs := range sets {
		if recordType != "" && !strings.EqualFold(rs.Type, recordType) {
			continue
		}
		rel := relativeName(rs.Name, zone)
		name := fqdn(zone, rel)
		for _, rec := range rs.Records {
			if rec.IsDisabled {
				continue
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%s|%s|%s", rel, rs.Type, rec.Content),
				Name:  name,
				Zone:  zone,
				Type:  rs.Type,
				Value: rec.Content,
				TTL:   rs.TTL,
			})
		}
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
		_, err := c.doRequest(ctx, http.MethodGet, zonePath(candidate), nil)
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

// listZoneRecords 读取 zone 下全部 RRset（含 disabled 值）。
func (c *Client) listZoneRecords(ctx context.Context, zone string) ([]zoneRecord, error) {
	body, err := c.doRequest(ctx, http.MethodGet, zonePath(zone), nil)
	if err != nil {
		return nil, err
	}
	var sets []zoneRecord
	if err := json.Unmarshal(body, &sets); err != nil {
		return nil, fmt.Errorf("failed to decode hostinger records: %w", err)
	}
	return sets, nil
}

// rewriteRRSet 用 PUT overwrite 回写单个 RRset，保留 disabled 标志。
func (c *Client) rewriteRRSet(ctx context.Context, zone, name, rtype string, ttl int, mutate func([]zoneValue) []zoneValue) error {
	sets, err := c.listZoneRecords(ctx, zone)
	if err != nil {
		return err
	}
	var current zoneRecord
	found := false
	for _, rs := range sets {
		if strings.EqualFold(rs.Type, rtype) && relativeName(rs.Name, zone) == name {
			current = rs
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("hostinger: rrset not found for %s %s", name, rtype)
	}
	next := mutate(slices.Clone(current.Records))
	if len(next) == 0 {
		// 省略 content，删除该 name+type 的整个 RRset
		payload, err := json.Marshal(deleteBody{Filters: []deleteFilter{{Name: name, Type: rtype}}})
		if err != nil {
			return fmt.Errorf("failed to marshal delete: %w", err)
		}
		_, err = c.doRequest(ctx, http.MethodDelete, zonePath(zone), payload)
		return err
	}
	if ttl <= 0 {
		ttl = current.TTL
	}
	payload, err := json.Marshal(putZoneBody{
		Overwrite: true,
		Zone: []zoneRecord{{
			Name:    name,
			Type:    rtype,
			TTL:     ddns.RecordTTL(ttl),
			Records: next,
		}},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal rrset: %w", err)
	}
	_, err = c.doRequest(ctx, http.MethodPut, zonePath(zone), payload)
	return err
}

// replaceValue 将第一条匹配 old 的值换成 new，并去掉多余的 new。
func replaceValue(recs []zoneValue, old, newVal string) []zoneValue {
	out := make([]zoneValue, 0, len(recs)+1)
	replaced := false
	for _, rec := range recs {
		if !replaced && rec.Content == old {
			rec.Content = newVal
			out = append(out, rec)
			replaced = true
			continue
		}
		if rec.Content == newVal {
			continue
		}
		out = append(out, rec)
	}
	if !replaced {
		out = append(out, zoneValue{Content: newVal})
	}
	return out
}

// removeValue 去掉第一条匹配 target 的值。
func removeValue(recs []zoneValue, target string) []zoneValue {
	out := make([]zoneValue, 0, len(recs))
	removed := false
	for _, rec := range recs {
		if !removed && rec.Content == target {
			removed = true
			continue
		}
		out = append(out, rec)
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

// isConflict 判断是否为官方 disabled 冲突 409。
func isConflict(err error) bool {
	return statusOf(err) == http.StatusConflict
}

// zonePath 返回 zone 资源路径。
func zonePath(zone string) string {
	return "/zones/" + url.PathEscape(zone)
}

// relativeName 将 API 返回的 name 规范为相对名（apex 为 "@"）。
func relativeName(name, zone string) string {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "" || name == "@" || name == zone {
		return "@"
	}
	if rel, ok := strings.CutSuffix(name, "."+zone); ok {
		return rel
	}
	return name
}

// fqdn 由 zone 与相对名拼出完整记录名。
func fqdn(zone, rel string) string {
	if rel == "" || rel == "@" {
		return zone
	}
	return rel + "." + zone
}

// doRequest 执行带 Bearer 的 JSON 请求，检查 2xx 并返回响应体。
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
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("hostinger api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read hostinger response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: httputil.TruncateForLog(string(respBody))}
	}
	return respBody, nil
}
