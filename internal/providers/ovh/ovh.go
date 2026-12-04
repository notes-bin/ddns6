// Package ovh 实现 OVH（含 Kimsufi / SoYouStart）DNS 的 ddns.DNSProvider。
//
// 认证：Application Key / Application Secret / Consumer Key，
// 每次请求携带 X-Ovh-Application、X-Ovh-Consumer、X-Ovh-Timestamp、X-Ovh-Signature，
// 签名为 "$1$" + SHA1_hex(AS+"+"+CK+"+"+method+"+"+fullURL+"+"+body+"+"+timestamp)。
// 时间戳以 GET /auth/time 的服务器时间为准（首次请求时校准一次偏移量）。
//
// DNS：/domain/zone/{zone}/record 的 GET / POST / PUT / DELETE；
// 每次写操作成功后调用 POST /domain/zone/{zone}/refresh 使变更生效。
//
// 端点：默认 ovh-eu（https://eu.api.ovh.com/1.0），可用 ResolveEndpoint 解析端点名或原始 https URL。
//
// 构造：NewClient(applicationKey, applicationSecret, consumerKey, opts…)。
package ovh

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- OVH 签名协议固定要求 SHA1
	"encoding/hex"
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

// defaultEndpoint 为默认端点名（ovh-eu）。
const defaultEndpoint = "ovh-eu"

// endpoints 为端点名到 API 基址的映射（与 acme.sh dns_ovh.sh 保持一致）。
var endpoints = map[string]string{
	"ovh-eu":        "https://eu.api.ovh.com/1.0",
	"ovh-us":        "https://api.us.ovhcloud.com/1.0",
	"ovh-ca":        "https://ca.api.ovh.com/1.0",
	"kimsufi-eu":    "https://eu.api.kimsufi.com/1.0",
	"kimsufi-ca":    "https://ca.api.kimsufi.com/1.0",
	"soyoustart-eu": "https://eu.api.soyoustart.com/1.0",
	"soyoustart-ca": "https://ca.api.soyoustart.com/1.0",
}

// ResolveEndpoint 将端点名（如 ovh-eu）或原始 https URL 解析为 API 基址；空串取默认 ovh-eu。
//
// 兼容 acme.sh 的无连字符别名（如 ovheu）。仅允许 https，避免密钥签名头明文传输。
func ResolveEndpoint(endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	if strings.HasPrefix(strings.ToLower(endpoint), "https://") {
		return strings.TrimSuffix(endpoint, "/"), nil
	}
	name := strings.ToLower(endpoint)
	if base, ok := endpoints[name]; ok {
		return base, nil
	}
	// 兼容无连字符别名：ovheu / ovhus / kimsufieu ...
	for key, base := range endpoints {
		if strings.ReplaceAll(key, "-", "") == name {
			return base, nil
		}
	}
	return "", fmt.Errorf("unknown ovh endpoint %q", endpoint)
}

// Client OVH DNS API 客户端。
type Client struct {
	applicationKey    string
	applicationSecret string
	consumerKey       string
	baseURL           string
	httpClient        *http.Client
	zoneCache         sync.Map // 查询域名 -> 已探测到的 zone 名称

	timeMu     sync.Mutex // 保护时间偏移量的校准
	timeSynced bool       // 是否已与服务器校准
	timeOffset int64      // 服务器时间 - 本地时间（秒）
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 OVH DNS 客户端，默认端点为 ovh-eu。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(applicationKey, applicationSecret, consumerKey string, opts ...Option) *Client {
	c := &Client{
		applicationKey:    applicationKey,
		applicationSecret: applicationSecret,
		consumerKey:       consumerKey,
		baseURL:           endpoints[defaultEndpoint],
		httpClient:        httputil.NewHTTPClient(15 * time.Second),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// WithBaseURL 设置自定义 API 地址（切换端点或测试用）。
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

// apiError 表示 OVH 返回的非 2xx 响应。
type apiError struct {
	Status int
	Body   string
}

// Error 实现 error 接口。
func (e *apiError) Error() string {
	return fmt.Sprintf("ovh api error: status %d, body: %s", e.Status, e.Body)
}

// recordItem 为 /domain/zone/{zone}/record/{id} 返回的记录。
type recordItem struct {
	ID        int64  `json:"id"`
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
}

// createRecordBody 为创建记录的请求体。
type createRecordBody struct {
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
}

// modifyRecordBody 为修改记录的请求体（子域名与类型不变，仅更新目标与 TTL）。
type modifyRecordBody struct {
	Target string `json:"target"`
	TTL    int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录，成功后刷新 zone。apex 的 subDomain 为空字符串。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, sub := domainutil.SplitDomain(record.Name, record.Zone)
	body, err := json.Marshal(createRecordBody{
		FieldType: record.Type,
		SubDomain: subParam(sub),
		Target:    record.Value,
		TTL:       ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	slog.Debug("adding OVH DNS record", "module", "ovh", "zone", zone, "subdomain", sub, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, zonePath(zone)+"/record", nil, body); err != nil {
		return err
	}
	if err := c.refresh(ctx, zone); err != nil {
		return err
	}
	slog.Info("OVH DNS record added successfully", "module", "ovh", "zone", zone, "subdomain", sub, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT target/ttl），成功后刷新 zone。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	body, err := json.Marshal(modifyRecordBody{
		Target: record.Value,
		TTL:    ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	slog.Debug("modifying OVH DNS record", "module", "ovh", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPut, recordPath(zone, record.ID), nil, body); err != nil {
		return err
	}
	if err := c.refresh(ctx, zone); err != nil {
		return err
	}
	slog.Info("OVH DNS record modified successfully", "module", "ovh", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录，成功后刷新 zone。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)

	slog.Debug("deleting OVH DNS record", "module", "ovh", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(zone, record.ID), nil, nil); err != nil {
		return err
	}
	if err := c.refresh(ctx, zone); err != nil {
		return err
	}
	slog.Info("OVH DNS record deleted successfully", "module", "ovh", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 fulldomain 所在 zone 下指定类型的记录；空 recordType 返回全部类型。
// OVH 先返回记录 ID 列表，再逐条查询详情。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := providerkit.ResolveZone(ctx, &c.zoneCache, fulldomain, c.lookupZone)
	if err != nil {
		return nil, err
	}

	var query url.Values
	if recordType != "" {
		query = url.Values{"fieldType": {recordType}}
	}
	slog.Debug("querying OVH DNS records", "module", "ovh", "zone", zone, "type", recordType)

	respBody, err := c.doRequest(ctx, http.MethodGet, zonePath(zone)+"/record", query, nil)
	if err != nil {
		return nil, err
	}
	var ids []json.Number
	if err := json.Unmarshal(respBody, &ids); err != nil {
		return nil, fmt.Errorf("failed to decode record ids: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(ids))
	for _, id := range ids {
		detail, err := c.doRequest(ctx, http.MethodGet, recordPath(zone, id.String()), nil, nil)
		if err != nil {
			return nil, err
		}
		var item recordItem
		if err := json.Unmarshal(detail, &item); err != nil {
			return nil, fmt.Errorf("failed to decode record %s: %w", id, err)
		}
		if recordType != "" && item.FieldType != recordType {
			continue
		}
		name := zone
		if item.SubDomain != "" {
			name = item.SubDomain + "." + zone
		}
		result = append(result, ddns.RecordInfo{
			ID:    strconv.FormatInt(item.ID, 10),
			Name:  name,
			Zone:  zone,
			Type:  item.FieldType,
			Value: item.Target,
			TTL:   item.TTL,
		})
	}
	return result, nil
}

// lookupZone 用 GET /domain/zone/{zone} 探测候选 zone 是否属于当前账号。
//
// 404 表示不存在；403 且为 NOT_GRANTED_CALL 表示该 Consumer Key 未授权此 zone，
// 与 acme.sh 一致地继续尝试更短后缀。其余错误（凭证无效、5xx）直接中止。
func (c *Client) lookupZone(ctx context.Context, candidate string) (bool, error) {
	_, err := c.doRequest(ctx, http.MethodGet, zonePath(candidate), nil, nil)
	if err == nil {
		return true, nil
	}
	if apiErr, ok := errors.AsType[*apiError](err); ok {
		if apiErr.Status == http.StatusNotFound {
			return false, nil
		}
		if apiErr.Status == http.StatusForbidden &&
			(strings.Contains(apiErr.Body, "NOT_GRANTED_CALL") || strings.Contains(apiErr.Body, "This call has not been granted")) {
			return false, nil
		}
	}
	return false, err
}

// refresh 调用 POST /domain/zone/{zone}/refresh 使变更生效。
func (c *Client) refresh(ctx context.Context, zone string) error {
	if _, err := c.doRequest(ctx, http.MethodPost, zonePath(zone)+"/refresh", nil, nil); err != nil {
		return fmt.Errorf("failed to refresh zone %s: %w", zone, err)
	}
	return nil
}

// subParam 将 apex 标记 "@" 转为 OVH 使用的空 subDomain。
func subParam(sub string) string {
	if sub == "@" {
		return ""
	}
	return sub
}

// zonePath 返回 zone 的 API 路径。
func zonePath(zone string) string {
	return "/domain/zone/" + url.PathEscape(zone)
}

// recordPath 返回记录的 API 路径。
func recordPath(zone, id string) string {
	return zonePath(zone) + "/record/" + url.PathEscape(id)
}

// serverTime 返回校准后的 OVH 服务器时间戳（秒）；首次调用时请求 /auth/time 计算偏移。
func (c *Client) serverTime(ctx context.Context) (int64, error) {
	c.timeMu.Lock()
	defer c.timeMu.Unlock()
	if !c.timeSynced {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/auth/time", nil)
		if err != nil {
			return 0, fmt.Errorf("failed to create request: %w", err)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return 0, fmt.Errorf("ovh time request failed: %w", err)
		}
		defer resp.Body.Close()
		body, err := httputil.ReadBody(resp.Body)
		if err != nil {
			return 0, fmt.Errorf("failed to read ovh time: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return 0, &apiError{Status: resp.StatusCode, Body: string(body)}
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid ovh time %q: %w", string(body), err)
		}
		c.timeOffset = ts - time.Now().Unix()
		c.timeSynced = true
	}
	return time.Now().Unix() + c.timeOffset, nil
}

// sign 按 OVH 规则计算 X-Ovh-Signature 头的值。
func (c *Client) sign(method, fullURL, body string, timestamp int64) string {
	raw := strings.Join([]string{
		c.applicationSecret, c.consumerKey, method, fullURL, body, strconv.FormatInt(timestamp, 10),
	}, "+")
	sum := sha1.Sum([]byte(raw)) // #nosec G401 -- OVH 签名协议固定要求 SHA1
	return "$1$" + hex.EncodeToString(sum[:])
}

// doRequest 执行带签名的请求，检查 2xx 并返回响应体；非 2xx 返回 *apiError。
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	fullURL := c.baseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	ts, err := c.serverTime(ctx)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("X-Ovh-Application", c.applicationKey)
	req.Header.Set("X-Ovh-Consumer", c.consumerKey)
	req.Header.Set("X-Ovh-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Ovh-Signature", c.sign(method, fullURL, string(body), ts))
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost || method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json;charset=utf-8")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ovh api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &apiError{Status: resp.StatusCode, Body: string(respBody)}
	}
	return respBody, nil
}
