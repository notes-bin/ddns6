// Package aws 实现 Amazon Route 53 的 ddns.DNSProvider。
//
// 使用 AWS SigV4 签名调用 Route 53 API；zone 按 Hosted Zone 解析。
//
// 构造：NewClient(accessKeyID, secretAccessKey, opts…)。可选 session token（STS）。
package aws

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultHost 为 Route 53 全球 API 主机名。
const defaultHost = "route53.amazonaws.com"

// Client Route 53 API 客户端。
type Client struct {
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
	host            string
	scheme          string
	httpClient      *http.Client
	mu              sync.Mutex // 串行化 RRset 读改写
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Route 53 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(accessKeyID, secretAccessKey string, options ...Option) *Client {
	c := &Client{
		accessKeyID:     accessKeyID,
		secretAccessKey: secretAccessKey,
		host:            defaultHost,
		scheme:          "https",
		httpClient:      httputil.NewHTTPClient(30 * time.Second),
	}
	for _, opt := range options {
		opt(c)
	}
	return c
}

// WithSessionToken 设置临时会话 Token（STS/IAM Role）。
func WithSessionToken(token string) Option {
	return func(c *Client) {
		c.sessionToken = token
	}
}

// WithHost 设置 API 主机（测试用）。
func WithHost(host string) Option {
	return func(c *Client) {
		c.host = host
	}
}

// WithScheme 设置 URL scheme（测试用，默认 https）。
func WithScheme(scheme string) Option {
	return func(c *Client) {
		c.scheme = scheme
	}
}

// WithHTTPClient 设置自定义 HTTP 客户端。
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// hostedZone 表示 Route 53 Hosted Zone。
type hostedZone struct {
	ID   string `xml:"Id"`
	Name string `xml:"Name"`
}

// listHostedZonesResponse 为 ListHostedZones API 响应。
type listHostedZonesResponse struct {
	Zones       []hostedZone `xml:"HostedZones>HostedZone"`
	IsTruncated bool         `xml:"IsTruncated"`
	NextMarker  string       `xml:"NextMarker"`
}

// resourceRecord 表示单条 ResourceRecord 值。
type resourceRecord struct {
	Value string `xml:"Value"`
}

// resourceRecordSet 表示 ResourceRecordSet。
type resourceRecordSet struct {
	Name            string           `xml:"Name"`
	Type            string           `xml:"Type"`
	TTL             int64            `xml:"TTL"`
	ResourceRecords []resourceRecord `xml:"ResourceRecords>ResourceRecord"`
}

// listRRSetsResponse 为 ListResourceRecordSets API 响应。
type listRRSetsResponse struct {
	Sets                 []resourceRecordSet `xml:"ResourceRecordSets>ResourceRecordSet"`
	IsTruncated          bool                `xml:"IsTruncated"`
	NextRecordName       string              `xml:"NextRecordName"`
	NextRecordType       string              `xml:"NextRecordType"`
	NextRecordIdentifier string              `xml:"NextRecordIdentifier"`
}

// AddRecord 添加 DNS 记录（读改写 UPSERT，保留同名兄弟值）。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutateRRSet(ctx, info, "add")
}

// ModifyRecord 修改 DNS 记录（读改写 UPSERT，按旧值替换）。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutateRRSet(ctx, info, "replace")
}

// DeleteRecord 删除 DNS 记录（去掉目标值；空集才 DELETE 整个 RRSet）。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutateRRSet(ctx, info, "delete")
}

// GetRecords 查询 DNS 记录（分页列出 Hosted Zone 下指定类型的全部 RRSet）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneID, zoneName, _, err := c.resolveRecord(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	// ListResourceRecordSets 禁止只传 type 不传 name；列出全量后在客户端按类型过滤。
	sets, err := c.listRRSets(ctx, zoneID, "", "")
	if err != nil {
		if isNotFound(err) {
			return nil, err
		}
		return nil, err
	}
	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, set := range sets {
		if recordType != "" && !strings.EqualFold(set.Type, recordType) {
			continue
		}
		for _, rec := range set.ResourceRecords {
			displayName := strings.TrimSuffix(set.Name, ".")
			result = append(result, ddns.RecordInfo{
				ID:    set.Name + "|" + set.Type + "|" + rec.Value,
				Name:  displayName,
				Zone:  strings.TrimSuffix(zoneName, "."),
				Type:  set.Type,
				Value: rec.Value,
				TTL:   int(set.TTL),
			})
		}
	}
	return result, nil
}

// listRRSets 分页列出 RRSet；name/type 可为空表示不过滤。
func (c *Client) listRRSets(ctx context.Context, zoneID, name, recordType string) ([]resourceRecordSet, error) {
	var all []resourceRecordSet
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	if recordType != "" {
		q.Set("type", recordType)
	}
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		body, err := c.doRequest(ctx, http.MethodGet, "/2013-04-01"+zoneID+"/rrset", q, nil)
		if err != nil {
			return nil, err
		}
		var resp listRRSetsResponse
		if err := xml.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode route53 rrsets: %w", err)
		}
		all = append(all, resp.Sets...)
		if !resp.IsTruncated {
			return all, nil
		}
		if resp.NextRecordName == "" {
			return nil, fmt.Errorf("route53 rrset pagination truncated without next name")
		}
		q.Set("name", resp.NextRecordName)
		if resp.NextRecordType != "" {
			q.Set("type", resp.NextRecordType)
		}
		if resp.NextRecordIdentifier != "" {
			q.Set("identifier", resp.NextRecordIdentifier)
		} else {
			q.Del("identifier")
		}
	}
	return nil, fmt.Errorf("route53: rrset pagination exceeded maxPages=%d", maxPages)
}

// mutateRRSet 对 name+type 的 RRSet 做读改写，避免 UPSERT/DELETE 抹掉兄弟值。
func (c *Client) mutateRRSet(ctx context.Context, info ddns.RecordInfo, action string) error {
	zoneID, _, rrName, err := c.resolveRecord(ctx, info.Name, info.Zone)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	sets, err := c.listRRSets(ctx, zoneID, rrName, info.Type)
	if err != nil && !isNotFound(err) {
		return err
	}
	var existing resourceRecordSet
	found := false
	for _, set := range sets {
		if strings.EqualFold(strings.TrimSuffix(set.Name, "."), strings.TrimSuffix(rrName, ".")) && strings.EqualFold(set.Type, info.Type) {
			existing = set
			found = true
			break
		}
	}

	ttl := ddns.RecordTTL(info.TTL)
	oldValue := info.ValueFromID()
	var values []string
	switch action {
	case "add":
		if found {
			values = append([]string{}, resourceValues(existing)...)
		}
		if !containsValue(values, info.Value) {
			values = append(values, info.Value)
		}
	case "replace":
		if !found {
			return fmt.Errorf("route53 rrset not found for %s %s", rrName, info.Type)
		}
		values = replaceValue(resourceValues(existing), oldValue, info.Value)
	case "delete":
		if !found {
			return nil
		}
		values = removeValue(resourceValues(existing), cmpOr(oldValue, info.Value))
		if len(values) == 0 {
			return c.change(ctx, zoneID, "DELETE", rrName, info.Type, int(existing.TTL), resourceValues(existing))
		}
		ttl = int(existing.TTL)
	default:
		return fmt.Errorf("unknown rrset action: %s", action)
	}
	return c.change(ctx, zoneID, "UPSERT", rrName, info.Type, ttl, values)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func resourceValues(set resourceRecordSet) []string {
	out := make([]string, 0, len(set.ResourceRecords))
	for _, rec := range set.ResourceRecords {
		out = append(out, rec.Value)
	}
	return out
}

func containsValue(values []string, want string) bool {
	return slices.Contains(values, want)
}

func replaceValue(values []string, oldValue, newValue string) []string {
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

func removeValue(values []string, oldValue string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == oldValue {
			continue
		}
		out = append(out, v)
	}
	return out
}

// change 提交 ChangeResourceRecordSets 变更（values 为完整 RRSet）。
func (c *Client) change(ctx context.Context, zoneID, action, rrName, recordType string, ttl int, values []string) error {
	var recs strings.Builder
	for _, v := range values {
		recs.WriteString("<ResourceRecord><Value>")
		recs.WriteString(xmlEscape(v))
		recs.WriteString("</Value></ResourceRecord>")
	}
	xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<ChangeResourceRecordSetsRequest xmlns="https://route53.amazonaws.com/doc/2013-04-01/">
  <ChangeBatch><Changes><Change><Action>%s</Action>
    <ResourceRecordSet>
      <Name>%s</Name><Type>%s</Type><TTL>%d</TTL>
      <ResourceRecords>%s</ResourceRecords>
    </ResourceRecordSet>
  </Change></Changes></ChangeBatch>
</ChangeResourceRecordSetsRequest>`,
		xmlEscape(action), xmlEscape(rrName), xmlEscape(recordType), ttl, recs.String())

	_, err := c.doRequest(ctx, http.MethodPost, "/2013-04-01"+zoneID+"/rrset/", nil, []byte(xmlBody))
	return err
}

// resolveRecord 解析 Hosted Zone 与 ResourceRecord 名称。
// 无 zoneHint 时按 domainutil.ZoneCandidates 从长到短探测 Hosted Zone。
func (c *Client) resolveRecord(ctx context.Context, fulldomain, zoneHint string) (zoneID, zoneName, rrName string, err error) {
	candidates := domainutil.ZoneCandidates(fulldomain)
	if zoneHint != "" {
		candidates = []string{strings.ToLower(strings.TrimSuffix(zoneHint, "."))}
	}
	for _, zone := range candidates {
		id, name, err := c.findHostedZone(ctx, zone)
		if err != nil {
			return "", "", "", err
		}
		if id == "" {
			continue
		}
		_, sub := domainutil.SplitDomain(fulldomain, zone)
		rr := zone + "."
		if sub != "" && sub != "@" {
			rr = sub + "." + zone + "."
		}
		return id, name, rr, nil
	}
	return "", "", "", fmt.Errorf("route53 hosted zone not found for %s", fulldomain)
}

// findHostedZone 按域名查找 Hosted Zone（跟随 Marker 翻页）。
func (c *Client) findHostedZone(ctx context.Context, zone string) (id, name string, err error) {
	want := zone + "."
	q := url.Values{}
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		body, err := c.doRequest(ctx, http.MethodGet, "/2013-04-01/hostedzone", q, nil)
		if err != nil {
			return "", "", err
		}
		var resp listHostedZonesResponse
		if err := xml.Unmarshal(body, &resp); err != nil {
			return "", "", fmt.Errorf("failed to decode hosted zones: %w", err)
		}
		for _, z := range resp.Zones {
			if strings.EqualFold(z.Name, want) {
				return z.ID, z.Name, nil
			}
		}
		if !resp.IsTruncated {
			return "", "", nil
		}
		if resp.NextMarker == "" {
			return "", "", fmt.Errorf("route53 hosted zone pagination truncated without marker")
		}
		q.Set("marker", resp.NextMarker)
	}
	return "", "", fmt.Errorf("route53: hosted zone pagination exceeded maxPages=%d", maxPages)
}

// doRequest 执行已签名的 Route 53 HTTP 请求。
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	endpoint := c.scheme + "://" + c.host + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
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
	if err := signRequest(req, c.accessKeyID, c.secretAccessKey, c.sessionToken, body); err != nil {
		return nil, err
	}
	slog.Debug("Route53 API request", "module", "aws", "method", method, "path", path)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("route53 api request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read route53 response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, nil
}

// httpStatusError 表示 Route 53 API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Route53 API error: status %d, body: %s", e.status, httputil.TruncateForLog(e.body))
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// xmlEscape 对 Route53 XML 请求体字段做转义，防止出站 XML 注入。
func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
