// Package netlify 实现 Netlify DNS 的 ddns.DNSProvider。
//
// 使用 Bearer Token 调用 API v1；dns_zones 按名称匹配 ZoneCandidates 并缓存 zone id。
//
// Netlify 无记录原地更新端点：ModifyRecord 先 POST 新建，再 DELETE 旧记录。
//
// 若删旧失败，会尽力删除新建记录并返回错误，避免残留双 AAAA。
//
// 相对主机名 apex 使用 "@"。
//
// 构造：NewClient(token, opts…)。
package netlify

import (
	"bytes"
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

// defaultBaseURL 为 Netlify API v1 基址。
const defaultBaseURL = "https://api.netlify.com/api/v1"

// Client Netlify DNS API 客户端。
type Client struct {
	token      string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map   // zone 名称 -> zone ID
	mu         sync.Mutex // 串行化 Add-then-Delete
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Netlify DNS 客户端。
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

// dnsZone 表示 Netlify DNS Zone。
type dnsZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// dnsRecord 表示 Netlify DNS 记录（API 返回字段）。
type dnsRecord struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
	Type     string `json:"type"`
	Value    string `json:"value"`
	TTL      int    `json:"ttl"`
}

// createRecordBody 创建 DNS 记录请求体。
type createRecordBody struct {
	Type     string `json:"type"`
	Hostname string `json:"hostname"`
	Value    string `json:"value"`
	TTL      int    `json:"ttl"`
}

// AddRecord 添加 DNS 记录。
// hostname 为相对名；apex 使用 "@"（与 acme.sh dns_netlify 一致）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	_, err := c.addRecord(ctx, record)
	return err
}

// addRecord 创建记录并返回新记录 ID（响应无 id 时返回空串）。
func (c *Client) addRecord(ctx context.Context, record ddns.RecordInfo) (string, error) {
	zoneID, hostname, err := c.resolveRecord(ctx, record.Name, record.Zone)
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(createRecordBody{
		Type:     record.Type,
		Hostname: hostname,
		Value:    record.Value,
		TTL:      ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return "", fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dns_zones/%s/dns_records", url.PathEscape(zoneID))
	slog.Debug("adding Netlify DNS record", "module", "netlify", "zone_id", zoneID, "hostname", hostname, "type", record.Type)

	respBody, err := c.doRequest(ctx, http.MethodPost, path, body)
	if err != nil {
		return "", err
	}

	var created dnsRecord
	if len(respBody) > 0 {
		if err := json.Unmarshal(respBody, &created); err != nil {
			return "", fmt.Errorf("failed to decode netlify create response: %w", err)
		}
	}
	slog.Info("Netlify DNS record added successfully", "module", "netlify", "hostname", hostname, "type", record.Type, "ipv6", record.Value)
	return created.ID, nil
}

// ModifyRecord 修改 DNS 记录（先增后删）。
//
// 要求 record.ID 为待替换的旧记录 id。删旧失败时若已拿到新记录 id，会尝试删除新建记录以免双值残留。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("netlify modify requires record id")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	newID, err := c.addRecord(ctx, record)
	if err != nil {
		return err
	}
	if err := c.DeleteRecord(ctx, record); err != nil {
		if newID != "" {
			rollback := record
			rollback.ID = newID
			if rbErr := c.DeleteRecord(ctx, rollback); rbErr != nil {
				return fmt.Errorf("netlify modify: delete old failed: %w (rollback new %s also failed: %v)", err, newID, rbErr)
			}
		}
		return fmt.Errorf("netlify modify: delete old failed after add: %w", err)
	}
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("netlify delete requires record id")
	}
	zoneID, _, err := c.resolveRecord(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	path := fmt.Sprintf("/dns_zones/%s/dns_records/%s", url.PathEscape(zoneID), url.PathEscape(record.ID))
	slog.Debug("deleting Netlify DNS record", "module", "netlify", "zone_id", zoneID, "record_id", record.ID)

	_, err = c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}

	slog.Info("Netlify DNS record deleted successfully", "module", "netlify", "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（列出 zone 下全部记录后按类型过滤）。
// Name 拼为 FQDN，回填 Zone，ID 使用记录 id。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneID, zoneName, err := c.findZone(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/dns_zones/%s/dns_records", url.PathEscape(zoneID))
	slog.Debug("querying Netlify DNS records", "module", "netlify", "zone", zoneName, "type", recordType)

	respBody, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	var records []dnsRecord
	if err := json.Unmarshal(respBody, &records); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  recordFQDN(r.Hostname, zoneName),
			Zone:  zoneName,
			Type:  r.Type,
			Value: r.Value,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolveRecord 解析 zone ID 与写入用相对 hostname。
// 以 findZone 命中的 zone 为准拆分，避免 zoneHint 缺失时相对名偏差。
func (c *Client) resolveRecord(ctx context.Context, name, zoneHint string) (zoneID, hostname string, err error) {
	id, zoneName, err := c.findZone(ctx, name, zoneHint)
	if err != nil {
		return "", "", err
	}
	_, sub := domainutil.SplitDomain(name, zoneName)
	hostname = sub
	if hostname == "" || hostname == "@" {
		hostname = "@"
	}
	return id, hostname, nil
}

// findZone 查找 fulldomain 对应的 Netlify zone。
// preferredRoot 非空时优先按该名查缓存；否则按 ZoneCandidates 从长到短匹配。
// 缓存未命中时列出全部 dns_zones 并写入 sync.Map。
func (c *Client) findZone(ctx context.Context, fulldomain, preferredRoot string) (zoneID, zoneName string, err error) {
	preferredRoot = strings.ToLower(strings.TrimSuffix(preferredRoot, "."))
	if preferredRoot != "" {
		if v, ok := c.zoneCache.Load(preferredRoot); ok {
			if id, ok := v.(string); ok {
				return id, preferredRoot, nil
			}
		}
	}

	candidate := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	for _, root := range domainutil.ZoneCandidates(candidate) {
		if v, ok := c.zoneCache.Load(root); ok {
			if id, ok := v.(string); ok {
				return id, root, nil
			}
		}
	}

	respBody, err := c.doRequest(ctx, http.MethodGet, "/dns_zones", nil)
	if err != nil {
		return "", "", err
	}

	var zones []dnsZone
	if err := json.Unmarshal(respBody, &zones); err != nil {
		return "", "", fmt.Errorf("failed to decode dns zones: %w", err)
	}

	for _, z := range zones {
		name := strings.ToLower(strings.TrimSuffix(z.Name, "."))
		if name != "" && z.ID != "" {
			c.zoneCache.Store(name, z.ID)
		}
	}

	if preferredRoot != "" {
		if v, ok := c.zoneCache.Load(preferredRoot); ok {
			if id, ok := v.(string); ok {
				return id, preferredRoot, nil
			}
		}
	}

	for _, root := range domainutil.ZoneCandidates(candidate) {
		if v, ok := c.zoneCache.Load(root); ok {
			if id, ok := v.(string); ok {
				return id, root, nil
			}
		}
	}
	return "", "", fmt.Errorf("netlify zone not found for %s", fulldomain)
}

// recordFQDN 将 API 返回的 hostname 规范为 FQDN。
// 兼容相对名、"@"、以及已是 FQDN 的返回值。
func recordFQDN(hostname, zoneName string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	zone := strings.ToLower(strings.TrimSuffix(zoneName, "."))
	switch {
	case host == "" || host == "@" || host == zone:
		return zone
	case strings.HasSuffix(host, "."+zone):
		return host
	default:
		return host + "." + zone
	}
}

// doRequest 执行 Bearer 认证 HTTP 请求，检查 2xx 并返回响应体。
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
		return nil, fmt.Errorf("netlify api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("netlify api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}
