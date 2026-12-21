// Package scaleway 实现 Scaleway Domain DNS 的 ddns.DNSProvider。
//
// 认证使用 HTTP 头 X-Auth-Token；API 为 Domain DNS v2beta1。
//
// 账户 dns-zones 与 zone 内 records 均分页拉取（page_size=100），再按 ZoneCandidates 匹配。
//
// 写操作走 PATCH /dns-zones/{zone}/records 的 changes：add / set / delete。
//
// set 与 delete 的 id_fields 仅序列化非空字段；有 record.ID 时优先按 id 定位。
//
// 相对主机名 apex 为空字符串。
//
// 构造：NewClient(token, opts…)。
package scaleway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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

// defaultBaseURL 为 Scaleway Domain DNS API v2beta1 基址。
const defaultBaseURL = "https://api.scaleway.com/domain/v2beta1"

// 分页常量：pageSize 与 API 请求一致；maxPages 防止异常响应导致无限循环。
const (
	pageSize = 100
	maxPages = 1000
)

// Client Scaleway Domain DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // fulldomain/hint -> zone FQDN
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Scaleway DNS 客户端。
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

// dnsZone 表示 Scaleway DNS Zone（列表项）。
type dnsZone struct {
	Domain    string `json:"domain"`
	Subdomain string `json:"subdomain"`
}

// zoneName 返回 API 路径使用的 zone FQDN（subdomain.domain 或 domain）。
func (z dnsZone) zoneName() string {
	domain := strings.ToLower(strings.TrimSuffix(z.Domain, "."))
	sub := strings.TrimSuffix(strings.ToLower(z.Subdomain), ".")
	if sub == "" {
		return domain
	}
	return sub + "." + domain
}

// dnsRecord 表示 Scaleway DNS 记录。
type dnsRecord struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Type string `json:"type,omitempty"`
	TTL  int    `json:"ttl,omitempty"`
	Data string `json:"data,omitempty"`
}

// recordIDFields 用于 set/delete 的匹配字段（仅序列化非空项）。
type recordIDFields struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Type string `json:"type,omitempty"`
	Data string `json:"data,omitempty"`
}

// recordChangeBody 为 PATCH /dns-zones/{zone}/records 请求体。
type recordChangeBody struct {
	ReturnAllRecords bool           `json:"return_all_records"`
	Changes          []recordChange `json:"changes"`
}

// recordChange 为单次变更（add / set / delete 三选一）。
type recordChange struct {
	Add    *recordChangeAdd    `json:"add,omitempty"`
	Set    *recordChangeSet    `json:"set,omitempty"`
	Delete *recordChangeDelete `json:"delete,omitempty"`
}

// recordChangeAdd 添加记录。
type recordChangeAdd struct {
	Records []dnsRecord `json:"records"`
}

// recordChangeSet 按 id 或 id_fields 覆盖记录。
type recordChangeSet struct {
	ID       string          `json:"id,omitempty"`
	IDFields *recordIDFields `json:"id_fields,omitempty"`
	Records  []dnsRecord     `json:"records"`
}

// recordChangeDelete 按 id 或 id_fields 删除。
type recordChangeDelete struct {
	ID       string          `json:"id,omitempty"`
	IDFields *recordIDFields `json:"id_fields,omitempty"`
}

// AddRecord 添加 DNS 记录（PATCH add）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolveZoneName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(recordChangeBody{
		ReturnAllRecords: false,
		Changes: []recordChange{{
			Add: &recordChangeAdd{Records: []dnsRecord{{
				Name: name,
				Data: record.Value,
				Type: record.Type,
				TTL:  ddns.RecordTTL(record.TTL),
			}}},
		}},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dns-zones/%s/records", url.PathEscape(zone))
	slog.Debug("adding Scaleway DNS record", "module", "scaleway", "zone", zone, "name", name, "type", record.Type)
	_, err = c.doRequest(ctx, http.MethodPatch, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Scaleway DNS record added", "module", "scaleway", "zone", zone, "name", name, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（PATCH set；有 ID 时按 id，否则按 name+type）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolveZoneName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	recType := cmp.Or(record.Type, "AAAA")
	ttl := ddns.RecordTTL(record.TTL)
	set := &recordChangeSet{
		Records: []dnsRecord{{
			Name: name,
			Data: record.Value,
			Type: recType,
			TTL:  ttl,
		}},
	}
	if record.ID != "" {
		set.ID = record.ID
	} else {
		set.IDFields = &recordIDFields{Name: name, Type: recType}
	}
	payload, err := json.Marshal(recordChangeBody{
		ReturnAllRecords: false,
		Changes:          []recordChange{{Set: set}},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dns-zones/%s/records", url.PathEscape(zone))
	slog.Debug("modifying Scaleway DNS record", "module", "scaleway", "zone", zone, "name", name, "type", recType)
	_, err = c.doRequest(ctx, http.MethodPatch, path, payload)
	if err != nil {
		return err
	}
	slog.Info("Scaleway DNS record modified", "module", "scaleway", "zone", zone, "name", name, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（优先按 id；否则按 name+data+type）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zone, name, err := c.resolveZoneName(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	del := &recordChangeDelete{}
	if record.ID != "" {
		del.ID = record.ID
	} else {
		del.IDFields = &recordIDFields{
			Name: name,
			Data: record.Value,
			Type: cmp.Or(record.Type, "AAAA"),
		}
	}

	payload, err := json.Marshal(recordChangeBody{
		ReturnAllRecords: false,
		Changes:          []recordChange{{Delete: del}},
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dns-zones/%s/records", url.PathEscape(zone))
	slog.Debug("deleting Scaleway DNS record", "module", "scaleway", "zone", zone, "record_id", record.ID, "name", name)
	_, err = c.doRequest(ctx, http.MethodPatch, path, payload)
	return err
}

// GetRecords 查询 DNS 记录（分页列出 zone 下指定类型的全部记录；回填 Zone）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, _, err := c.resolveZoneName(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Scaleway DNS records", "module", "scaleway", "zone", zone, "type", recordType)
	records, err := c.listRecords(ctx, zone, recordType)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		recordName := zone
		if r.Name != "" && r.Name != "@" {
			recordName = r.Name + "." + zone
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  recordName,
			Zone:  zone,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// listRecords 分页拉取 zone 下指定类型的全部记录。
// TotalCount 仅在 >0 时用于判断是否收齐；为 0 时改以空页或不满页结束。
func (c *Client) listRecords(ctx context.Context, zone, recordType string) ([]dnsRecord, error) {
	var all []dnsRecord
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("scaleway records pagination exceeded %d pages for zone %s", maxPages, zone)
		}
		path := fmt.Sprintf("/dns-zones/%s/records?page=%d&page_size=%d",
			url.PathEscape(zone), page, pageSize)
		if recordType != "" {
			path += "&type=" + url.QueryEscape(recordType)
		}
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Records    []dnsRecord `json:"records"`
			TotalCount int         `json:"total_count"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode scaleway records: %w", err)
		}
		all = append(all, resp.Records...)
		if len(resp.Records) == 0 || len(resp.Records) < pageSize {
			break
		}
		if resp.TotalCount > 0 && len(all) >= resp.TotalCount {
			break
		}
	}
	return all, nil
}

// resolveZoneName 解析 zone FQDN 与相对主机名（apex 为空字符串）。
func (c *Client) resolveZoneName(ctx context.Context, name, zoneHint string) (zone, relative string, err error) {
	zone, err = c.findZone(ctx, name, zoneHint)
	if err != nil {
		return "", "", err
	}
	_, sub := domainutil.SplitDomain(name, zone)
	relative = sub
	if relative == "@" {
		relative = ""
	}
	return zone, relative, nil
}

// findZone 分页列出账户 dns-zones，再按 ZoneCandidates 从长到短匹配。
func (c *Client) findZone(ctx context.Context, fulldomain, zoneHint string) (string, error) {
	cacheKey := strings.ToLower(strings.TrimSuffix(cmp.Or(zoneHint, fulldomain), "."))
	if v, ok := c.zoneCache.Load(cacheKey); ok {
		if zone, ok := v.(string); ok {
			return zone, nil
		}
	}

	zones, err := c.listDNSZones(ctx)
	if err != nil {
		return "", err
	}

	candidate := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if zoneHint != "" {
		hint := strings.ToLower(strings.TrimSuffix(zoneHint, "."))
		if _, ok := zones[hint]; ok {
			c.zoneCache.Store(cacheKey, hint)
			c.zoneCache.Store(hint, hint)
			return hint, nil
		}
	}
	for _, root := range domainutil.ZoneCandidates(candidate) {
		if _, ok := zones[root]; ok {
			c.zoneCache.Store(cacheKey, root)
			c.zoneCache.Store(root, root)
			return root, nil
		}
	}
	return "", fmt.Errorf("scaleway zone not found for %s", fulldomain)
}

// listDNSZones 分页拉取账户下全部 DNS zone，返回 zone FQDN 集合。
// TotalCount 仅在 >0 时用于判断是否收齐；为 0 时改以空页或不满页结束。
func (c *Client) listDNSZones(ctx context.Context) (map[string]struct{}, error) {
	zones := make(map[string]struct{})
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("scaleway dns-zones pagination exceeded %d pages", maxPages)
		}
		path := fmt.Sprintf("/dns-zones?page=%d&page_size=%d", page, pageSize)
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var list struct {
			DNSZones   []dnsZone `json:"dns_zones"`
			TotalCount int       `json:"total_count"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("failed to decode scaleway dns-zones: %w", err)
		}
		for _, z := range list.DNSZones {
			zones[z.zoneName()] = struct{}{}
		}
		if len(list.DNSZones) == 0 || len(list.DNSZones) < pageSize {
			break
		}
		if list.TotalCount > 0 && len(zones) >= list.TotalCount {
			break
		}
	}
	return zones, nil
}

// doRequest 执行 Scaleway Domain DNS HTTP 请求（X-Auth-Token）。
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
	req.Header.Set("X-Auth-Token", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("scaleway api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read scaleway response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("scaleway api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}
	return respBody, nil
}
