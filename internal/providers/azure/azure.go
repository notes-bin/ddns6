// Package azure 实现 Azure DNS 的 ddns.DNSProvider。
//
// 使用 Service Principal（客户端凭据）调用 Azure Resource Manager DNS API。
//
// 构造：NewClient(subscriptionID, tenantID, clientID, clientSecret, opts…)。
//
// Zone 按 ZoneCandidates 探测；记录路径段经 PathEscape。
package azure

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
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	management = "https://management.azure.com"
	apiVersion = "2018-05-01"
	tokenScope = "https://management.azure.com/.default"
)

// Client Azure DNS API 客户端。
type Client struct {
	subscriptionID string
	tenantID       string
	clientID       string
	clientSecret   string
	loginBase      string
	managementBase string
	token          string
	tokenExpiry    time.Time
	mu             sync.Mutex
	httpClient     *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Azure DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(subscriptionID, tenantID, clientID, clientSecret string, options ...Option) *Client {
	c := &Client{
		subscriptionID: subscriptionID,
		tenantID:       tenantID,
		clientID:       clientID,
		clientSecret:   clientSecret,
		loginBase:      "https://login.microsoftonline.com",
		managementBase: management,
		httpClient:     httputil.NewHTTPClient(30 * time.Second),
	}
	for _, opt := range options {
		opt(c)
	}
	return c
}

// WithManagementBase 设置 Management API 基址（测试用）。
func WithManagementBase(base string) Option {
	return func(c *Client) {
		c.managementBase = strings.TrimSuffix(base, "/")
	}
}

// WithLoginBase 设置 OAuth2 登录基址（测试用）。
func WithLoginBase(base string) Option {
	return func(c *Client) {
		c.loginBase = strings.TrimSuffix(base, "/")
	}
}

// WithHTTPClient 设置自定义 HTTP 客户端。
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// dnsZone 表示 Azure DNS Zone。
type dnsZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// zoneList 为 DNS Zone 列表响应。
type zoneList struct {
	Value []dnsZone `json:"value"`
}

// aaaaRecord 表示 AAAA 记录内容。
type aaaaRecord struct {
	IPv6Address string `json:"ipv6Address"`
}

// recordSet 表示 Azure DNS 记录集。
type recordSet struct {
	Name       string `json:"name"`
	ID         string `json:"id"`
	Properties struct {
		TTL         int          `json:"ttl"`
		AAAARecords []aaaaRecord `json:"aaaaRecords"`
		ARecords    []struct {
			IPv4Address string `json:"ipv4Address"`
		} `json:"aRecords"`
	} `json:"properties"`
}

// recordSetList 为记录集列表响应。
type recordSetList struct {
	Value []recordSet `json:"value"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.upsert(ctx, info)
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.upsert(ctx, info)
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	path, _, _, err := c.recordPath(ctx, info.Name, info.Zone, info.Type)
	if err != nil {
		return err
	}
	_, err = c.doJSON(ctx, http.MethodDelete, path, nil)
	return err
}

// GetRecords 查询 DNS 记录（列出 zone 下指定类型的全部记录集）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	recordType = cmp.Or(recordType, "AAAA")
	zoneID, zoneName, _, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/%s?api-version=%s",
		url.PathEscape(c.subscriptionID), url.PathEscape(extractResourceGroup(zoneID)), url.PathEscape(zoneName), url.PathEscape(recordType), apiVersion)
	body, err := c.doJSON(ctx, http.MethodGet, path, nil)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var list recordSetList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("failed to decode azure record sets: %w", err)
	}
	result := make([]ddns.RecordInfo, 0, len(list.Value))
	for _, rs := range list.Value {
		name := zoneName
		rr := rs.Name
		if rr != "" && rr != "@" {
			name = rr + "." + zoneName
		}
		recPath := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/%s/%s?api-version=%s",
			url.PathEscape(c.subscriptionID), url.PathEscape(extractResourceGroup(zoneID)), url.PathEscape(zoneName), url.PathEscape(recordType), url.PathEscape(cmp.Or(rr, "@")), apiVersion)
		switch recordType {
		case "AAAA":
			for _, rec := range rs.Properties.AAAARecords {
				result = append(result, ddns.RecordInfo{
					ID:    recPath,
					Name:  name,
					Zone:  zoneName,
					Type:  recordType,
					Value: rec.IPv6Address,
					TTL:   rs.Properties.TTL,
				})
			}
		case "A":
			for _, rec := range rs.Properties.ARecords {
				result = append(result, ddns.RecordInfo{
					ID:    recPath,
					Name:  name,
					Zone:  zoneName,
					Type:  recordType,
					Value: rec.IPv4Address,
					TTL:   rs.Properties.TTL,
				})
			}
		}
	}
	return result, nil
}

// upsert 创建或更新 DNS 记录。
func (c *Client) upsert(ctx context.Context, info ddns.RecordInfo) error {
	path, _, _, err := c.recordPath(ctx, info.Name, info.Zone, info.Type)
	if err != nil {
		return err
	}
	props := map[string]any{
		"TTL": ddns.RecordTTL(info.TTL),
	}
	switch info.Type {
	case "AAAA":
		props["AAAARecords"] = []map[string]string{{"ipv6Address": info.Value}}
	case "A":
		props["ARecords"] = []map[string]string{{"ipv4Address": info.Value}}
	default:
		return fmt.Errorf("unsupported azure record type: %s", info.Type)
	}
	payload := map[string]any{"properties": props}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}
	slog.Debug("upserting Azure DNS record", "module", "azure", "path", path, "type", info.Type)
	_, err = c.doJSON(ctx, http.MethodPut, path, body)
	return err
}

// recordPath 构建记录 API 路径并返回 zone 与显示名。
func (c *Client) recordPath(ctx context.Context, name, zoneHint, recordType string) (path, zone, displayName string, err error) {
	zoneID, zoneName, sub, err := c.findZone(ctx, name, zoneHint)
	if err != nil {
		return "", "", "", err
	}
	rr := "@"
	if sub != "" && sub != "@" {
		rr = sub
	}
	displayName = zoneName
	if rr != "@" {
		displayName = rr + "." + zoneName
	}
	path = fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/%s/%s?api-version=%s",
		url.PathEscape(c.subscriptionID), url.PathEscape(extractResourceGroup(zoneID)), url.PathEscape(zoneName), url.PathEscape(recordType), url.PathEscape(rr), apiVersion)
	return path, zoneName, displayName, nil
}

// extractResourceGroup 从 Zone ARM ID 提取资源组名。
func extractResourceGroup(zoneID string) string {
	const marker = "/resourcegroups/"
	lower := strings.ToLower(zoneID)
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return "dns"
	}
	rg, _, _ := strings.Cut(zoneID[idx+len(marker):], "/")
	return rg
}

// findZone 查找 fulldomain 对应的 DNS Zone。
// 无 zoneHint 时按 domainutil.ZoneCandidates 从长到短匹配订阅内 zone。
func (c *Client) findZone(ctx context.Context, fulldomain, zoneHint string) (zoneID, zoneName, sub string, err error) {
	path := fmt.Sprintf("/subscriptions/%s/providers/Microsoft.Network/dnsZones?api-version=%s", url.PathEscape(c.subscriptionID), apiVersion)
	body, err := c.doJSON(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", "", "", err
	}
	var list zoneList
	if err := json.Unmarshal(body, &list); err != nil {
		return "", "", "", fmt.Errorf("failed to decode azure zones: %w", err)
	}
	byName := make(map[string]dnsZone, len(list.Value))
	for _, z := range list.Value {
		byName[strings.ToLower(strings.TrimSuffix(z.Name, "."))] = z
	}

	candidates := domainutil.ZoneCandidates(fulldomain)
	if zoneHint != "" {
		candidates = []string{strings.ToLower(strings.TrimSuffix(zoneHint, "."))}
	}
	for _, candidate := range candidates {
		z, ok := byName[candidate]
		if !ok {
			continue
		}
		_, sub = domainutil.SplitDomain(fulldomain, candidate)
		return z.ID, z.Name, sub, nil
	}
	return "", "", "", fmt.Errorf("azure dns zone not found for %s", fulldomain)
}

// accessToken 获取或刷新 OAuth2 访问令牌。
// HTTP 刷新在锁外执行，写入前再次检查，避免并发调用整段串行阻塞。
func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && time.Now().Before(c.tokenExpiry) {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"scope":         {tokenScope},
	}
	endpoint := fmt.Sprintf("%s/%s/oauth2/v2.0/token", c.loginBase, url.PathEscape(c.tenantID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("azure token request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("azure token error: status %d, body: %s", resp.StatusCode, string(body))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return "", err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	// 双检：刷新期间其他 goroutine 可能已写入更新令牌
	if c.token != "" && time.Now().Before(c.tokenExpiry) {
		return c.token, nil
	}
	c.token = tok.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(tok.ExpiresIn-60) * time.Second)
	return c.token, nil
}

// doJSON 向 Azure Management API 发送 JSON 请求。
func (c *Client) doJSON(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := c.managementBase + path
	var req *http.Request
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, nil)
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("azure dns request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}

// httpStatusError 表示 Azure DNS API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Azure DNS API error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}
