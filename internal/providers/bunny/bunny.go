// Package bunny 实现 Bunny.net DNS 的 ddns.DNSProvider。
//
// 认证使用 HTTP 头 AccessKey；API 基址为 https://api.bunny.net。
//
// 记录类型在 API 中为数字枚举（AAAA=1）。zone 按 ZoneCandidates 从长到短匹配账户 Domain，避免短后缀缓存抢先命中。
//
// 相对主机名 apex 使用空字符串；读路径同时兼容 Name 为 "@"。
//
// 构造：NewClient(apiKey, opts…)。
package bunny

import (
	"bytes"
	"context"
	"encoding/json"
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

// defaultBaseURL 为 Bunny.net 公共 API 基址。
const defaultBaseURL = "https://api.bunny.net"

// Bunny DNS 记录类型枚举（API 使用数字；本包主要使用 AAAA）。
const (
	recordTypeA     = 0
	recordTypeAAAA  = 1
	recordTypeCNAME = 2
	recordTypeTXT   = 3
)

// Client Bunny.net DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // zone 名称 -> zone ID (int64)
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Bunny.net DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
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

// dnsZone 表示 Bunny DNS Zone。
type dnsZone struct {
	ID      int64       `json:"Id"`
	Domain  string      `json:"Domain"`
	Records []dnsRecord `json:"Records"`
}

// dnsRecord 表示 Bunny DNS 记录。
type dnsRecord struct {
	ID    int64  `json:"Id"`
	Type  int    `json:"Type"`
	Name  string `json:"Name"`
	Value string `json:"Value"`
	TTL   int    `json:"Ttl"`
}

// zonesListResponse 为 Zone 列表分页响应。
type zonesListResponse struct {
	Items []dnsZone `json:"Items"`
}

// recordPayload 为新增/修改记录的请求体。
type recordPayload struct {
	ID    int64  `json:"Id,omitempty"`
	Type  int    `json:"Type"`
	Name  string `json:"Name"`
	Value string `json:"Value"`
	TTL   int    `json:"Ttl"`
}

// AddRecord 添加 DNS 记录（PUT /dnszone/{id}/records）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, zoneName, host, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	typeNum, err := recordTypeToInt(record.Type)
	if err != nil {
		return err
	}

	body, err := json.Marshal(recordPayload{
		Type:  typeNum,
		Name:  host,
		Value: record.Value,
		TTL:   ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dnszone/%d/records", zoneID)
	slog.Debug("adding Bunny DNS record", "module", "bunny", "zone", zoneName, "type", record.Type)
	_, err = c.doRequest(ctx, http.MethodPut, path, body)
	if err != nil {
		return err
	}
	slog.Info("Bunny DNS record added successfully", "module", "bunny", "zone", zoneName, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录（POST /dnszone/{id}/records/{recordId}）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, zoneName, host, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	recordID, err := strconv.ParseInt(record.ID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid bunny record id %q: %w", record.ID, err)
	}

	typeNum, err := recordTypeToInt(record.Type)
	if err != nil {
		return err
	}

	body, err := json.Marshal(recordPayload{
		ID:    recordID,
		Type:  typeNum,
		Name:  host,
		Value: record.Value,
		TTL:   ddns.RecordTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}

	path := fmt.Sprintf("/dnszone/%d/records/%d", zoneID, recordID)
	slog.Debug("modifying Bunny DNS record", "module", "bunny", "zone", zoneName, "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	slog.Info("Bunny DNS record modified successfully", "module", "bunny", "zone", zoneName, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录（DELETE /dnszone/{id}/records/{recordId}）。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, zoneName, _, err := c.resolveZone(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}

	recordID, err := strconv.ParseInt(record.ID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid bunny record id %q: %w", record.ID, err)
	}

	path := fmt.Sprintf("/dnszone/%d/records/%d", zoneID, recordID)
	slog.Debug("deleting Bunny DNS record", "module", "bunny", "zone", zoneName, "record_id", record.ID)
	_, err = c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	slog.Info("Bunny DNS record deleted successfully", "module", "bunny", "zone", zoneName, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（GET /dnszone/{id}，按类型过滤）。
// Name 拼为完整 FQDN 并回填 Zone；apex 的空串与 "@" 均视为根记录。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneID, zoneName, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}

	body, err := c.doRequest(ctx, http.MethodGet, fmt.Sprintf("/dnszone/%d", zoneID), nil)
	if err != nil {
		return nil, err
	}

	var zone dnsZone
	if err := json.Unmarshal(body, &zone); err != nil {
		return nil, fmt.Errorf("failed to decode bunny zone: %w", err)
	}

	wantType := -1
	if recordType != "" {
		wantType, err = recordTypeToInt(recordType)
		if err != nil {
			return nil, err
		}
	}

	result := make([]ddns.RecordInfo, 0, len(zone.Records))
	for _, r := range zone.Records {
		if wantType >= 0 && r.Type != wantType {
			continue
		}
		typeStr := recordTypeToString(r.Type)
		if typeStr == "" {
			continue
		}
		name := zoneName
		if r.Name != "" && r.Name != "@" {
			name = r.Name + "." + zoneName
		}
		result = append(result, ddns.RecordInfo{
			ID:    strconv.FormatInt(r.ID, 10),
			Name:  name,
			Zone:  zoneName,
			Type:  typeStr,
			Value: r.Value,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolveZone 解析 zone ID、zone 名与相对主机名（apex 为空字符串）。
func (c *Client) resolveZone(ctx context.Context, name, zoneHint string) (zoneID int64, zoneName, host string, err error) {
	root, sub := domainutil.SplitDomain(name, zoneHint)
	id, zone, err := c.findZone(ctx, name)
	if err != nil {
		return 0, "", "", err
	}
	// 优先用 findZone 命中的真实 zone；若 SplitDomain 根域一致则用 sub，否则按后缀差算相对名。
	host = relativeHost(name, zone)
	if root != "" && strings.EqualFold(root, zone) {
		host = sub
		if host == "@" {
			host = ""
		}
	}
	return id, zone, host, nil
}

// relativeHost 计算相对主机名；apex 返回空字符串。
func relativeHost(fulldomain, zone string) string {
	fqdn := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	z := strings.ToLower(strings.TrimSuffix(zone, "."))
	if fqdn == z {
		return ""
	}
	if host, ok := strings.CutSuffix(fqdn, "."+z); ok {
		return host
	}
	return fqdn
}

// findZone 按 ZoneCandidates 从长到短匹配 Bunny Domain，命中后缓存 zone id。
// 对每个候选先查缓存再查列表，避免短后缀缓存跳过更长真实 zone。
func (c *Client) findZone(ctx context.Context, fulldomain string) (int64, string, error) {
	candidate := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	zones, err := c.listZones(ctx)
	if err != nil {
		return 0, "", err
	}

	for _, root := range domainutil.ZoneCandidates(candidate) {
		if v, ok := c.zoneCache.Load(root); ok {
			if id, ok := v.(int64); ok {
				return id, root, nil
			}
		}
		for _, z := range zones {
			domain := strings.ToLower(strings.TrimSuffix(z.Domain, "."))
			if domain == root {
				c.zoneCache.Store(root, z.ID)
				return z.ID, root, nil
			}
		}
	}
	return 0, "", fmt.Errorf("bunny zone not found for %s", fulldomain)
}

// listZones 分页拉取账户下全部 DNS Zone。
func (c *Client) listZones(ctx context.Context) ([]dnsZone, error) {
	const perPage = 100
	var all []dnsZone
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/dnszone?page=%d&perPage=%d", page, perPage)
		body, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var resp zonesListResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode bunny zones: %w", err)
		}
		all = append(all, resp.Items...)
		if len(resp.Items) < perPage {
			return all, nil
		}
	}
	return nil, fmt.Errorf("bunny: zone pagination exceeded maxPages=%d", maxPages)
}

// recordTypeToInt 将记录类型字符串转为 Bunny 数字枚举。
func recordTypeToInt(t string) (int, error) {
	switch strings.ToUpper(t) {
	case "A":
		return recordTypeA, nil
	case "AAAA":
		return recordTypeAAAA, nil
	case "CNAME":
		return recordTypeCNAME, nil
	case "TXT":
		return recordTypeTXT, nil
	default:
		return 0, fmt.Errorf("unsupported bunny record type: %s", t)
	}
}

// recordTypeToString 将 Bunny 数字枚举转为记录类型字符串；未知类型返回空。
func recordTypeToString(t int) string {
	switch t {
	case recordTypeA:
		return "A"
	case recordTypeAAAA:
		return "AAAA"
	case recordTypeCNAME:
		return "CNAME"
	case recordTypeTXT:
		return "TXT"
	default:
		return ""
	}
}

// doRequest 执行 AccessKey 认证 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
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
	req.Header.Set("AccessKey", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bunny api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read bunny response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("bunny api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}
	return respBody, nil
}
