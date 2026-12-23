// Package dynu 实现 Dynu DNS API v2 的 ddns.DNSProvider。
//
// 认证头为 API-Key（官方同时支持 OAuth）。
// 基址 https://api.dynu.com/v2。
//
// zone 经 GET /dns/getroot/{hostname} 解析 domainName 与 domain id。
// 记录：GET/POST /dns/{id}/record，更新为 POST /dns/{id}/record/{recordId}（须提交完整记录体），
// 删除 DELETE 同路径。RecordInfo.ID 为官方数字 ID。
// apex 的 nodeName 为空串。AAAA 值在 ipv6Address。
//
// 部分错误以 HTTP 200 + body.statusCode 返回，实现会同时检查二者。
//
// 构造：NewClient(apiKey, opts…)。
package dynu

import (
	"bytes"
	"context"
	"encoding/json/v2"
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
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 Dynu API v2 基址。
const defaultBaseURL = "https://api.dynu.com/v2"

// Client Dynu DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // 查询域名 -> zoneRef
}

// zoneRef 缓存 Dynu 域名 ID 与根域名。
type zoneRef struct {
	id   int64
	name string
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Dynu DNS 客户端。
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

// apiStatus 为 Dynu 响应中的业务状态。
type apiStatus struct {
	StatusCode int    `json:"statusCode"`
	Message    string `json:"message"`
	Type       string `json:"type"`
}

// hostnameInfo 为 GET /dns/getroot/{hostname} 响应。
type hostnameInfo struct {
	apiStatus
	ID         int64  `json:"id"`
	DomainName string `json:"domainName"`
	Hostname   string `json:"hostname"`
	Node       string `json:"node"`
}

// dnsRecord 为 Dynu DNS 记录。
type dnsRecord struct {
	ID          int64  `json:"id,omitzero"`
	DomainID    int64  `json:"domainId,omitzero"`
	DomainName  string `json:"domainName,omitempty"`
	NodeName    string `json:"nodeName"`
	Hostname    string `json:"hostname,omitempty"`
	RecordType  string `json:"recordType"`
	TTL         int    `json:"ttl"`
	State       bool   `json:"state"`
	IPv4Address string `json:"ipv4Address,omitempty"`
	IPv6Address string `json:"ipv6Address,omitempty"`
	Host        string `json:"host,omitempty"`
	TextData    string `json:"textData,omitempty"`
	Content     string `json:"content,omitempty"`
}

// recordsResponse 为 GET /dns/{id}/record 响应。
type recordsResponse struct {
	apiStatus
	DNSRecords []dnsRecord `json:"dnsRecords"`
}

// httpStatusError 表示 Dynu API 返回的失败响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("dynu api error: status %d, body: %s", e.status, e.body)
}

// AddRecord 添加 DNS 记录（POST /dns/{id}/record）。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	ref, node, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(recordBody(record, ref, node))
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("adding Dynu DNS record", "module", "dynu", "zone", ref.name, "node", node, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, recordPath(ref.id, ""), payload); err != nil {
		return err
	}
	slog.Info("Dynu DNS record added", "module", "dynu", "zone", ref.name, "node", node, "ipv6", record.Value)
	return nil
}

// ModifyRecord 按记录 ID 更新 DNS 记录（POST 完整记录体）。须提供 RecordInfo.ID。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("dynu: record id is required to modify a record")
	}
	ref, node, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(recordBody(record, ref, node))
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	slog.Debug("modifying Dynu DNS record", "module", "dynu", "zone", ref.name, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodPost, recordPath(ref.id, record.ID), payload); err != nil {
		return err
	}
	slog.Info("Dynu DNS record modified", "module", "dynu", "zone", ref.name, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 按记录 ID 删除 DNS 记录。须提供 RecordInfo.ID。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("dynu: record id is required to delete a record")
	}
	ref, _, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	slog.Debug("deleting Dynu DNS record", "module", "dynu", "zone", ref.name, "record_id", record.ID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(ref.id, record.ID), nil); err != nil {
		return err
	}
	slog.Info("Dynu DNS record deleted", "module", "dynu", "zone", ref.name, "record_id", record.ID)
	return nil
}

// GetRecords 列出 zone 下指定类型的全部记录；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	ref, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	slog.Debug("querying Dynu DNS records", "module", "dynu", "zone", ref.name, "type", recordType)
	body, err := c.doRequest(ctx, http.MethodGet, recordPath(ref.id, ""), nil)
	if err != nil {
		return nil, err
	}
	var resp recordsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to decode dynu records: %w", err)
	}
	result := make([]ddns.RecordInfo, 0, len(resp.DNSRecords))
	for _, r := range resp.DNSRecords {
		if recordType != "" && !strings.EqualFold(r.RecordType, recordType) {
			continue
		}
		name := r.Hostname
		if name == "" {
			if r.NodeName == "" {
				name = ref.name
			} else {
				name = r.NodeName + "." + ref.name
			}
		}
		result = append(result, ddns.RecordInfo{
			ID:    strconv.FormatInt(r.ID, 10),
			Name:  strings.TrimSuffix(strings.ToLower(name), "."),
			Zone:  ref.name,
			Type:  r.RecordType,
			Value: recordValue(r),
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// resolve 解析 zone 与相对 nodeName（apex 为空串）。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zoneRef, string, error) {
	lookup := name
	if zoneHint != "" {
		lookup = zoneHint
	}
	ref, err := c.findZone(ctx, lookup)
	if err != nil {
		return zoneRef{}, "", err
	}
	_, sub := domainutil.SplitDomain(name, ref.name)
	if sub == "@" {
		sub = ""
	}
	return ref, sub, nil
}

// findZone 通过 getroot 解析根域名与 ID 并缓存。
func (c *Client) findZone(ctx context.Context, fulldomain string) (zoneRef, error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	if v, ok := c.zoneCache.Load(fulldomain); ok {
		if ref, ok := v.(zoneRef); ok && ref.name != "" {
			return ref, nil
		}
	}
	body, err := c.doRequest(ctx, http.MethodGet, "/dns/getroot/"+url.PathEscape(fulldomain), nil)
	if err != nil {
		return zoneRef{}, err
	}
	var info hostnameInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return zoneRef{}, fmt.Errorf("failed to decode dynu getroot: %w", err)
	}
	if info.ID == 0 || info.DomainName == "" {
		return zoneRef{}, fmt.Errorf("dynu domain not found for %s", fulldomain)
	}
	ref := zoneRef{id: info.ID, name: strings.ToLower(info.DomainName)}
	c.zoneCache.Store(fulldomain, ref)
	return ref, nil
}

// recordBody 构造创建/更新请求体。
func recordBody(record ddns.RecordInfo, ref zoneRef, node string) dnsRecord {
	body := dnsRecord{
		DomainID:   ref.id,
		NodeName:   node,
		RecordType: record.Type,
		TTL:        ddns.RecordTTL(record.TTL),
		State:      true,
	}
	if body.RecordType == "" {
		body.RecordType = "AAAA"
	}
	switch strings.ToUpper(body.RecordType) {
	case "A":
		body.IPv4Address = record.Value
	case "AAAA":
		body.IPv6Address = record.Value
	case "TXT":
		body.TextData = record.Value
	default:
		body.Host = record.Value
	}
	return body
}

// recordValue 按类型取出记录内容。
func recordValue(r dnsRecord) string {
	switch strings.ToUpper(r.RecordType) {
	case "A":
		return r.IPv4Address
	case "AAAA":
		return r.IPv6Address
	case "TXT":
		return r.TextData
	default:
		if r.Host != "" {
			return r.Host
		}
		return r.Content
	}
}

// recordPath 返回记录集合或单条记录路径。
func recordPath(domainID int64, recordID string) string {
	path := "/dns/" + strconv.FormatInt(domainID, 10) + "/record"
	if recordID != "" {
		path += "/" + url.PathEscape(recordID)
	}
	return path
}

// doRequest 执行带 API-Key 的请求；同时检查 HTTP 状态与 body.statusCode。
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
	req.Header.Set("API-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("dynu api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read dynu response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: httputil.TruncateForLog(string(respBody))}
	}
	var st apiStatus
	if len(respBody) > 0 {
		if err := json.Unmarshal(respBody, &st); err == nil && st.StatusCode >= 400 {
			return nil, &httpStatusError{status: st.StatusCode, body: httputil.TruncateForLog(string(respBody))}
		}
	}
	return respBody, nil
}
