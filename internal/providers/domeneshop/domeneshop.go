// Package domeneshop 实现 Domeneshop DNS API v0 的 ddns.DNSProvider。
//
// 认证为 HTTP Basic：token 作用户名，secret 作密码。
// 基址 https://api.domeneshop.no/v0。
//
// zone 通过 GET /domains 列出账号域名，再按 ZoneCandidates 从长到短匹配。
// 记录：GET/POST /domains/{id}/dns，PUT/DELETE /domains/{id}/dns/{recordId}。
// RecordInfo.ID 为官方数字 ID。apex 的 host 为 "@"。
// TTL 须为 60 的倍数，范围 60..604800。
//
// 构造：NewClient(token, secret, opts…)。
package domeneshop

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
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

const (
	// defaultBaseURL 为 Domeneshop API v0 基址。
	defaultBaseURL = "https://api.domeneshop.no/v0"
	minTTL         = 60     // API 允许的最小 TTL（秒）
	maxTTL         = 604800 // API 允许的最大 TTL（秒，7 天）
)

// Client Domeneshop DNS API 客户端。
type Client struct {
	token      string
	secret     string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // 查询域名 -> zoneRef
}

// zoneRef 缓存已匹配的 zone 名称与域名 ID。
type zoneRef struct {
	name string
	id   int64
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Domeneshop DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token, secret string, opts ...Option) *Client {
	c := &Client{
		token:      token,
		secret:     secret,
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

// domainInfo 为 GET /domains 的一项。
type domainInfo struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
}

// dnsRecord 为 Domeneshop DNS 记录。
type dnsRecord struct {
	ID   int64  `json:"id,omitzero"`
	Host string `json:"host"`
	TTL  int    `json:"ttl,omitzero"`
	Type string `json:"type"`
	Data string `json:"data"`
}

// httpStatusError 表示 Domeneshop API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("domeneshop api error: status %d, body: %s", e.status, e.body)
}

// AddRecord 添加 DNS 记录（POST /domains/{id}/dns）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	ref, host, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(dnsRecord{
		Host: host,
		TTL:  normalizeTTL(record.TTL),
		Type: record.Type,
		Data: record.Value,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("adding Domeneshop DNS record", "module", "domeneshop", "zone", ref.name, "host", host, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, dnsPath(ref.id), payload); err != nil {
		return err
	}
	slog.Info("Domeneshop DNS record added", "module", "domeneshop", "zone", ref.name, "host", host, "ipv6", record.Value)
	return nil
}

// ModifyRecord 按记录 ID 更新 DNS 记录（PUT /domains/{id}/dns/{recordId}）。须提供 RecordInfo.ID。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("domeneshop: record id is required to modify a record")
	}
	ref, host, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(dnsRecord{
		Host: host,
		TTL:  normalizeTTL(record.TTL),
		Type: record.Type,
		Data: record.Value,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("modifying Domeneshop DNS record", "module", "domeneshop", "zone", ref.name, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPut, dnsRecordPath(ref.id, record.ID), payload); err != nil {
		return err
	}
	slog.Info("Domeneshop DNS record modified", "module", "domeneshop", "zone", ref.name, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 按记录 ID 删除 DNS 记录。须提供 RecordInfo.ID。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("domeneshop: record id is required to delete a record")
	}
	ref, _, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	slog.Debug("deleting Domeneshop DNS record", "module", "domeneshop", "zone", ref.name, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, dnsRecordPath(ref.id, record.ID), nil); err != nil {
		return err
	}
	slog.Info("Domeneshop DNS record deleted", "module", "domeneshop", "zone", ref.name, "record_id", record.ID)
	return nil
}

// GetRecords 列出 zone 下指定类型的全部记录；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	ref, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Domeneshop DNS records", "module", "domeneshop", "zone", ref.name, "type", recordType)
	body, err := c.doRequest(ctx, http.MethodGet, dnsPath(ref.id), nil)
	if err != nil {
		return nil, err
	}
	var recs []dnsRecord
	if err := json.Unmarshal(body, &recs); err != nil {
		return nil, fmt.Errorf("failed to decode domeneshop records: %w", err)
	}
	result := make([]ddns.RecordInfo, 0, len(recs))
	for _, r := range recs {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		name := ref.name
		if r.Host != "" && r.Host != "@" {
			name = r.Host + "." + ref.name
		}
		result = append(result, ddns.RecordInfo{
			ID:    strconv.FormatInt(r.ID, 10),
			Name:  name,
			Zone:  ref.name,
			Type:  r.Type,
			Value: r.Data,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolve 解析 zone 与相对 host（apex 为 "@"）。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zoneRef, string, error) {
	lookup := name
	if zoneHint != "" {
		lookup = zoneHint
	}
	ref, err := c.findZone(ctx, lookup)
	if err != nil {
		return zoneRef{}, "", err
	}
	_, host := domainutil.SplitDomain(name, ref.name)
	return ref, host, nil
}

// findZone 列出账号域名后按 ZoneCandidates 从长到短匹配并缓存。
func (c *Client) findZone(ctx context.Context, fulldomain string) (zoneRef, error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if v, ok := c.zoneCache.Load(fulldomain); ok {
		if ref, ok := v.(zoneRef); ok && ref.name != "" {
			return ref, nil
		}
	}
	body, err := c.doRequest(ctx, http.MethodGet, "/domains", nil)
	if err != nil {
		return zoneRef{}, err
	}
	var domains []domainInfo
	if err := json.Unmarshal(body, &domains); err != nil {
		return zoneRef{}, fmt.Errorf("failed to decode domeneshop domains: %w", err)
	}
	byName := make(map[string]int64, len(domains))
	for _, d := range domains {
		byName[strings.ToLower(d.Domain)] = d.ID
	}
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		if id, ok := byName[candidate]; ok {
			ref := zoneRef{name: candidate, id: id}
			c.zoneCache.Store(fulldomain, ref)
			return ref, nil
		}
	}
	return zoneRef{}, fmt.Errorf("domeneshop domain not found for %s", fulldomain)
}

// dnsPath 返回域名下 DNS 记录集合路径。
func dnsPath(id int64) string {
	return "/domains/" + strconv.FormatInt(id, 10) + "/dns"
}

// dnsRecordPath 返回单条 DNS 记录路径。
func dnsRecordPath(domainID int64, recordID string) string {
	return dnsPath(domainID) + "/" + recordID
}

// normalizeTTL 将 TTL 规范到 60 的倍数，并限制在 API 允许范围内。
func normalizeTTL(ttl int) int {
	ttl = ddns.RecordTTL(ttl)
	ttl = ((ttl + 59) / 60) * 60
	return min(max(ttl, minTTL), maxTTL)
}

// doRequest 执行 Basic 认证请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.token, c.secret)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("domeneshop api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read domeneshop response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: httputil.TruncateForLog(string(respBody))}
	}
	return respBody, nil
}
