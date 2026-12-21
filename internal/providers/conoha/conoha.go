// Package conoha 实现 ConoHa DNS 的 ddns.DNSProvider。
//
// 先向 Identity API v2.0 POST {identityAPI}/tokens，
// 以用户名 / 密码 / 租户 ID 换取 X-Auth-Token，并从 serviceCatalog 解析 DNS 端点。
// 令牌按到期缓存；DNS 返回 401 时作废并重试一次。
//
// DNS 为 Designate 风格 v1（domains / records）；
// 域名与记录名带尾点，本包对外统一去掉尾点。
//
// 构造：NewClient(username, password, tenantID, identityAPI, opts…)。
package conoha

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

const (
	// dnsEndpointPrefix 为 serviceCatalog 中 DNS 服务 publicURL 的特征前缀（与 acme.sh 一致）。
	dnsEndpointPrefix = "https://dns-service."
	// tokenExpirySkew 为令牌到期前提前刷新的时间窗口。
	tokenExpirySkew = time.Minute
)

// Client ConoHa DNS API 客户端。
type Client struct {
	username    string
	password    string
	tenantID    string
	identityAPI string // Identity API 基址，如 https://identity.tyo1.conoha.io/v2.0
	httpClient  *http.Client

	mu          sync.Mutex // 保护下列令牌相关字段
	dnsOverride string     // WithBaseURL 指定的 DNS 服务地址（非空时忽略 serviceCatalog）
	token       string
	tokenExpiry time.Time
	dnsEndpoint string // 当前令牌对应的 DNS 服务地址

	zoneCache sync.Map // 查询域名 -> 已探测到的 zone 名称
	zoneIDs   sync.Map // zone 名称 -> 域名 ID
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 ConoHa DNS 客户端。
// identityAPI 为 Identity API v2.0 基址（不含 /tokens）。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(username, password, tenantID, identityAPI string, opts ...Option) *Client {
	c := &Client{
		username:    username,
		password:    password,
		tenantID:    tenantID,
		identityAPI: strings.TrimSuffix(identityAPI, "/"),
		httpClient:  httputil.NewHTTPClient(15 * time.Second),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// WithBaseURL 直接指定 DNS 服务地址，跳过 serviceCatalog 端点发现（测试或私有部署用）。
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		c.dnsOverride = strings.TrimSuffix(baseURL, "/")
	}
}

// WithHTTPClient 设置自定义 HTTP 客户端。
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// apiError 表示 ConoHa 返回的非 2xx 响应。
type apiError struct {
	Status int
	Body   string
}

// Error 实现 error 接口。
func (e *apiError) Error() string {
	return fmt.Sprintf("conoha api error: status %d, body: %s", e.Status, httputil.TruncateForLog(e.Body))
}

// tokenResponse 为 Identity v2.0 令牌响应中本包关心的部分。
type tokenResponse struct {
	Access struct {
		Token struct {
			ID      string `json:"id"`
			Expires string `json:"expires"`
		} `json:"token"`
		ServiceCatalog []struct {
			Type      string `json:"type"`
			Endpoints []struct {
				PublicURL string `json:"publicURL"`
			} `json:"endpoints"`
		} `json:"serviceCatalog"`
	} `json:"access"`
}

// domainItem 为域名列表项。
type domainItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// recordItem 为 DNS 记录。VPS2 使用 id，VPS3 使用 uuid。
type recordItem struct {
	ID   string `json:"id"`
	UUID string `json:"uuid"`
	Name string `json:"name"`
	Type string `json:"type"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

// recordID 返回记录标识，兼容 VPS2 id 与 VPS3 uuid。
func (r recordItem) recordID() string {
	return cmp.Or(r.ID, r.UUID)
}

// recordBody 为创建/修改记录的请求体。
type recordBody struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, body, err := c.writeTarget(record)
	if err != nil {
		return err
	}
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("adding ConoHa DNS record", "module", "conoha", "zone", zone, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, recordsPath(id), body); err != nil {
		return err
	}
	slog.Info("ConoHa DNS record added successfully", "module", "conoha", "zone", zone, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PUT 完整记录体）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("conoha: record id is required to modify a record")
	}
	zone, body, err := c.writeTarget(record)
	if err != nil {
		return err
	}
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("modifying ConoHa DNS record", "module", "conoha", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPut, recordPath(id, record.ID), body); err != nil {
		return err
	}
	slog.Info("ConoHa DNS record modified successfully", "module", "conoha", "zone", zone, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("conoha: record id is required to delete a record")
	}
	zone, _ := domainutil.SplitDomain(record.Name, record.Zone)
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}

	slog.Debug("deleting ConoHa DNS record", "module", "conoha", "zone", zone, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(id, record.ID), nil); err != nil {
		return err
	}
	slog.Info("ConoHa DNS record deleted successfully", "module", "conoha", "zone", zone, "record_id", record.ID)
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

	slog.Debug("querying ConoHa DNS records", "module", "conoha", "zone", zone, "type", recordType)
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
			ID:    r.recordID(),
			Name:  trimDot(r.Name),
			Zone:  zone,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// listRecords 拉取 zone 记录。
// VPS2 一次返回全量且忽略 limit/offset；VPS3 在 total_count 大于本页条数时再按 limit/offset 翻页。
func (c *Client) listRecords(ctx context.Context, zoneID string) ([]recordItem, error) {
	items, total, err := c.fetchRecords(ctx, zoneID, "")
	if err != nil {
		return nil, err
	}
	if total <= 0 || total <= len(items) {
		return items, nil
	}
	const limit = 100
	all := items
	const maxPages = 1000
	for page := 1; page < maxPages && len(all) < total; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(limit))
		q.Set("offset", strconv.Itoa(len(all)))
		more, _, err := c.fetchRecords(ctx, zoneID, "?"+q.Encode())
		if err != nil {
			return nil, err
		}
		if len(more) == 0 {
			break
		}
		all = append(all, more...)
	}
	if len(all) < total {
		return nil, fmt.Errorf("conoha: records pagination exceeded maxPages=%d", maxPages)
	}
	return all, nil
}

// fetchRecords 请求记录列表；query 为空时不附加分页参数。
func (c *Client) fetchRecords(ctx context.Context, zoneID, query string) ([]recordItem, int, error) {
	respBody, err := c.doRequest(ctx, http.MethodGet, recordsPath(zoneID)+query, nil)
	if err != nil {
		return nil, 0, err
	}
	var apiResult struct {
		Records    []recordItem `json:"records"`
		TotalCount int          `json:"total_count"`
	}
	if err := json.Unmarshal(respBody, &apiResult); err != nil {
		return nil, 0, fmt.Errorf("failed to decode response: %w", err)
	}
	return apiResult.Records, apiResult.TotalCount, nil
}

// writeTarget 解析写操作所需的 zone，并构造带尾点完整记录名的请求体。
func (c *Client) writeTarget(record ddns.RecordInfo) (zone string, body []byte, err error) {
	zone, sub := domainutil.SplitDomain(record.Name, record.Zone)
	fqdn := zone
	if sub != "@" {
		fqdn = sub + "." + zone
	}
	body, err = json.Marshal(recordBody{
		Name: fqdn + ".",
		Type: record.Type,
		Data: record.Value,
		TTL:  ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to marshal record: %w", err)
	}
	return zone, body, nil
}

// lookupZone 按名称查询域名；存在时记录其 ID。
func (c *Client) lookupZone(ctx context.Context, candidate string) (bool, error) {
	respBody, err := c.doRequest(ctx, http.MethodGet, "/v1/domains?name="+url.QueryEscape(candidate+"."), nil)
	if err != nil {
		return false, err
	}
	var apiResult struct {
		Domains []domainItem `json:"domains"`
	}
	if err := json.Unmarshal(respBody, &apiResult); err != nil {
		return false, fmt.Errorf("failed to decode domains: %w", err)
	}
	for _, d := range apiResult.Domains {
		if strings.EqualFold(trimDot(d.Name), candidate) && d.ID != "" {
			c.zoneIDs.Store(candidate, d.ID)
			return true, nil
		}
	}
	return false, nil
}

// zoneID 返回 zone 对应的域名 ID（带缓存）。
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
		return "", fmt.Errorf("conoha zone not found for %s", zone)
	}
	v, _ := c.zoneIDs.Load(zone)
	id, _ := v.(string)
	return id, nil
}

// trimDot 去掉尾点并转小写。
func trimDot(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

// recordsPath 返回域名 records 集合路径。
func recordsPath(zoneID string) string {
	return "/v1/domains/" + url.PathEscape(zoneID) + "/records"
}

// recordPath 返回单条记录路径。
func recordPath(zoneID, recordID string) string {
	return recordsPath(zoneID) + "/" + url.PathEscape(recordID)
}

// authenticate 返回可用的令牌与 DNS 服务地址；令牌缺失或临近到期时重新获取。
func (c *Client) authenticate(ctx context.Context) (token, dnsURL string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Add(tokenExpirySkew).Before(c.tokenExpiry) {
		return c.token, c.dnsEndpoint, nil
	}

	payload, err := json.Marshal(map[string]any{
		"auth": map[string]any{
			"passwordCredentials": map[string]string{"username": c.username, "password": c.password},
			"tenantId":            c.tenantID,
		},
	})
	if err != nil {
		return "", "", fmt.Errorf("failed to marshal auth request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.identityAPI+"/tokens", bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("conoha identity request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return "", "", fmt.Errorf("failed to read identity response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("conoha identity error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(respBody)))
	}

	var tr tokenResponse
	if err := json.Unmarshal(respBody, &tr); err != nil {
		return "", "", fmt.Errorf("failed to decode identity response: %w", err)
	}
	if tr.Access.Token.ID == "" {
		return "", "", errors.New("conoha identity response has no access token")
	}

	dnsURL = c.dnsOverride
	if dnsURL == "" {
		dnsURL = findDNSEndpoint(tr)
	}
	if dnsURL == "" {
		return "", "", errors.New("conoha identity response has no dns service endpoint")
	}

	c.token = tr.Access.Token.ID
	c.dnsEndpoint = dnsURL
	// 到期时间无法解析时置零，使下次请求重新获取令牌（保守处理）
	c.tokenExpiry = time.Time{}
	if exp, perr := time.Parse(time.RFC3339, tr.Access.Token.Expires); perr == nil {
		c.tokenExpiry = exp
	}
	return c.token, c.dnsEndpoint, nil
}

// invalidateToken 在令牌与 stale 一致时将其作废（避免覆盖其它协程刚刷新的新令牌）。
func (c *Client) invalidateToken(stale string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == stale {
		c.token = ""
	}
}

// findDNSEndpoint 从 serviceCatalog 选取 DNS 服务地址：优先 type=dns，其次 publicURL 前缀匹配。
func findDNSEndpoint(tr tokenResponse) string {
	var byPrefix string
	for _, svc := range tr.Access.ServiceCatalog {
		for _, ep := range svc.Endpoints {
			if ep.PublicURL == "" {
				continue
			}
			if svc.Type == "dns" {
				return strings.TrimSuffix(ep.PublicURL, "/")
			}
			if byPrefix == "" && strings.HasPrefix(ep.PublicURL, dnsEndpointPrefix) {
				byPrefix = strings.TrimSuffix(ep.PublicURL, "/")
			}
		}
	}
	return byPrefix
}

// doRequest 执行带 X-Auth-Token 的 DNS 请求；返回 401 时作废令牌并重试一次。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	for attempt := range 2 {
		token, dnsURL, err := c.authenticate(ctx)
		if err != nil {
			return nil, err
		}
		respBody, err := c.send(ctx, method, dnsURL+path, token, body)
		if attempt == 0 {
			if apiErr, ok := errors.AsType[*apiError](err); ok && apiErr.Status == http.StatusUnauthorized {
				c.invalidateToken(token)
				continue
			}
		}
		return respBody, err
	}
	panic("conoha: doRequest retry loop exited")
}

// send 发送一次 DNS 请求，检查 2xx 并返回响应体；非 2xx 返回 *apiError。
func (c *Client) send(ctx context.Context, method, reqURL, token string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("X-Auth-Token", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("conoha api request failed: %w", err)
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
