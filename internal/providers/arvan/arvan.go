// Package arvan 实现 ArvanCloud CDN DNS 的 ddns.DNSProvider。
//
// 认证为 Authorization 头中的 API Token；无方案前缀时自动补 "Apikey "。
//
// 记录 API：/cdn/4.0/domains/{domain}/dns-records（列表分页、创建、更新、删除）。
// 类型请求/响应均为小写（aaaa），对外转为大写；AAAA 的 value 为 [{ip}] 数组（读侧兼容旧 object）。
// TTL 向上取整到 Arvan 允许档位。GetRecords 将入参当作已注册域名（不探测更短 zone）。
//
// 构造：NewClient(token, opts…)。
package arvan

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
	"unicode"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 ArvanCloud CDN 域名 API 基址。
const defaultBaseURL = "https://napi.arvancloud.ir/cdn/4.0/domains"

// allowedTTLs 为 Arvan 接受的 TTL 取值（秒）。
var allowedTTLs = []int{120, 180, 300, 600, 900, 1800, 3600, 7200, 18000, 43200, 86400, 172800, 432000}

// Client ArvanCloud DNS API 客户端。
type Client struct {
	authorization string // 已规范化的 Authorization 头值
	baseURL       string
	httpClient    *http.Client
	mu            sync.Mutex // 串行化 A/AAAA 读改写，避免并发覆盖 IP 数组
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 ArvanCloud DNS 客户端。
// token 可带或不带 "Apikey " 前缀。默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
		authorization: normalizeAuthorization(token),
		baseURL:       defaultBaseURL,
		httpClient:    httputil.NewHTTPClient(15 * time.Second),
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

// normalizeAuthorization 去除首尾空白与引号；不含空白（即无授权方案前缀）时补 "Apikey "。
func normalizeAuthorization(token string) string {
	token = strings.Trim(strings.TrimSpace(token), `"`)
	if token == "" || strings.ContainsFunc(token, unicode.IsSpace) {
		return token
	}
	return "Apikey " + token
}

// recordValue 为 Arvan 记录的 value 对象（AAAA 使用 ip 字段）。
type recordValue struct {
	IP string `json:"ip,omitempty"`
}

// dnsRecord 为 dns-records 列表项。
type dnsRecord struct {
	ID    string          `json:"id"`
	Type  string          `json:"type"`
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	TTL   int             `json:"ttl"`
}

// recordBody 为创建/更新记录的请求体（A/AAAA 的 value 为对象数组）。
type recordBody struct {
	Type  string        `json:"type"`
	Name  string        `json:"name"`
	Value []recordValue `json:"value"`
	TTL   int           `json:"ttl"`
}

// pageMeta 为分页信息。
type pageMeta struct {
	CurrentPage int `json:"current_page"`
	LastPage    int `json:"last_page"`
}

// recordsPage 为 dns-records 列表响应；分页信息可能在顶层或 meta 下。
type recordsPage struct {
	Data []dnsRecord `json:"data"`
	pageMeta
	Meta pageMeta `json:"meta"`
}

// hasMore 判断在当前页之后是否还有下一页。
func (p recordsPage) hasMore(page int) bool {
	last := max(p.LastPage, p.Meta.LastPage)
	return last > page
}

// AddRecord 添加 DNS 记录；apex 的 name 为 "@"。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, sub := domainutil.SplitDomain(record.Name, record.Zone)
	body, err := marshalRecord(record, sub)
	if err != nil {
		return err
	}

	slog.Debug("adding Arvan DNS record", "module", "arvan", "domain", domain, "subdomain", sub, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, recordsPath(domain), nil, body); err != nil {
		return err
	}
	slog.Info("Arvan DNS record added successfully", "module", "arvan", "domain", domain, "subdomain", sub, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录。
// A/AAAA 且 ID 为 "apiID|oldIP" 时读改写 value 数组，避免覆盖同名兄弟地址。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("arvan: record id is required to modify a record")
	}
	apiID, oldValue, composite := splitRecordID(record.ID)
	if composite && isAddrType(record.Type) {
		return c.rewriteAddrRecord(ctx, record, apiID, oldValue, false)
	}
	domain, sub := domainutil.SplitDomain(record.Name, record.Zone)
	body, err := marshalRecord(record, sub)
	if err != nil {
		return err
	}

	slog.Debug("modifying Arvan DNS record", "module", "arvan", "domain", domain, "record_id", apiID)
	if _, err := c.doRequest(ctx, http.MethodPut, recordPath(domain, apiID), nil, body); err != nil {
		return err
	}
	slog.Info("Arvan DNS record modified successfully", "module", "arvan", "domain", domain, "record_id", apiID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
// A/AAAA 复合 ID 时只从 value 数组去掉对应 IP；数组空了才 DELETE 整条记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	if record.ID == "" {
		return fmt.Errorf("arvan: record id is required to delete a record")
	}
	apiID, oldValue, composite := splitRecordID(record.ID)
	if composite && (record.Type == "" || isAddrType(record.Type)) {
		return c.rewriteAddrRecord(ctx, record, apiID, oldValue, true)
	}
	domain, _ := domainutil.SplitDomain(record.Name, record.Zone)

	slog.Debug("deleting Arvan DNS record", "module", "arvan", "domain", domain, "record_id", apiID)
	if _, err := c.doRequest(ctx, http.MethodDelete, recordPath(domain, apiID), nil, nil); err != nil {
		return err
	}
	slog.Info("Arvan DNS record deleted successfully", "module", "arvan", "domain", domain, "record_id", apiID)
	return nil
}

// rewriteAddrRecord 对 A/AAAA 记录做读改写：替换或删除 oldValue。
func (c *Client) rewriteAddrRecord(ctx context.Context, record ddns.RecordInfo, apiID, oldValue string, deleting bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	domain, sub := domainutil.SplitDomain(record.Name, record.Zone)
	current, err := c.getRecord(ctx, domain, apiID)
	if err != nil {
		return err
	}
	ips, err := parseAAAAValues(current.Value)
	if err != nil {
		return err
	}
	next := make([]recordValue, 0, len(ips))
	replaced := false
	for _, ip := range ips {
		if ip == oldValue && !replaced {
			replaced = true
			if !deleting {
				next = append(next, recordValue{IP: record.Value})
			}
			continue
		}
		if !deleting && ip == record.Value {
			continue
		}
		next = append(next, recordValue{IP: ip})
	}
	if !replaced && !deleting {
		next = append(next, recordValue{IP: record.Value})
	}
	if deleting && len(next) == 0 {
		_, err := c.doRequest(ctx, http.MethodDelete, recordPath(domain, apiID), nil, nil)
		return err
	}
	body, err := json.Marshal(recordBody{
		Type:  strings.ToLower(cmp.Or(record.Type, current.Type)),
		Name:  sub,
		Value: next,
		TTL:   normalizeTTL(record.TTL),
	})
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	_, err = c.doRequest(ctx, http.MethodPut, recordPath(domain, apiID), nil, body)
	return err
}

// getRecord 读取单条 DNS 记录。
func (c *Client) getRecord(ctx context.Context, domain, id string) (*dnsRecord, error) {
	body, err := c.doRequest(ctx, http.MethodGet, recordPath(domain, id), nil, nil)
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Data dnsRecord `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return nil, fmt.Errorf("failed to decode record: %w", err)
	}
	if wrapped.Data.ID == "" {
		var rec dnsRecord
		if err := json.Unmarshal(body, &rec); err != nil {
			return nil, fmt.Errorf("failed to decode record: %w", err)
		}
		return &rec, nil
	}
	return &wrapped.Data, nil
}

// GetRecords 查询 domain 下指定类型的记录（自动翻页）；空 recordType 返回全部类型。
// fulldomain 已是配置根域，整段作为 Arvan 域名，不经 SplitDomain 取末两段。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	slog.Debug("querying Arvan DNS records", "module", "arvan", "domain", domain, "type", recordType)

	items, err := providerkit.CollectPages(ctx, func(ctx context.Context, page int) ([]dnsRecord, bool, error) {
		query := url.Values{
			"page":     {fmt.Sprint(page)},
			"per_page": {"100"},
		}
		if recordType != "" {
			query.Set("type", strings.ToLower(recordType))
		}
		respBody, err := c.doRequest(ctx, http.MethodGet, recordsPath(domain), query, nil)
		if err != nil {
			return nil, false, err
		}
		var result recordsPage
		if err := json.Unmarshal(respBody, &result); err != nil {
			return nil, false, fmt.Errorf("failed to decode response: %w", err)
		}
		return result.Data, result.hasMore(page), nil
	}, 0)
	if err != nil {
		return nil, err
	}

	result := make([]ddns.RecordInfo, 0, len(items))
	for _, r := range items {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		name := domain
		if r.Name != "@" && r.Name != "" {
			name = r.Name + "." + domain
		}
		upperType := strings.ToUpper(r.Type)
		if isAddrType(r.Type) {
			ips, err := parseAAAAValues(r.Value)
			if err != nil {
				slog.Warn("skipping Arvan record with undecodable value", "module", "arvan", "id", r.ID, "type", r.Type, "error", err)
				continue
			}
			for _, ip := range ips {
				result = append(result, ddns.RecordInfo{
					ID:    r.ID + "|" + ip,
					Name:  name,
					Zone:  domain,
					Type:  upperType,
					Value: ip,
					TTL:   r.TTL,
				})
			}
			continue
		}
		value, err := parseRecordValue(r.Type, r.Value)
		if err != nil {
			slog.Warn("skipping Arvan record with undecodable value", "module", "arvan", "id", r.ID, "type", r.Type, "error", err)
			continue
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID,
			Name:  name,
			Zone:  domain,
			Type:  upperType,
			Value: value,
			TTL:   r.TTL,
		})
	}
	return result, nil
}

// parseRecordValue 按记录类型解析 Arvan value 对象。
func parseRecordValue(recordType string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	switch strings.ToLower(recordType) {
	case "a", "aaaa", "":
		return parseAAAAValue(raw)
	case "cname", "ns", "mx":
		var obj struct {
			Host string `json:"host"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode %s value: %w", recordType, err)
		}
		return strings.TrimSuffix(obj.Host, "."), nil
	case "aname":
		var obj struct {
			Location string `json:"location"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode aname value: %w", err)
		}
		return strings.TrimSuffix(obj.Location, "."), nil
	case "txt", "spf", "dkim":
		var obj struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode %s value: %w", recordType, err)
		}
		return obj.Text, nil
	case "srv":
		var obj struct {
			Target string `json:"target"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode srv value: %w", err)
		}
		return strings.TrimSuffix(obj.Target, "."), nil
	case "ptr":
		var obj struct {
			Domain string `json:"domain"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode ptr value: %w", err)
		}
		return strings.TrimSuffix(obj.Domain, "."), nil
	case "caa":
		var obj struct {
			Tag   string `json:"tag"`
			Value string `json:"value"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("decode caa value: %w", err)
		}
		return strings.TrimSpace(obj.Tag + " " + obj.Value), nil
	default:
		if v, err := parseAAAAValue(raw); err == nil && v != "" {
			return v, nil
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s, nil
		}
		return "", fmt.Errorf("unsupported arvan value for type %s", recordType)
	}
}

// parseAAAAValue 解析 A/AAAA 的 value：规范为 [{ip}]，并兼容历史单对象 {"ip":...}。
// 多 IP 时返回第一个地址，完整列表见 parseAAAAValues。
func parseAAAAValue(raw json.RawMessage) (string, error) {
	ips, err := parseAAAAValues(raw)
	if err != nil {
		return "", err
	}
	if len(ips) == 0 {
		return "", nil
	}
	return ips[0], nil
}

// parseAAAAValues 展开 A/AAAA value 数组中的全部 IP。
func parseAAAAValues(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var arr []recordValue
	if err := json.Unmarshal(raw, &arr); err == nil {
		out := make([]string, 0, len(arr))
		for _, v := range arr {
			if v.IP != "" {
				out = append(out, v.IP)
			}
		}
		return out, nil
	}
	var obj recordValue
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode aaaa value: %w", err)
	}
	if obj.IP == "" {
		return nil, nil
	}
	return []string{obj.IP}, nil
}

// splitRecordID 拆分 GetRecords 生成的复合 ID（apiID|value）。
func splitRecordID(id string) (apiID, value string, composite bool) {
	apiID, value, composite = strings.CutLast(id, "|")
	if !composite {
		return id, "", false
	}
	return apiID, value, true
}

// isAddrType 判断是否为 A/AAAA（大小写不敏感）。
func isAddrType(recordType string) bool {
	switch strings.ToLower(recordType) {
	case "a", "aaaa":
		return true
	default:
		return false
	}
}

// marshalRecord 构造创建/更新请求体；sub 为 "@" 时 name 保持 "@"；type 统一小写。
func marshalRecord(record ddns.RecordInfo, sub string) ([]byte, error) {
	body, err := json.Marshal(recordBody{
		Type:  strings.ToLower(record.Type),
		Name:  sub,
		Value: []recordValue{{IP: record.Value}},
		TTL:   normalizeTTL(record.TTL),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal record: %w", err)
	}
	return body, nil
}

// normalizeTTL 将 TTL 向上取整到 Arvan 允许的取值；超过最大值时取最大值。
func normalizeTTL(ttl int) int {
	ttl = ddns.RecordTTL(ttl)
	for _, v := range allowedTTLs {
		if ttl <= v {
			return v
		}
	}
	return allowedTTLs[len(allowedTTLs)-1]
}

// recordsPath 返回域名 dns-records 集合路径（相对 baseURL）。
func recordsPath(domain string) string {
	return "/" + url.PathEscape(domain) + "/dns-records"
}

// recordPath 返回单条记录路径（相对 baseURL）。
func recordPath(domain, id string) string {
	return recordsPath(domain) + "/" + url.PathEscape(id)
}

// doRequest 执行带 Authorization 的 JSON 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	reqURL := c.baseURL + path
	if len(query) > 0 {
		reqURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", c.authorization)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("arvan api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("arvan api error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(respBody)))
	}
	return respBody, nil
}
