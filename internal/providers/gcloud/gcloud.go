// Package gcloud 实现 Google Cloud DNS 的 ddns.DNSProvider。
//
// 直接调用 REST API（不依赖 gcloud CLI）；需 GCP project 与 OAuth access token。
//
// 构造：NewClient(project, accessToken, opts…)。Zone 按 ZoneCandidates 探测。
package gcloud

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

// defaultBaseURL 为 Cloud DNS REST API v1 基址。
const defaultBaseURL = "https://dns.googleapis.com/dns/v1"

// Client Google Cloud DNS API 客户端。
type Client struct {
	project    string
	token      string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 串行化 RRset 读改写
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Google Cloud DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(project, accessToken string, options ...Option) *Client {
	c := &Client{
		project:    project,
		token:      accessToken,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(30 * time.Second),
	}
	for _, opt := range options {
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

// managedZone 表示 Google Cloud DNS 托管区域。
type managedZone struct {
	Name    string `json:"name"`
	DNSName string `json:"dnsName"`
}

// zoneList 为托管区域列表响应。
type zoneList struct {
	ManagedZones  []managedZone `json:"managedZones"`
	NextPageToken string        `json:"nextPageToken"`
}

// rrSet 表示 Resource Record Set。
type rrSet struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int64    `json:"ttl"`
	Rrdatas []string `json:"rrdatas"`
}

// changeRequest 为 Changes API 请求体。
type changeRequest struct {
	Additions []rrSet `json:"additions,omitempty"`
	Deletions []rrSet `json:"deletions,omitempty"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "add")
}

// ModifyRecord 修改 DNS 记录（单次 Change：deletions + additions）。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "replace")
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.mutate(ctx, info, "delete")
}

// GetRecords 查询 DNS 记录（分页列出 managed zone 下指定类型的全部 rrset）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone, _, zoneDNS, err := c.resolve(ctx, fulldomain, "")
	if err != nil {
		return nil, err
	}
	// list 的 type 必须与 name 成对出现；整区列举时省略 type，再在客户端过滤。
	// 空 recordType 表示列出全部类型。
	sets, err := c.listRRSets(ctx, zone, "", "")
	if err != nil {
		return nil, err
	}
	result := make([]ddns.RecordInfo, 0, len(sets))
	for _, set := range sets {
		if recordType != "" && !strings.EqualFold(set.Type, recordType) {
			continue
		}
		for _, v := range set.Rrdatas {
			result = append(result, ddns.RecordInfo{
				ID:    set.Name + "|" + set.Type + "|" + v,
				Name:  strings.TrimSuffix(set.Name, "."),
				Zone:  strings.TrimSuffix(zoneDNS, "."),
				Type:  set.Type,
				Value: v,
				TTL:   int(set.TTL),
			})
		}
	}
	return result, nil
}

// listRRSets 跟随 nextPageToken 拉全 rrset。
func (c *Client) listRRSets(ctx context.Context, zone, name, recordType string) ([]rrSet, error) {
	path := fmt.Sprintf("/projects/%s/managedZones/%s/rrsets", url.PathEscape(c.project), url.PathEscape(zone))
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
		// 官方要求 type 必须与 name 同时出现
		if recordType != "" {
			q.Set("type", recordType)
		}
	}
	var all []rrSet
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		body, err := c.doRequest(ctx, http.MethodGet, path, q, nil)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Rrsets        []rrSet `json:"rrsets"`
			NextPageToken string  `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode cloud dns rrsets: %w", err)
		}
		all = append(all, resp.Rrsets...)
		if resp.NextPageToken == "" {
			return all, nil
		}
		q.Set("pageToken", resp.NextPageToken)
	}
	return nil, fmt.Errorf("gcloud: rrset pagination exceeded maxPages=%d", maxPages)
}

// mutate 对 Cloud DNS RRset 做读改写。
func (c *Client) mutate(ctx context.Context, info ddns.RecordInfo, action string) error {
	zone, rrName, _, err := c.resolve(ctx, info.Name, info.Zone)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	sets, err := c.listRRSets(ctx, zone, rrName, info.Type)
	if err != nil && !isNotFound(err) {
		return err
	}
	var existing rrSet
	found := false
	for _, set := range sets {
		if strings.EqualFold(strings.TrimSuffix(set.Name, "."), strings.TrimSuffix(rrName, ".")) && strings.EqualFold(set.Type, info.Type) {
			existing = set
			found = true
			break
		}
	}

	ttl := int64(ddns.RecordTTL(info.TTL))
	oldValue := info.ValueFromID()
	var values []string
	switch action {
	case "add":
		if found {
			values = append([]string{}, existing.Rrdatas...)
			ttl = existing.TTL
		}
		if !containsStr(values, info.Value) {
			values = append(values, info.Value)
		}
	case "replace":
		if !found {
			return fmt.Errorf("cloud dns rrset not found for %s %s", rrName, info.Type)
		}
		values = replaceStr(existing.Rrdatas, oldValue, info.Value)
	case "delete":
		if !found {
			return nil
		}
		values = removeStr(existing.Rrdatas, cmp.Or(oldValue, info.Value))
		ttl = existing.TTL
	default:
		return fmt.Errorf("unknown change action: %s", action)
	}

	chg := changeRequest{}
	if found {
		chg.Deletions = []rrSet{existing}
	}
	if len(values) > 0 {
		chg.Additions = []rrSet{{Name: rrName, Type: info.Type, TTL: ttl, Rrdatas: values}}
	}
	if len(chg.Deletions) == 0 && len(chg.Additions) == 0 {
		return nil
	}
	payload, err := json.Marshal(chg)
	if err != nil {
		return fmt.Errorf("failed to marshal change: %w", err)
	}
	path := fmt.Sprintf("/projects/%s/managedZones/%s/changes", url.PathEscape(c.project), url.PathEscape(zone))
	slog.Debug("applying Cloud DNS change", "module", "gcloud", "zone", zone, "action", action, "type", info.Type)
	_, err = c.doRequest(ctx, http.MethodPost, path, nil, payload)
	return err
}

func containsStr(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func replaceStr(values []string, oldValue, newValue string) []string {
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

func removeStr(values []string, oldValue string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == oldValue {
			continue
		}
		out = append(out, v)
	}
	return out
}

// resolve 解析托管区域名与 RR 名称。
// 无 zoneHint 时按 domainutil.ZoneCandidates 从长到短匹配 managedZones。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zoneName, rrName, zoneDNS string, err error) {
	zones, err := c.listManagedZones(ctx)
	if err != nil {
		return "", "", "", err
	}
	byDNS := make(map[string]managedZone, len(zones))
	for _, z := range zones {
		byDNS[strings.ToLower(strings.TrimSuffix(z.DNSName, "."))] = z
	}
	candidates := domainutil.ZoneCandidates(name)
	if zoneHint != "" {
		candidates = []string{strings.ToLower(strings.TrimSuffix(zoneHint, "."))}
	}
	for _, candidate := range candidates {
		z, ok := byDNS[candidate]
		if !ok {
			continue
		}
		_, sub := domainutil.SplitDomain(name, candidate)
		rr := candidate + "."
		if sub != "" && sub != "@" {
			rr = sub + "." + candidate + "."
		}
		return z.Name, rr, z.DNSName, nil
	}
	return "", "", "", fmt.Errorf("cloud dns managed zone not found for %s", name)
}

// listManagedZones 跟随 nextPageToken 拉全托管区域。
func (c *Client) listManagedZones(ctx context.Context) ([]managedZone, error) {
	path := fmt.Sprintf("/projects/%s/managedZones", url.PathEscape(c.project))
	q := url.Values{}
	var all []managedZone
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		body, err := c.doRequest(ctx, http.MethodGet, path, q, nil)
		if err != nil {
			return nil, err
		}
		var list zoneList
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("failed to decode managed zones: %w", err)
		}
		all = append(all, list.ManagedZones...)
		if list.NextPageToken == "" {
			return all, nil
		}
		q.Set("pageToken", list.NextPageToken)
	}
	return nil, fmt.Errorf("gcloud: managed zone pagination exceeded maxPages=%d", maxPages)
}

// doRequest 执行 Cloud DNS HTTP 请求。
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	endpoint := c.baseURL + path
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
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloud dns request failed: %w", err)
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

// httpStatusError 表示 Cloud DNS API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Cloud DNS API error: status %d, body: %s", e.status, httputil.TruncateForLog(e.body))
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}
