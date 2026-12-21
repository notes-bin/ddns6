// Package hetzner 实现 Hetzner DNS 的 ddns.DNSProvider。
//
// 使用带 DNS 权限的 API Token；zone 按 ZoneCandidates 探测。
//
// 构造：NewClient(token, opts…)。
package hetzner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 Hetzner Cloud DNS API 基址。
const defaultBaseURL = "https://api.hetzner.cloud/v1"

// Client Hetzner Cloud DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // zone 名称 -> zone ID
	mu         sync.Mutex // 串行化 RRset 读改写
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Hetzner DNS 客户端。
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

// zone 表示 Hetzner DNS Zone。
type zone struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// zoneResponse 为单 Zone API 响应。
type zoneResponse struct {
	Zone zone `json:"zone"`
}

// zonesResponse 为 Zone 列表 API 响应。
type zonesResponse struct {
	Zones []zone `json:"zones"`
}

// rrRecord 表示 RRset 中的单条记录值。
type rrRecord struct {
	Value string `json:"value"`
}

// rrset 表示 Hetzner RRset。
type rrset struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Type    string     `json:"type"`
	TTL     int        `json:"ttl"`
	Records []rrRecord `json:"records"`
}

// rrsetResponse 为 RRset API 响应。
type rrsetResponse struct {
	RRSet rrset `json:"rrset"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, rrName, err := c.resolveRRName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	ttl := ddns.RecordTTL(record.TTL)
	payload, err := json.Marshal(map[string]any{
		"ttl": ttl,
		"records": []map[string]string{
			{"value": record.Value},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}

	path := fmt.Sprintf("/zones/%d/rrsets/%s/%s/actions/add_records", zoneID, url.PathEscape(rrName), url.PathEscape(record.Type))
	slog.Debug("adding Hetzner DNS record", "module", "hetzner", "zone_id", zoneID, "name", rrName, "type", record.Type)
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.doRequest(ctx, http.MethodPost, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Hetzner DNS record added", "module", "hetzner", "name", rrName, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（读改写 set_records，保留兄弟值）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, rrName, err := c.resolveRRName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, err := c.getRRSet(ctx, zoneID, rrName, record.Type)
	if err != nil {
		return err
	}
	values := replaceHetzner(existing, record.ValueFromID(), record.Value)
	recs := make([]map[string]string, 0, len(values))
	for _, v := range values {
		recs = append(recs, map[string]string{"value": v})
	}
	ttl := ddns.RecordTTL(record.TTL)
	payload, err := json.Marshal(map[string]any{
		"ttl":     ttl,
		"records": recs,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}

	path := fmt.Sprintf("/zones/%d/rrsets/%s/%s/actions/set_records", zoneID, url.PathEscape(rrName), url.PathEscape(record.Type))
	_, err = c.doRequest(ctx, http.MethodPost, path, payload)
	return err
}

// getRRSet 读取单个 rrset 的当前值；404 视为空集。
func (c *Client) getRRSet(ctx context.Context, zoneID int64, rrName, recordType string) ([]string, error) {
	path := fmt.Sprintf("/zones/%d/rrsets/%s/%s", zoneID, url.PathEscape(rrName), url.PathEscape(recordType))
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var resp rrsetResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to decode hetzner rrset: %w", err)
	}
	out := make([]string, 0, len(resp.RRSet.Records))
	for _, rec := range resp.RRSet.Records {
		out = append(out, rec.Value)
	}
	return out, nil
}

func replaceHetzner(existing []string, oldValue, newValue string) []string {
	out := make([]string, 0, len(existing)+1)
	replaced := false
	for _, v := range existing {
		if !replaced && v == oldValue {
			out = append(out, newValue)
			replaced = true
			continue
		}
		if v == newValue {
			continue
		}
		out = append(out, v)
	}
	if !replaced {
		out = append(out, newValue)
	}
	return out
}

// DeleteRecord 删除 DNS 记录（移除指定值，若 rrset 为空则删除 rrset）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, rrName, err := c.resolveRRName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	oldValue := record.ValueFromID()

	payload, err := json.Marshal(map[string]any{
		"records": []map[string]string{
			{"value": oldValue},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}

	path := fmt.Sprintf("/zones/%d/rrsets/%s/%s/actions/remove_records", zoneID, url.PathEscape(rrName), url.PathEscape(record.Type))
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.doRequest(ctx, http.MethodPost, path, payload)
	return err
}

// GetRecords 查询 DNS 记录（列出 zone 下指定类型的全部 rrset）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneID, zoneName, _, err := c.resolveRRNameWithZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	var rrsets []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Type    string `json:"type"`
		TTL     int    `json:"ttl"`
		Records []struct {
			Value string `json:"value"`
		} `json:"records"`
	}
	const perPage = 50
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/zones/%d/rrsets?page=%d&per_page=%d", zoneID, page, perPage)
		if recordType != "" {
			path += "&type=" + url.QueryEscape(recordType)
		}
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			if isNotFound(err) {
				return nil, err
			}
			return nil, err
		}
		var resp struct {
			RRSets []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Type    string `json:"type"`
				TTL     int    `json:"ttl"`
				Records []struct {
					Value string `json:"value"`
				} `json:"records"`
			} `json:"rrsets"`
			Meta struct {
				Pagination struct {
					Page         int `json:"page"`
					LastPage     int `json:"last_page"`
					NextPage     int `json:"next_page"`
					TotalEntries int `json:"total_entries"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode hetzner rrsets: %w", err)
		}
		rrsets = append(rrsets, resp.RRSets...)
		if resp.Meta.Pagination.LastPage > 0 {
			if page >= resp.Meta.Pagination.LastPage {
				break
			}
			continue
		}
		if len(resp.RRSets) < perPage {
			break
		}
		if page == maxPages {
			return nil, fmt.Errorf("hetzner: rrset pagination exceeded maxPages=%d", maxPages)
		}
	}

	result := make([]ddns.RecordInfo, 0, len(rrsets))
	for _, set := range rrsets {
		if recordType != "" && !strings.EqualFold(set.Type, recordType) {
			continue
		}
		rrName := set.Name
		for _, rec := range set.Records {
			name := zoneName
			if rrName != "@" && rrName != "" {
				name = rrName + "." + zoneName
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%s|%s", set.ID, rec.Value),
				Name:  name,
				Zone:  zoneName,
				Type:  set.Type,
				Value: rec.Value,
				TTL:   set.TTL,
			})
		}
	}
	return result, nil
}

// resolveRRName 解析 zone ID 与 RR 名称。
func (c *Client) resolveRRName(ctx context.Context, name, zoneHint string) (zoneID int64, rrName string, err error) {
	id, _, rr, err := c.resolveRRNameWithZoneFromRecord(ctx, name, zoneHint)
	return id, rr, err
}

// resolveRRNameWithZone 解析 zone ID、zone 名与 RR 名称。
func (c *Client) resolveRRNameWithZone(ctx context.Context, fulldomain string) (zoneID int64, zoneName, rrName string, err error) {
	return c.resolveRRNameWithZoneFromRecord(ctx, fulldomain, "")
}

// resolveRRNameWithZoneFromRecord 从 RecordInfo 解析 zone 与 RR 名称。
func (c *Client) resolveRRNameWithZoneFromRecord(ctx context.Context, name, zoneHint string) (zoneID int64, zoneName, rrName string, err error) {
	root, sub := domainutil.SplitDomain(name, zoneHint)
	if root == "" {
		root = name
		sub = ""
	}
	id, zone, err := c.findZone(ctx, name, root)
	if err != nil {
		return 0, "", "", err
	}
	rr := sub
	if rr == "" || rr == "@" {
		rr = "@"
	}
	return id, zone, rr, nil
}

// httpStatusError 表示 Hetzner API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Hetzner API error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// findZone 查找 fulldomain 对应的 Hetzner zone。
// 按 domainutil.ZoneCandidates 从长到短探测；命中路径经 url.PathEscape。
// preferredRoot 非空时优先按该根域名直查并缓存，避免后缀探测。
func (c *Client) findZone(ctx context.Context, fulldomain, preferredRoot string) (int64, string, error) {
	if preferredRoot != "" {
		if v, ok := c.zoneCache.Load(preferredRoot); ok {
			if id, ok := v.(int64); ok {
				return id, preferredRoot, nil
			}
		}
		id, name, err := c.lookupZone(ctx, preferredRoot)
		if err == nil {
			c.zoneCache.Store(preferredRoot, id)
			return id, name, nil
		}
		if !isZoneMissing(err) {
			return 0, "", err
		}
	}

	candidate := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	for _, root := range domainutil.ZoneCandidates(candidate) {
		if v, ok := c.zoneCache.Load(root); ok {
			if id, ok := v.(int64); ok {
				return id, root, nil
			}
		}
		id, name, err := c.lookupZone(ctx, root)
		if err == nil {
			c.zoneCache.Store(root, id)
			if preferredRoot != "" {
				c.zoneCache.Store(preferredRoot, id)
			}
			return id, name, nil
		}
		if !isZoneMissing(err) {
			return 0, "", err
		}
	}
	return 0, "", fmt.Errorf("hetzner zone not found for %s", fulldomain)
}

// isZoneMissing 判断 lookup 失败是否仅为「该候选不存在」。
func isZoneMissing(err error) bool {
	if err == nil {
		return false
	}
	if isNotFound(err) {
		return true
	}
	return err.Error() == "zone not found"
}

// lookupZone 按精确名称查询一次 zone。
func (c *Client) lookupZone(ctx context.Context, root string) (int64, string, error) {
	body, err := c.doRequest(ctx, http.MethodGet, "/zones/"+url.PathEscape(root), nil)
	if err == nil {
		var resp zoneResponse
		if err := json.Unmarshal(body, &resp); err == nil && resp.Zone.ID != 0 {
			return resp.Zone.ID, strings.TrimSuffix(resp.Zone.Name, "."), nil
		}
	}

	listBody, err := c.doRequest(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(root), nil)
	if err != nil {
		return 0, "", err
	}
	var list zonesResponse
	if err := json.Unmarshal(listBody, &list); err != nil {
		return 0, "", err
	}
	for _, z := range list.Zones {
		if strings.EqualFold(strings.TrimSuffix(z.Name, "."), root) {
			return z.ID, root, nil
		}
	}
	return 0, "", fmt.Errorf("zone not found")
}

// doRequest 执行 Hetzner DNS HTTP 请求。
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
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hetzner api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read hetzner response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}
