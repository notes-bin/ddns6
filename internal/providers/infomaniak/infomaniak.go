// Package infomaniak 实现 Infomaniak DNS 的 ddns.DNSProvider。
//
// 使用 Bearer Token 调用 Infomaniak API v2（zones / records）。
//
// Zone 优先校验 zoneHint（GET records 探测存在性），再试 /2/domains/{name}/zones，最后按 ZoneCandidates。
//
// domains 响应无明确后缀匹配时不回退到列表首项，避免绑错 zone。
//
// 记录字段：source 为相对主机名（apex 为空字符串），target 为记录值。
//
// 成功响应要求 result=success。
//
// 构造：NewClient(token, opts…)。
package infomaniak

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
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 Infomaniak 公共 API 基址。
const defaultBaseURL = "https://api.infomaniak.com"

// Client Infomaniak DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // fulldomain/根域提示 -> zone FQDN
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Infomaniak DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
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

// apiEnvelope 为 Infomaniak 通用响应外壳。
type apiEnvelope struct {
	Result string          `json:"result"`
	Data   json.RawMessage `json:"data"`
	Page   int             `json:"page"`
	Pages  int             `json:"pages"`
}

// zoneInfo 表示 domains/.../zones 返回的 zone 条目。
type zoneInfo struct {
	FQDN string `json:"fqdn"`
}

// dnsRecord 表示 zones/.../records 返回的记录。
type dnsRecord struct {
	ID     int64  `json:"id"`
	Type   string `json:"type"`
	Source string `json:"source"`
	Target string `json:"target"`
	TTL    int    `json:"ttl"`
}

// createRecordBody 创建 DNS 记录请求体。
type createRecordBody struct {
	Type   string `json:"type"`
	Source string `json:"source"`
	Target string `json:"target"`
	TTL    int    `json:"ttl"`
}

// updateRecordBody 更新 DNS 记录请求体。
type updateRecordBody struct {
	Target string `json:"target"`
	TTL    int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
// source 为相对主机名；apex 使用空字符串（Infomaniak API 约定）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, err := c.findZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	source := recordSource(record.Name, zone)
	ttl := ddns.RecordTTL(record.TTL)

	body, err := json.Marshal(createRecordBody{
		Type:   record.Type,
		Source: source,
		Target: record.Value,
		TTL:    ttl,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/2/zones/%s/records", url.PathEscape(zone))
	slog.Debug("adding Infomaniak DNS record", "module", "infomaniak", "zone", zone, "source", source, "type", record.Type)

	_, err = c.doRequest(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}

	slog.Info("Infomaniak DNS record added successfully", "module", "infomaniak", "zone", zone, "source", source, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT target/ttl）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, err := c.findZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	body, err := json.Marshal(updateRecordBody{
		Target: record.Value,
		TTL:    ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/2/zones/%s/records/%s", url.PathEscape(zone), url.PathEscape(record.ID))
	slog.Debug("modifying Infomaniak DNS record", "module", "infomaniak", "zone", zone, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodPut, path, body)
	if err != nil {
		return err
	}

	slog.Info("Infomaniak DNS record modified successfully", "module", "infomaniak", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, err := c.findZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	path := fmt.Sprintf("/2/zones/%s/records/%s", url.PathEscape(zone), url.PathEscape(record.ID))
	slog.Debug("deleting Infomaniak DNS record", "module", "infomaniak", "zone", zone, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}

	slog.Info("Infomaniak DNS record deleted successfully", "module", "infomaniak", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 zone 下全部记录后按类型过滤）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}

	slog.Debug("querying Infomaniak DNS records", "module", "infomaniak", "zone", zone, "type", recordType)

	records, err := c.listRecords(ctx, zone)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		result = append(result, ddns.RecordInfo{
			ID:    strconv.FormatInt(r.ID, 10),
			Name:  recordName(r.Source, zone),
			Zone:  zone,
			Type:  r.Type,
			Value: r.Target,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// findZone 解析 fulldomain 对应的 Infomaniak zone FQDN。
// 优先校验 zoneHint；否则先试 /2/domains/{name}/zones，再按 ZoneCandidates 探测。
// 仅 404 / 探测未命中可试下一候选；401/403/5xx 等立即返回。
func (c *Client) findZone(ctx context.Context, fulldomain, zoneHint string) (string, error) {
	fulldomain = normalizeFQDN(fulldomain)
	zoneHint = normalizeFQDN(zoneHint)

	if zoneHint != "" {
		if v, ok := c.zoneCache.Load(zoneHint); ok {
			if z, ok := v.(string); ok {
				return z, nil
			}
		}
		exists, err := c.zoneExists(ctx, zoneHint)
		if err != nil {
			return "", err
		}
		if exists {
			c.zoneCache.Store(zoneHint, zoneHint)
			if fulldomain != "" {
				c.zoneCache.Store(fulldomain, zoneHint)
			}
			return zoneHint, nil
		}
	}

	if fulldomain == "" {
		return "", fmt.Errorf("infomaniak zone not found: empty domain")
	}
	if v, ok := c.zoneCache.Load(fulldomain); ok {
		if z, ok := v.(string); ok {
			return z, nil
		}
	}

	zone, err := c.lookupZoneViaDomains(ctx, fulldomain)
	if err != nil {
		if classifyZoneErr(err) != providerkit.ZoneTryNext {
			return "", err
		}
	} else if zone != "" {
		c.zoneCache.Store(fulldomain, zone)
		return zone, nil
	}

	for _, cand := range domainutil.ZoneCandidates(fulldomain) {
		if v, ok := c.zoneCache.Load(cand); ok {
			if z, ok := v.(string); ok {
				c.zoneCache.Store(fulldomain, z)
				return z, nil
			}
		}
		zone, err := c.lookupZoneViaDomains(ctx, cand)
		if err != nil {
			if classifyZoneErr(err) != providerkit.ZoneTryNext {
				return "", err
			}
		} else if zone != "" {
			c.zoneCache.Store(cand, zone)
			c.zoneCache.Store(fulldomain, zone)
			return zone, nil
		}
		exists, err := c.zoneExists(ctx, cand)
		if err != nil {
			return "", err
		}
		if exists {
			c.zoneCache.Store(cand, cand)
			c.zoneCache.Store(fulldomain, cand)
			return cand, nil
		}
	}
	return "", fmt.Errorf("infomaniak zone not found for %s", fulldomain)
}

// lookupZoneViaDomains 调用 GET /2/domains/{name}/zones，在返回列表中取与 name 相等或为其后缀的最长 fqdn。
// 无匹配时返回空字符串与 nil（不回退到列表第一项），由调用方试下一候选。
func (c *Client) lookupZoneViaDomains(ctx context.Context, name string) (string, error) {
	path := fmt.Sprintf("/2/domains/%s/zones", url.PathEscape(name))
	data, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	var zones []zoneInfo
	if err := json.Unmarshal(data, &zones); err != nil {
		return "", fmt.Errorf("failed to decode infomaniak zones: %w", err)
	}
	name = normalizeFQDN(name)
	var best string
	for _, z := range zones {
		fqdn := normalizeFQDN(z.FQDN)
		if fqdn == "" {
			continue
		}
		if fqdn == name || strings.HasSuffix(name, "."+fqdn) {
			if best == "" || len(fqdn) > len(best) {
				best = fqdn
			}
		}
	}
	return best, nil
}

// zoneExists 通过列出 records 探测 zone 是否存在。
// 仅将 404 视为不存在；鉴权失败等错误原样返回，避免被当成 not found。
func (c *Client) zoneExists(ctx context.Context, zone string) (bool, error) {
	path := fmt.Sprintf("/2/zones/%s/records", url.PathEscape(zone))
	_, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err == nil {
		return true, nil
	}
	if classifyZoneErr(err) == providerkit.ZoneTryNext {
		return false, nil
	}
	return false, err
}

// httpStatusError 表示 Infomaniak API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("infomaniak api error: status %d, body: %s", e.status, e.body)
}

// classifyZoneErr 将 API 错误映射为 zone 探测动作（仅 404 可试下一候选）。
func classifyZoneErr(err error) providerkit.ZoneProbeAction {
	he, ok := errors.AsType[*httpStatusError](err)
	if !ok {
		return providerkit.ZoneAbort
	}
	return providerkit.ClassifyZoneHTTP(he.status)
}

// listRecords 分页列出 zone 下全部记录。发送 page 后响应带 pages 字段。
func (c *Client) listRecords(ctx context.Context, zone string) ([]dnsRecord, error) {
	const perPage = 100
	var all []dnsRecord
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/2/zones/%s/records?page=%d&per_page=%d", url.PathEscape(zone), page, perPage)
		env, err := c.doRequestEnvelope(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var records []dnsRecord
		if len(env.Data) > 0 && string(env.Data) != "null" {
			if err := json.Unmarshal(env.Data, &records); err != nil {
				return nil, fmt.Errorf("failed to decode infomaniak records: %w", err)
			}
		}
		all = append(all, records...)
		if env.Pages > 0 {
			if page >= env.Pages {
				return all, nil
			}
			continue
		}
		if len(records) < perPage {
			return all, nil
		}
	}
	return nil, fmt.Errorf("infomaniak: records pagination exceeded maxPages=%d", maxPages)
}

// doRequest 执行 Bearer 认证 HTTP 请求；成功时要求 result==success，并返回 data 字段。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	env, err := c.doRequestEnvelope(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return []byte("null"), nil
	}
	return env.Data, nil
}

// doRequestEnvelope 执行请求并返回完整响应外壳（含分页元数据）。
func (c *Client) doRequestEnvelope(ctx context.Context, method, path string, body []byte) (*apiEnvelope, error) {
	endpoint := c.baseURL + path
	var req *http.Request
	var err error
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
		return nil, fmt.Errorf("infomaniak api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read infomaniak response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}

	var env apiEnvelope
	if err := json.Unmarshal(respBody, &env); err != nil {
		return nil, fmt.Errorf("failed to decode infomaniak response: %w", err)
	}
	if env.Result != "success" {
		return nil, fmt.Errorf("infomaniak api error: result=%q, body: %s", env.Result, string(respBody))
	}
	return &env, nil
}

// recordSource 计算 Infomaniak 记录的相对 source（apex 为空字符串）。
func recordSource(name, zone string) string {
	name = normalizeFQDN(name)
	zone = normalizeFQDN(zone)
	if name == "" || name == zone {
		return ""
	}
	if host, ok := strings.CutSuffix(name, "."+zone); ok {
		return host
	}
	_, sub := domainutil.SplitDomain(name, zone)
	if sub == "" || sub == "@" {
		return ""
	}
	return sub
}

// recordName 由 source 与 zone 拼出完整记录名。
func recordName(source, zone string) string {
	zone = normalizeFQDN(zone)
	source = normalizeFQDN(source)
	if source == "" || source == zone {
		return zone
	}
	return source + "." + zone
}

// normalizeFQDN 小写并去掉尾点。
func normalizeFQDN(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
}
