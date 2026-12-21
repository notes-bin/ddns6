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
	writeMu        sync.Mutex // 串行化 RRset 读改写，与 token 锁分离避免死锁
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
	Value    []dnsZone `json:"value"`
	NextLink string    `json:"nextLink"`
}

// aaaaRecord 表示 AAAA 记录内容。
type aaaaRecord struct {
	IPv6Address string `json:"ipv6Address"`
}

// aRecord 表示 A 记录内容。
type aRecord struct {
	IPv4Address string `json:"ipv4Address"`
}

// recordSetProperties 为 Azure 记录集 properties（列举时按类型读取对应字段）。
type recordSetProperties struct {
	TTL         int          `json:"ttl"`
	AAAARecords []aaaaRecord `json:"aaaaRecords"`
	ARecords    []aRecord    `json:"aRecords"`
	CNAMERecord *struct {
		CNAME string `json:"cname"`
	} `json:"cnameRecord"`
	MXRecords []struct {
		Preference int    `json:"preference"`
		Exchange   string `json:"exchange"`
	} `json:"mxRecords"`
	NSRecords []struct {
		NSDName string `json:"nsdname"`
	} `json:"nsRecords"`
	PTRRecords []struct {
		PTRDName string `json:"ptrdname"`
	} `json:"ptrRecords"`
	SRVRecords []struct {
		Priority int    `json:"priority"`
		Weight   int    `json:"weight"`
		Port     int    `json:"port"`
		Target   string `json:"target"`
	} `json:"srvRecords"`
	TXTRecords []struct {
		Value []string `json:"value"`
	} `json:"txtRecords"`
	CAARecords []struct {
		Flags int    `json:"flags"`
		Tag   string `json:"tag"`
		Value string `json:"value"`
	} `json:"caaRecords"`
	SOARecord *struct {
		Host string `json:"host"`
	} `json:"soaRecord"`
}

// recordSet 表示 Azure DNS 记录集。
type recordSet struct {
	Name       string              `json:"name"`
	ID         string              `json:"id"`
	Type       string              `json:"type"`
	Properties recordSetProperties `json:"properties"`
}

// recordSetList 为记录集列表响应。
type recordSetList struct {
	Value    []recordSet `json:"value"`
	NextLink string      `json:"nextLink"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "add")
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "replace")
}

// DeleteRecord 删除 DNS 记录（只去掉目标值，空集才 DELETE）。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "delete")
}

// GetRecords 查询 DNS 记录。空 recordType 列出 /recordsets 全部类型；否则按类型列出记录集。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	want := strings.ToUpper(recordType)
	zoneID, zoneName, _, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	rg := extractResourceGroup(zoneID)
	var path string
	if want == "" {
		path = fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/recordsets?api-version=%s",
			url.PathEscape(c.subscriptionID), url.PathEscape(rg), url.PathEscape(zoneName), apiVersion)
	} else {
		path = fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/%s?api-version=%s",
			url.PathEscape(c.subscriptionID), url.PathEscape(rg), url.PathEscape(zoneName), url.PathEscape(want), apiVersion)
	}
	sets, err := c.listRecordSets(ctx, path)
	if err != nil {
		return nil, err
	}
	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, rs := range sets {
		typ := azureRecordType(rs, want)
		if want != "" && !strings.EqualFold(typ, want) {
			continue
		}
		name := zoneName
		rr := rs.Name
		if rr != "" && rr != "@" {
			name = rr + "." + zoneName
		}
		recPath := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/dnsZones/%s/%s/%s?api-version=%s",
			url.PathEscape(c.subscriptionID), url.PathEscape(rg), url.PathEscape(zoneName), url.PathEscape(typ), url.PathEscape(cmp.Or(rr, "@")), apiVersion)
		result = appendAzureRecords(result, rs, name, zoneName, recPath, typ)
	}
	return result, nil
}

// azureRecordType 从请求类型或记录集 type 字段得到 DNS 类型。
func azureRecordType(rs recordSet, want string) string {
	if want != "" {
		return want
	}
	if _, after, ok := strings.CutLast(rs.Type, "/"); ok && after != "" {
		return strings.ToUpper(after)
	}
	return strings.ToUpper(rs.Type)
}

// appendAzureRecords 按类型展开记录集中的值。
func appendAzureRecords(dst []ddns.RecordInfo, rs recordSet, name, zone, recPath, typ string) []ddns.RecordInfo {
	add := func(value string) {
		dst = append(dst, ddns.RecordInfo{
			ID:    recPath + "|" + value,
			Name:  name,
			Zone:  zone,
			Type:  typ,
			Value: value,
			TTL:   rs.Properties.TTL,
		})
	}
	switch typ {
	case "AAAA":
		for _, rec := range rs.Properties.AAAARecords {
			add(rec.IPv6Address)
		}
	case "A":
		for _, rec := range rs.Properties.ARecords {
			add(rec.IPv4Address)
		}
	case "CNAME":
		if rs.Properties.CNAMERecord != nil {
			add(rs.Properties.CNAMERecord.CNAME)
		}
	case "MX":
		for _, rec := range rs.Properties.MXRecords {
			add(fmt.Sprintf("%d %s", rec.Preference, rec.Exchange))
		}
	case "NS":
		for _, rec := range rs.Properties.NSRecords {
			add(rec.NSDName)
		}
	case "PTR":
		for _, rec := range rs.Properties.PTRRecords {
			add(rec.PTRDName)
		}
	case "SRV":
		for _, rec := range rs.Properties.SRVRecords {
			add(fmt.Sprintf("%d %d %d %s", rec.Priority, rec.Weight, rec.Port, rec.Target))
		}
	case "TXT":
		for _, rec := range rs.Properties.TXTRecords {
			add(strings.Join(rec.Value, ""))
		}
	case "CAA":
		for _, rec := range rs.Properties.CAARecords {
			add(fmt.Sprintf("%d %s %s", rec.Flags, rec.Tag, rec.Value))
		}
	case "SOA":
		if rs.Properties.SOARecord != nil {
			add(rs.Properties.SOARecord.Host)
		}
	}
	return dst
}

// listRecordSets 跟随 nextLink 拉全记录集。
func (c *Client) listRecordSets(ctx context.Context, path string) ([]recordSet, error) {
	var all []recordSet
	next := path
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		var body []byte
		var err error
		if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
			body, err = c.doJSONURL(ctx, http.MethodGet, next, nil)
		} else {
			body, err = c.doJSON(ctx, http.MethodGet, next, nil)
		}
		if err != nil {
			return nil, err
		}
		var list recordSetList
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("failed to decode azure record sets: %w", err)
		}
		all = append(all, list.Value...)
		if list.NextLink == "" {
			return all, nil
		}
		next = list.NextLink
	}
	return nil, fmt.Errorf("azure: record set pagination exceeded maxPages=%d", maxPages)
}

// mutate 对 Azure record set 做读改写，避免 PUT/DELETE 抹掉兄弟值。
func (c *Client) mutate(ctx context.Context, info ddns.RecordInfo, action string) error {
	path, _, _, err := c.recordPath(ctx, info.Name, info.Zone, info.Type)
	if err != nil {
		return err
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var existing recordSet
	found := false
	body, err := c.doJSON(ctx, http.MethodGet, path, nil)
	if err != nil {
		if !isNotFound(err) {
			return err
		}
	} else if err := json.Unmarshal(body, &existing); err != nil {
		return fmt.Errorf("failed to decode azure record set: %w", err)
	} else {
		found = true
	}

	values := azureValues(existing, info.Type)
	ttl := ddns.RecordTTL(info.TTL)
	oldValue := info.ValueFromID()
	switch action {
	case "add":
		if !containsAzure(values, info.Value) {
			values = append(values, info.Value)
		}
	case "replace":
		if !found {
			return fmt.Errorf("azure record set not found for %s", info.Name)
		}
		values = replaceAzure(values, oldValue, info.Value)
		if existing.Properties.TTL > 0 && info.TTL == 0 {
			ttl = existing.Properties.TTL
		}
	case "delete":
		if !found {
			return nil
		}
		values = removeAzure(values, cmp.Or(oldValue, info.Value))
		if len(values) == 0 {
			_, err = c.doJSON(ctx, http.MethodDelete, path, nil)
			return err
		}
		if existing.Properties.TTL > 0 {
			ttl = existing.Properties.TTL
		}
	default:
		return fmt.Errorf("unknown azure mutate action: %s", action)
	}
	return c.putValues(ctx, path, info.Type, ttl, values)
}

func azureValues(rs recordSet, recordType string) []string {
	switch {
	case strings.EqualFold(recordType, "AAAA"):
		out := make([]string, 0, len(rs.Properties.AAAARecords))
		for _, rec := range rs.Properties.AAAARecords {
			out = append(out, rec.IPv6Address)
		}
		return out
	case strings.EqualFold(recordType, "A"):
		out := make([]string, 0, len(rs.Properties.ARecords))
		for _, rec := range rs.Properties.ARecords {
			out = append(out, rec.IPv4Address)
		}
		return out
	default:
		return nil
	}
}

func containsAzure(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func replaceAzure(values []string, oldValue, newValue string) []string {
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

func removeAzure(values []string, oldValue string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == oldValue {
			continue
		}
		out = append(out, v)
	}
	return out
}

// putValues PUT 完整 record set。
func (c *Client) putValues(ctx context.Context, path, recordType string, ttl int, values []string) error {
	props := map[string]any{"TTL": ttl}
	switch {
	case strings.EqualFold(recordType, "AAAA"):
		recs := make([]map[string]string, 0, len(values))
		for _, v := range values {
			recs = append(recs, map[string]string{"ipv6Address": v})
		}
		props["AAAARecords"] = recs
	case strings.EqualFold(recordType, "A"):
		recs := make([]map[string]string, 0, len(values))
		for _, v := range values {
			recs = append(recs, map[string]string{"ipv4Address": v})
		}
		props["ARecords"] = recs
	default:
		return fmt.Errorf("unsupported azure record type: %s", recordType)
	}
	payload := map[string]any{"properties": props}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}
	slog.Debug("upserting Azure DNS record", "module", "azure", "path", path, "type", recordType)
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
	zones, err := c.listZones(ctx, path)
	if err != nil {
		return "", "", "", err
	}
	byName := make(map[string]dnsZone, len(zones))
	for _, z := range zones {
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

// listZones 跟随 nextLink 拉全订阅内 DNS Zone。
func (c *Client) listZones(ctx context.Context, path string) ([]dnsZone, error) {
	var all []dnsZone
	next := path
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		var body []byte
		var err error
		if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
			body, err = c.doJSONURL(ctx, http.MethodGet, next, nil)
		} else {
			body, err = c.doJSON(ctx, http.MethodGet, next, nil)
		}
		if err != nil {
			return nil, err
		}
		var list zoneList
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("failed to decode azure zones: %w", err)
		}
		all = append(all, list.Value...)
		if list.NextLink == "" {
			return all, nil
		}
		next = list.NextLink
	}
	return nil, fmt.Errorf("azure: zone pagination exceeded maxPages=%d", maxPages)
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
		return "", fmt.Errorf("azure token error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(body)))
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
	return c.doJSONURL(ctx, method, c.managementBase+path, body)
}

// doJSONURL 向完整 URL 发送 JSON 请求（用于 nextLink）。
func (c *Client) doJSONURL(ctx context.Context, method, endpoint string, body []byte) ([]byte, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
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
	return fmt.Sprintf("Azure DNS API error: status %d, body: %s", e.status, httputil.TruncateForLog(e.body))
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}
