// Package desec 实现 deSEC.io DNS 的 ddns.DNSProvider。
//
// 按 RRset 读写；写路径经互斥锁串行化，避免并发覆盖。
//
// 构造：NewClient(token, opts…)。Zone 按 ZoneCandidates 探测。
package desec

import (
	"bytes"
	"context"
	"encoding/json"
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

// defaultBaseURL 为 deSEC API v1 基址。
const defaultBaseURL = "https://desec.io/api/v1"

// Client deSEC DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // zone 名称存在即为已知（值为 struct{}）
	mu         sync.Mutex // 串行化 rrset 读改写，避免并发丢失记录
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 deSEC 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, options ...Option) *Client {
	c := &Client{
		token:      token,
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

// domainInfo 表示 deSEC 域名信息。
type domainInfo struct {
	Name string `json:"name"`
}

// rrset 表示 deSEC RRset。
type rrset struct {
	Subname string   `json:"subname"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, sub := splitRecord(record)
	existing, err := c.getRRSet(ctx, zone, sub, record.Type)
	if err != nil {
		return err
	}

	records := existing
	if slices.Contains(records, record.Value) {
		slog.Info("deSEC record already exists", "module", "desec", "zone", zone, "subname", sub, "type", record.Type)
		return nil
	}
	records = append(records, record.Value)

	ttl := ddns.RecordTTL(record.TTL)

	return c.putRRSets(ctx, zone, []rrset{{
		Subname: sub,
		Type:    record.Type,
		TTL:     ttl,
		Records: records,
	}})
}

// ModifyRecord 修改 DNS 记录（通过 PUT 覆盖 rrset 中的目标值）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, sub := splitRecord(record)
	records, err := c.getRRSet(ctx, zone, sub, record.Type)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("desec rrset not found for %s %s", sub, record.Type)
	}

	oldValue := record.ValueFromID()

	newRecords := make([]string, 0, len(records))
	replaced := false
	for _, v := range records {
		if !replaced && v == oldValue {
			newRecords = append(newRecords, record.Value)
			replaced = true
			continue
		}
		if v == record.Value {
			continue
		}
		newRecords = append(newRecords, v)
	}
	if !replaced {
		return fmt.Errorf("desec modify: old value %q not found in rrset for %s %s", oldValue, sub, record.Type)
	}

	ttl := ddns.RecordTTL(record.TTL)
	return c.putRRSets(ctx, zone, []rrset{{
		Subname: sub,
		Type:    record.Type,
		TTL:     ttl,
		Records: newRecords,
	}})
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, sub := splitRecord(record)
	records, err := c.getRRSet(ctx, zone, sub, record.Type)
	if err != nil {
		return err
	}

	oldValue := record.ValueFromID()

	newRecords := make([]string, 0, len(records))
	for _, v := range records {
		if v != oldValue && v != record.Value {
			newRecords = append(newRecords, v)
		}
	}

	ttl := ddns.RecordTTL(record.TTL)
	return c.putRRSets(ctx, zone, []rrset{{
		Subname: sub,
		Type:    record.Type,
		TTL:     ttl,
		Records: newRecords,
	}})
}

// GetRecords 查询 DNS 记录（列出 zone 下指定类型的全部 rrset）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, _, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	sets, err := c.listRRSets(ctx, zone, recordType)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, rs := range sets {
		if recordType != "" && !strings.EqualFold(rs.Type, recordType) {
			continue
		}
		sub := rs.Subname
		for _, v := range rs.Records {
			name := zone
			if sub != "" && sub != "@" {
				name = sub + "." + zone
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%s|%s", sub, v),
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

// getRRSet 获取指定 subname 与类型的 RRset 记录值。
func (c *Client) getRRSet(ctx context.Context, zone, sub, recordType string) ([]string, error) {
	body, err := c.doRequest(ctx, http.MethodGet, fmt.Sprintf("/domains/%s/rrsets/%s/%s/", url.PathEscape(zone), url.PathEscape(sub), url.PathEscape(recordType)), nil)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var rs rrset
	if err := json.Unmarshal(body, &rs); err != nil {
		return nil, fmt.Errorf("failed to decode desec rrset: %w", err)
	}
	return rs.Records, nil
}

// putRRSets 批量 PUT 更新 RRset。
func (c *Client) putRRSets(ctx context.Context, zone string, sets []rrset) error {
	payload, err := json.Marshal(sets)
	if err != nil {
		return fmt.Errorf("failed to marshal rrsets: %w", err)
	}
	slog.Debug("updating deSEC rrsets", "module", "desec", "zone", zone, "count", len(sets))
	_, err = c.doRequest(ctx, http.MethodPut, fmt.Sprintf("/domains/%s/rrsets/", url.PathEscape(zone)), payload)
	return err
}

// findZone 查找 fulldomain 对应的 deSEC zone 与子名。
// 无 zoneHint/缓存命中时按 domainutil.ZoneCandidates 从长到短探测。
// 有 zoneHint 或缓存命中时跳过 list domains 后缀探测。
func (c *Client) findZone(ctx context.Context, fulldomain, zoneHint string) (zone, sub string, err error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if zoneHint != "" {
		root, sub := domainutil.SplitDomain(fulldomain, zoneHint)
		root = strings.ToLower(root)
		if _, ok := c.zoneCache.Load(root); ok {
			return root, sub, nil
		}
		if err := c.cacheDomains(ctx); err != nil {
			return "", "", err
		}
		if _, ok := c.zoneCache.Load(root); ok {
			return root, sub, nil
		}
		return "", "", fmt.Errorf("desec zone not found for %s", fulldomain)
	}

	if zone, sub, ok := c.matchCachedZone(fulldomain); ok {
		return zone, sub, nil
	}
	if err := c.cacheDomains(ctx); err != nil {
		return "", "", err
	}
	if zone, sub, ok := c.matchCachedZone(fulldomain); ok {
		return zone, sub, nil
	}
	return "", "", fmt.Errorf("desec zone not found for %s", fulldomain)
}

// cacheDomains 列出账户域名并写入 zoneCache。
func (c *Client) cacheDomains(ctx context.Context) error {
	domains, err := c.listDomains(ctx)
	if err != nil {
		return err
	}
	for _, d := range domains {
		c.zoneCache.Store(strings.ToLower(d.Name), struct{}{})
	}
	return nil
}

// matchCachedZone 按 ZoneCandidates 从长到短匹配已缓存的 deSEC zone。
func (c *Client) matchCachedZone(fulldomain string) (zone, sub string, ok bool) {
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		if _, hit := c.zoneCache.Load(candidate); hit {
			_, sub = domainutil.SplitDomain(fulldomain, candidate)
			return candidate, sub, true
		}
	}
	return "", "", false
}

// splitRecord 将 RecordInfo 拆分为 zone 与 deSEC subname。
func splitRecord(record ddns.RecordInfo) (zone, sub string) {
	zone, sub = domainutil.SplitDomain(record.Name, record.Zone)
	sub = strings.ToLower(sub)
	if sub == "@" {
		sub = ""
	}
	return zone, sub
}

// httpStatusError 表示 deSEC API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("deSEC API error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// listDomains 分页列出账号下全部域名。deSEC 单页最多 500 条，必须带 cursor。
func (c *Client) listDomains(ctx context.Context) ([]domainInfo, error) {
	var all []domainInfo
	err := c.forEachCursorPage(ctx, "/domains/", nil, func(body []byte) error {
		var page []domainInfo
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("failed to decode desec domains: %w", err)
		}
		all = append(all, page...)
		return nil
	})
	return all, err
}

// listRRSets 分页列出 zone 下指定类型的全部 RRset。
func (c *Client) listRRSets(ctx context.Context, zone, recordType string) ([]rrset, error) {
	q := url.Values{}
	if recordType != "" {
		q.Set("type", recordType)
	}
	var all []rrset
	path := fmt.Sprintf("/domains/%s/rrsets/", url.PathEscape(zone))
	err := c.forEachCursorPage(ctx, path, q, func(body []byte) error {
		var page []rrset
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("failed to decode desec rrsets: %w", err)
		}
		all = append(all, page...)
		return nil
	})
	return all, err
}

// forEachCursorPage 跟随 deSEC cursor 分页；始终发送 cursor（空值表示第一页）。
func (c *Client) forEachCursorPage(ctx context.Context, path string, extra url.Values, handle func([]byte) error) error {
	cursor := ""
	seen := map[string]struct{}{}
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		q := extra.Clone()
		if q == nil {
			q = url.Values{}
		}
		q.Set("cursor", cursor)
		body, hdr, err := c.doRequestMeta(ctx, http.MethodGet, path+"?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if err := handle(body); err != nil {
			return err
		}
		next := providerkit.LinkRel(hdr, "next")
		if next == "" {
			return nil
		}
		u, err := url.Parse(next)
		if err != nil {
			return fmt.Errorf("desec pagination next link: %w", err)
		}
		nextCursor := u.Query().Get("cursor")
		if nextCursor == "" {
			return fmt.Errorf("desec pagination next link missing cursor")
		}
		if _, ok := seen[nextCursor]; ok {
			return fmt.Errorf("desec pagination cursor loop")
		}
		seen[nextCursor] = struct{}{}
		cursor = nextCursor
	}
	return fmt.Errorf("desec: pagination exceeded maxPages=%d", maxPages)
}

// doRequest 执行 deSEC HTTP 请求。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	respBody, _, err := c.doRequestMeta(ctx, method, path, body)
	return respBody, err
}

// doRequestMeta 执行 deSEC HTTP 请求并返回响应头（分页 Link）。
func (c *Client) doRequestMeta(ctx context.Context, method, path string, body []byte) ([]byte, http.Header, error) {
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("desec api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read desec response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, resp.Header, nil
}
