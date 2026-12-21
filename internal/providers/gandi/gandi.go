// Package gandi 实现 Gandi LiveDNS 的 ddns.DNSProvider。
//
// 使用 Personal Access Token，请求头 Authorization: Bearer；API 为 LiveDNS v5。
//
// Zone 优先校验 zoneHint，再按 ZoneCandidates 从长到短探测 GET /domains/{candidate}。
//
// 仅 HTTP 404 继续下一候选；401/403/5xx 立即返回，避免鉴权失败被报成 domain not found。
//
// 记录以 rrset 管理：相对名 apex 为 "@"。
//
// Add/Modify/Delete 对 RRset 做读改写，保留同名兄弟值。
//
// 构造：NewClient(token, opts…)。
package gandi

import (
	"bytes"
	"cmp"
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
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 Gandi LiveDNS API v5 基址。
const defaultBaseURL = "https://api.gandi.net/v5/livedns"

// Client Gandi LiveDNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // zone 名称存在即为已知（值为 struct{}）
	mu         sync.Mutex // 串行化 RRset 读改写
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Gandi LiveDNS 客户端。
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

// rrset 表示 Gandi LiveDNS RRset。
type rrset struct {
	Name   string   `json:"rrset_name"`
	Type   string   `json:"rrset_type"`
	TTL    int      `json:"rrset_ttl"`
	Values []string `json:"rrset_values"`
}

// rrsetWriteBody 为 PUT 写入 RRset 的请求体。
type rrsetWriteBody struct {
	TTL    int      `json:"rrset_ttl"`
	Values []string `json:"rrset_values"`
}

// AddRecord 添加 DNS 记录（读改写后 PUT 完整 RRset）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.mutate(ctx, record, "add")
}

// ModifyRecord 修改 DNS 记录（按旧值替换，保留兄弟值）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.mutate(ctx, record, "replace")
}

// mutate 对 Gandi RRset 做读改写。
func (c *Client) mutate(ctx context.Context, record ddns.RecordInfo, action string) error {
	zone, rrName, err := c.resolveRRName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	recordType := cmp.Or(record.Type, "AAAA")

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, found, err := c.getRRSet(ctx, zone, rrName, recordType)
	if err != nil {
		return err
	}
	values := append([]string{}, existing.Values...)
	oldValue := record.ValueFromID()
	switch action {
	case "add":
		if !containsGandi(values, record.Value) {
			values = append(values, record.Value)
		}
	case "replace":
		if !found {
			return fmt.Errorf("gandi rrset not found for %s %s", rrName, recordType)
		}
		values = replaceGandi(values, oldValue, record.Value)
	default:
		return fmt.Errorf("unknown gandi mutate action: %s", action)
	}

	payload, err := json.Marshal(rrsetWriteBody{
		TTL:    ddns.RecordTTL(record.TTL),
		Values: values,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}

	path := fmt.Sprintf("/domains/%s/records/%s/%s",
		url.PathEscape(zone), url.PathEscape(rrName), url.PathEscape(recordType))
	slog.Debug("writing Gandi LiveDNS record", "module", "gandi", "zone", zone, "name", rrName, "type", recordType)
	_, err = c.doRequest(ctx, http.MethodPut, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Gandi LiveDNS record written", "module", "gandi", "zone", zone, "name", rrName, "type", recordType, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（只去掉目标值，空集才 DELETE 整个 RRset）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, rrName, err := c.resolveRRName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	recordType := cmp.Or(record.Type, "AAAA")

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, found, err := c.getRRSet(ctx, zone, rrName, recordType)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/domains/%s/records/%s/%s",
		url.PathEscape(zone), url.PathEscape(rrName), url.PathEscape(recordType))
	if !found {
		return nil
	}
	remain := removeGandi(existing.Values, cmp.Or(record.ValueFromID(), record.Value))
	if len(remain) == 0 {
		slog.Debug("deleting Gandi LiveDNS record", "module", "gandi", "zone", zone, "name", rrName, "type", recordType)
		_, err = c.doRequest(ctx, http.MethodDelete, path, nil)
		if err != nil {
			return err
		}
		slog.Info("Gandi LiveDNS record deleted", "module", "gandi", "zone", zone, "name", rrName, "type", recordType)
		return nil
	}
	payload, err := json.Marshal(rrsetWriteBody{TTL: cmp.Or(existing.TTL, ddns.RecordTTL(record.TTL)), Values: remain})
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}
	_, err = c.doRequest(ctx, http.MethodPut, path, payload)
	return err
}

// getRRSet 读取单条 name/type RRset；404 视为不存在。
func (c *Client) getRRSet(ctx context.Context, zone, rrName, recordType string) (rrset, bool, error) {
	path := fmt.Sprintf("/domains/%s/records/%s/%s",
		url.PathEscape(zone), url.PathEscape(rrName), url.PathEscape(recordType))
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		if isNotFound(err) {
			return rrset{}, false, nil
		}
		return rrset{}, false, err
	}
	var rs rrset
	if err := json.Unmarshal(body, &rs); err != nil {
		// 部分响应为数组
		var list []rrset
		if err2 := json.Unmarshal(body, &list); err2 != nil {
			return rrset{}, false, fmt.Errorf("failed to decode gandi rrset: %w", err)
		}
		if len(list) == 0 {
			return rrset{}, false, nil
		}
		return list[0], true, nil
	}
	return rs, true, nil
}

func containsGandi(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func replaceGandi(values []string, oldValue, newValue string) []string {
	out := make([]string, 0, len(values)+1)
	replaced := false
	for _, v := range values {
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

func removeGandi(values []string, oldValue string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == oldValue {
			continue
		}
		out = append(out, v)
	}
	return out
}

// GetRecords 查询 DNS 记录（列出 zone 下指定类型的全部 rrset）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, _, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Gandi LiveDNS records", "module", "gandi", "zone", zone, "type", recordType)
	const perPage = 100
	sets, err := providerkit.CollectPages(ctx, func(ctx context.Context, page int) ([]rrset, bool, error) {
		q := url.Values{}
		if recordType != "" {
			q.Set("rrset_type", recordType)
		}
		q.Set("page", fmt.Sprint(page))
		q.Set("per_page", fmt.Sprint(perPage))
		path := fmt.Sprintf("/domains/%s/records?%s", url.PathEscape(zone), q.Encode())
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			if isNotFound(err) {
				return nil, false, nil
			}
			return nil, false, err
		}
		var pageSets []rrset
		if err := json.Unmarshal(body, &pageSets); err != nil {
			return nil, false, fmt.Errorf("failed to decode gandi records: %w", err)
		}
		return pageSets, len(pageSets) >= perPage, nil
	}, 1000)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, rs := range sets {
		if recordType != "" && !strings.EqualFold(rs.Type, recordType) {
			continue
		}
		rrName := rs.Name
		for _, v := range rs.Values {
			name := zone
			if rrName != "@" && rrName != "" {
				name = rrName + "." + zone
			}
			result = append(result, ddns.RecordInfo{
				ID:    fmt.Sprintf("%s|%s|%s", rrName, rs.Type, v),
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

// resolveRRName 解析 zone 与相对记录名（apex 为 "@"）。
func (c *Client) resolveRRName(ctx context.Context, name, zoneHint string) (zone, rrName string, err error) {
	zone, rrName, err = c.findZone(ctx, name, zoneHint)
	if err != nil {
		return "", "", err
	}
	if rrName == "" || rrName == "@" {
		rrName = "@"
	}
	return zone, rrName, nil
}

// findZone 查找 fulldomain 对应的 Gandi domain（zone）与相对记录名。
// 优先校验 zoneHint；再按 ZoneCandidates 从长到短探测。
// 仅 404 继续下一候选；401/403/5xx 立即返回，避免鉴权失败被报成 not found。
func (c *Client) findZone(ctx context.Context, fulldomain, zoneHint string) (zone, rrName string, err error) {
	candidate := strings.ToLower(strings.TrimSuffix(fulldomain, "."))

	try := func(z string) (string, string, bool, error) {
		z = strings.ToLower(strings.TrimSuffix(z, "."))
		if z == "" {
			return "", "", false, nil
		}
		if _, ok := c.zoneCache.Load(z); ok {
			_, sub := domainutil.SplitDomain(fulldomain, z)
			return z, sub, true, nil
		}
		if err := c.lookupDomain(ctx, z); err != nil {
			switch classifyZoneErr(err) {
			case providerkit.ZoneTryNext:
				return "", "", false, nil
			default:
				return "", "", false, err
			}
		}
		c.zoneCache.Store(z, struct{}{})
		_, sub := domainutil.SplitDomain(fulldomain, z)
		return z, sub, true, nil
	}

	if zoneHint != "" {
		if z, sub, ok, err := try(zoneHint); err != nil {
			return "", "", err
		} else if ok {
			return z, sub, nil
		}
	}

	for _, z := range domainutil.ZoneCandidates(candidate) {
		if found, sub, ok, err := try(z); err != nil {
			return "", "", err
		} else if ok {
			return found, sub, nil
		}
	}
	return "", "", fmt.Errorf("gandi domain not found for %s", fulldomain)
}

// lookupDomain 探测候选域名是否存在于 Gandi LiveDNS（GET /domains/{domain}）。
// 返回底层 HTTP 错误，由 findZone 区分 404 与鉴权失败。
func (c *Client) lookupDomain(ctx context.Context, domain string) error {
	_, err := c.doRequest(ctx, http.MethodGet, "/domains/"+url.PathEscape(domain), nil)
	return err
}

// httpStatusError 表示 Gandi API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Gandi API error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	return classifyZoneErr(err) == providerkit.ZoneTryNext
}

// classifyZoneErr 将 API 错误映射为 zone 探测动作（仅 404 可试下一候选）。
func classifyZoneErr(err error) providerkit.ZoneProbeAction {
	he, ok := errors.AsType[*httpStatusError](err)
	if !ok {
		return providerkit.ZoneAbort
	}
	return providerkit.ClassifyZoneHTTP(he.status)
}

// doRequest 执行 Gandi LiveDNS HTTP 请求（Bearer Token）。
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
		return nil, fmt.Errorf("gandi api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read gandi response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}
