// Package cloudns 实现 ClouDNS 的 ddns.DNSProvider。
//
// 认证为 auth-id（或 sub-auth-id）加 auth-password，以 POST 表单提交，避免密码出现在 URL。
// 同时提供二者时优先使用 sub-auth-id。
//
// zone 经 dns/get-zone-info.json 按 ZoneCandidates 从长到短探测。
// TTL 会向上取整到 ClouDNS 允许的档位（如 60、300、900…）。
//
// 构造：NewClient(authID, subAuthID, authPassword, opts…)。
package cloudns

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 ClouDNS API 基址。
const defaultBaseURL = "https://api.cloudns.net"

// allowedTTLs 为 ClouDNS 接受的 TTL 取值（秒），默认 600 不在其中。
var allowedTTLs = []int{60, 300, 900, 1800, 3600, 21600, 43200, 86400, 172800, 259200, 604800, 1209600, 2592000}

// errZoneNotFound 表示探测的候选 zone 在账号下不存在。
var errZoneNotFound = errors.New("cloudns: zone not found")

// Client ClouDNS API 客户端。
type Client struct {
	authID       string
	subAuthID    string
	authPassword string
	baseURL      string
	httpClient   *http.Client
	zoneCache    sync.Map // 查询域名 -> 已探测到的 zone 名称
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 ClouDNS 客户端。
// authID 与 subAuthID 至少提供一个；两者都有时使用 subAuthID。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(authID, subAuthID, authPassword string, opts ...Option) *Client {
	c := &Client{
		authID:       authID,
		subAuthID:    subAuthID,
		authPassword: authPassword,
		baseURL:      defaultBaseURL,
		httpClient:   httputil.NewHTTPClient(15 * time.Second),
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

// apiStatus 为 ClouDNS 写操作与失败响应的通用结构。
type apiStatus struct {
	Status            string `json:"status"`
	StatusDescription string `json:"statusDescription"`
}

// recordItem 为 dns/records.json 返回的单条记录（ttl 可能是字符串或数字）。
type recordItem struct {
	ID     string      `json:"id"`
	Type   string      `json:"type"`
	Host   string      `json:"host"`
	Record string      `json:"record"`
	TTL    json.Number `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, host := domainutil.SplitDomain(record.Name, record.Zone)
	params := url.Values{
		"domain-name": {zone},
		"record-type": {record.Type},
		"host":        {hostParam(host)},
		"record":      {record.Value},
		"ttl":         {fmt.Sprint(normalizeTTL(record.TTL))},
	}
	slog.Debug("adding ClouDNS record", "module", "cloudns", "zone", zone, "host", host, "type", record.Type)
	if err := c.callWrite(ctx, "dns/add-record.json", params); err != nil {
		return err
	}
	slog.Info("ClouDNS record added", "module", "cloudns", "zone", zone, "host", host, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 按记录 ID 修改 DNS 记录（mod-record 需同时提供 host / record / ttl）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, host := domainutil.SplitDomain(record.Name, record.Zone)
	params := url.Values{
		"domain-name": {zone},
		"record-id":   {record.ID},
		"host":        {hostParam(host)},
		"record":      {record.Value},
		"ttl":         {fmt.Sprint(normalizeTTL(record.TTL))},
	}
	slog.Debug("modifying ClouDNS record", "module", "cloudns", "zone", zone, "record_id", record.ID)
	if err := c.callWrite(ctx, "dns/mod-record.json", params); err != nil {
		return err
	}
	slog.Info("ClouDNS record modified", "module", "cloudns", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 按记录 ID 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	params := url.Values{
		"domain-name": {zone},
		"record-id":   {record.ID},
	}
	slog.Debug("deleting ClouDNS record", "module", "cloudns", "zone", zone, "record_id", record.ID)
	if err := c.callWrite(ctx, "dns/delete-record.json", params); err != nil {
		return err
	}
	slog.Info("ClouDNS record deleted", "module", "cloudns", "zone", zone, "record_id", record.ID)
	return nil
}

// GetRecords 查询 fulldomain 所在 zone 下指定类型的记录；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}

	const rowsPerPage = 100
	const maxPages = 1000
	var items []recordItem
	for page := 1; page <= maxPages; page++ {
		params := url.Values{"domain-name": {zone}}
		if recordType != "" {
			params.Set("type", recordType)
		}
		params.Set("page", strconv.Itoa(page))
		params.Set("rows-per-page", strconv.Itoa(rowsPerPage))
		body, err := c.call(ctx, "dns/records.json", params)
		if err != nil {
			return nil, err
		}
		pageItems, err := parseRecords(body)
		if err != nil {
			return nil, err
		}
		items = append(items, pageItems...)
		if len(pageItems) < rowsPerPage {
			break
		}
		if page == maxPages {
			return nil, fmt.Errorf("cloudns: records pagination exceeded maxPages=%d", maxPages)
		}
	}

	result := make([]ddns.RecordInfo, 0, len(items))
	for _, it := range items {
		if recordType != "" && !strings.EqualFold(it.Type, recordType) {
			continue
		}
		name := zone
		if it.Host != "" && it.Host != "@" {
			name = it.Host + "." + zone
		}
		ttl, _ := it.TTL.Int64() // TTL 缺失或非数字时按 0 处理，后续使用默认值
		result = append(result, ddns.RecordInfo{
			ID:    it.ID,
			Name:  name,
			Zone:  zone,
			Type:  it.Type,
			Value: it.Record,
			TTL:   int(ttl),
		})
	}
	slices.SortFunc(result, func(a, b ddns.RecordInfo) int { return cmp.Compare(a.ID, b.ID) })
	return result, nil
}

// parseRecords 解析 dns/records.json：成功时为以记录 ID 为键的对象，
// 无记录时可能为空数组，失败时为 {"status":"Failed",...}。
func parseRecords(body []byte) ([]recordItem, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] == '[' {
		return nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, fmt.Errorf("failed to decode cloudns records: %w", err)
	}
	if _, ok := m["status"]; ok {
		var st apiStatus
		if err := json.Unmarshal(trimmed, &st); err != nil {
			return nil, fmt.Errorf("failed to decode cloudns status: %w", err)
		}
		if st.Status == "Failed" {
			return nil, fmt.Errorf("cloudns api error: %s", st.StatusDescription)
		}
		return nil, nil
	}

	items := make([]recordItem, 0, len(m))
	for key, raw := range m {
		var it recordItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return nil, fmt.Errorf("failed to decode cloudns record %s: %w", key, err)
		}
		if it.ID == "" {
			it.ID = key
		}
		items = append(items, it)
	}
	return items, nil
}

// hostParam 将 apex 标记 "@" 转为 ClouDNS 使用的空 host。
func hostParam(host string) string {
	if host == "@" {
		return ""
	}
	return host
}

// normalizeTTL 将 TTL 向上取整到 ClouDNS 允许的取值；超过最大值时取最大值。
func normalizeTTL(ttl int) int {
	ttl = ddns.RecordTTL(ttl)
	for _, v := range allowedTTLs {
		if ttl <= v {
			return v
		}
	}
	return allowedTTLs[len(allowedTTLs)-1]
}

// findZone 按 ZoneCandidates 从长到短探测 fulldomain 所属 zone，并缓存结果。
func (c *Client) findZone(ctx context.Context, fulldomain string) (string, error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if v, ok := c.zoneCache.Load(fulldomain); ok {
		if zone, ok := v.(string); ok {
			return zone, nil
		}
	}

	var lastErr error
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		err := c.lookupZone(ctx, candidate)
		if err == nil {
			c.zoneCache.Store(fulldomain, candidate)
			return candidate, nil
		}
		if !errors.Is(err, errZoneNotFound) {
			return "", err
		}
		lastErr = err
	}
	return "", fmt.Errorf("cloudns: zone not found for %s: %w", fulldomain, cmp.Or(lastErr, errZoneNotFound))
}

// lookupZone 用 get-zone-info 探测 zone 是否存在。
// 认证失败返回硬错误（不包装 errZoneNotFound），避免 findZone 继续尝试更短后缀；
// 其它 Failed（如域名不存在）映射为 errZoneNotFound。
func (c *Client) lookupZone(ctx context.Context, zone string) error {
	body, err := c.call(ctx, "dns/get-zone-info.json", url.Values{"domain-name": {zone}})
	if err != nil {
		return err
	}
	var st apiStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return fmt.Errorf("failed to decode cloudns zone info: %w", err)
	}
	if st.Status == "Failed" {
		if isAuthFailure(st.StatusDescription) {
			return fmt.Errorf("cloudns api error: %s", st.StatusDescription)
		}
		return fmt.Errorf("%w: %s", errZoneNotFound, st.StatusDescription)
	}
	return nil
}

// isAuthFailure 判断 statusDescription 是否表示认证失败（大小写不敏感）。
func isAuthFailure(desc string) bool {
	lower := strings.ToLower(desc)
	return strings.Contains(lower, "authentication") || strings.Contains(lower, "invalid auth")
}

// callWrite 执行写操作并检查业务状态是否为 Success（失败时 HTTP 仍返回 200）。
func (c *Client) callWrite(ctx context.Context, endpoint string, params url.Values) error {
	body, err := c.call(ctx, endpoint, params)
	if err != nil {
		return err
	}
	var st apiStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return fmt.Errorf("failed to decode cloudns response: %w", err)
	}
	if st.Status != "Success" {
		return fmt.Errorf("cloudns api error: %s: %s", st.Status, st.StatusDescription)
	}
	return nil
}

// call 以表单 POST 调用 endpoint，附带认证参数并返回响应体。
func (c *Client) call(ctx context.Context, endpoint string, params url.Values) ([]byte, error) {
	form := url.Values{}
	if c.subAuthID != "" {
		form.Set("sub-auth-id", c.subAuthID)
	} else {
		form.Set("auth-id", c.authID)
	}
	form.Set("auth-password", c.authPassword)
	maps.Copy(form, params)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloudns api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read cloudns response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cloudns api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}
	return respBody, nil
}
