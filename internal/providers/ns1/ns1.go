// Package ns1 实现 NS1（nsone.net）的 ddns.DNSProvider。
//
// 认证使用请求头 X-NSONE-Key。
//
// 记录以 RRset（zone + 主机名 + 类型）管理，无独立记录 ID：
// PUT 创建、Modify/Delete 对 answers 做读改写后 POST、仅当 answers 清空时 DELETE 整个 RRset。
// GetRecords 将每个 answer 展开为一条 RecordInfo，ID 编码为 "主机名|值"。
//
// zone 经 GET /zones/{zone} 按 ZoneCandidates 探测。
//
// 构造：NewClient(apiKey, opts…)。
package ns1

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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/internal/providerkit"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 NS1 REST API 基址。
const defaultBaseURL = "https://api.nsone.net/v1"

// Client NS1 DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 串行化写路径读改写，避免并发覆盖兄弟 answer
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 NS1 客户端。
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

// zoneData 为 GET /zones/{zone} 的响应（含 zone 内全部 RRset 摘要）。
type zoneData struct {
	Zone    string `json:"zone"`
	Records []struct {
		Domain       string   `json:"domain"`
		Type         string   `json:"type"`
		TTL          int      `json:"ttl"`
		ShortAnswers []string `json:"short_answers"`
	} `json:"records"`
}

// rrsetData 为 GET /zones/{zone}/{domain}/{type} 的响应。
// answers 保留为通用 map，回写剩余 answer 时不丢失 meta 等字段。
type rrsetData struct {
	TTL     int              `json:"ttl"`
	Answers []map[string]any `json:"answers"`
}

// httpStatusError 表示 NS1 API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("ns1 api error: status %d, body: %s", e.status, e.body)
}

// isNotFound 判断错误是否为 HTTP 404。
func isNotFound(err error) bool {
	he, ok := errors.AsType[*httpStatusError](err)
	return ok && he.status == http.StatusNotFound
}

// AddRecord 创建 RRset（PUT）。RRset 已存在时 NS1 会返回错误。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, fqdn, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	payload := buildPayload(zone, fqdn, record.Type, record.TTL, []map[string]any{answerOf(record.Value)})
	slog.Debug("adding NS1 record", "module", "ns1", "zone", zone, "domain", fqdn, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPut, rrsetPath(zone, fqdn, record.Type), payload); err != nil {
		return err
	}
	slog.Info("NS1 record added", "module", "ns1", "domain", fqdn, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 读改写 RRset：将匹配 ValueFromID() 的 answer 替换为新值并保留兄弟 answer；
// 无匹配时，空集用单条新值，否则追加新值。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, fqdn, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	path := rrsetPath(zone, fqdn, record.Type)
	rr, err := c.getRRSet(ctx, path)
	if err != nil {
		return err
	}
	answers := replaceAnswers(rr.Answers, record.ValueFromID(), record.Value)
	payload := buildPayload(zone, fqdn, record.Type, record.TTL, answers)
	slog.Debug("modifying NS1 record", "module", "ns1", "zone", zone, "domain", fqdn, "type", record.Type)
	if _, err := c.doRequest(ctx, http.MethodPost, path, payload); err != nil {
		return err
	}
	slog.Info("NS1 record modified", "module", "ns1", "domain", fqdn, "type", record.Type, "ipv6", record.Value)
	return nil
}

// DeleteRecord 从 RRset 中移除旧值（取自 ID 或 Value）；移除后为空则删除整个 RRset，
// 否则回写剩余 answers。RRset 不存在视为已删除。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, fqdn, err := c.resolve(ctx, record.Name, record.Zone)
	if err != nil {
		return err
	}
	path := rrsetPath(zone, fqdn, record.Type)

	oldValue := record.ValueFromID()
	if oldValue == "" {
		return fmt.Errorf("ns1 delete requires record ID or value")
	}
	remaining, err := c.remainingAnswers(ctx, path, oldValue)
	if err != nil {
		return err
	}

	if len(remaining.Answers) == 0 {
		slog.Debug("deleting NS1 RRset", "module", "ns1", "zone", zone, "domain", fqdn, "type", record.Type)
		if _, err := c.doRequest(ctx, http.MethodDelete, path, nil); err != nil && !isNotFound(err) {
			return err
		}
	} else {
		payload := buildPayload(zone, fqdn, record.Type, remaining.TTL, remaining.Answers)
		if _, err := c.doRequest(ctx, http.MethodPost, path, payload); err != nil {
			return err
		}
	}
	slog.Info("NS1 record deleted", "module", "ns1", "domain", fqdn, "type", record.Type)
	return nil
}

// getRRSet 读取 RRset；不存在时返回空 answers。
func (c *Client) getRRSet(ctx context.Context, path string) (rrsetData, error) {
	var rr rrsetData
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		if isNotFound(err) {
			return rr, nil
		}
		return rr, err
	}
	if err := json.Unmarshal(body, &rr); err != nil {
		return rr, fmt.Errorf("failed to decode ns1 rrset: %w", err)
	}
	return rr, nil
}

// remainingAnswers 读取 RRset 并返回去掉 oldValue 后剩余的 answers。
// RRset 不存在时返回空 answers；oldValue 为空视为调用错误，避免误删整个 RRset。
func (c *Client) remainingAnswers(ctx context.Context, path, oldValue string) (rrsetData, error) {
	rr, err := c.getRRSet(ctx, path)
	if err != nil {
		return rr, err
	}
	if oldValue == "" {
		return rr, fmt.Errorf("ns1 remainingAnswers requires oldValue")
	}
	kept := rr.Answers[:0]
	for _, a := range rr.Answers {
		if !answerHasValue(a, oldValue) {
			kept = append(kept, a)
		}
	}
	rr.Answers = kept
	return rr, nil
}

// replaceAnswers 将匹配 oldValue 的 answer 替换为 newValue（保留 meta 等字段与兄弟项）；
// 无匹配时：空集返回单条新值，否则追加新值。已含 newValue 时不重复追加。
func replaceAnswers(answers []map[string]any, oldValue, newValue string) []map[string]any {
	if oldValue != "" {
		out := make([]map[string]any, 0, len(answers)+1)
		replaced := false
		for _, a := range answers {
			if !replaced && answerHasValue(a, oldValue) {
				a["answer"] = []string{newValue}
				out = append(out, a)
				replaced = true
				continue
			}
			if answerHasValue(a, newValue) {
				continue
			}
			out = append(out, a)
		}
		if replaced {
			return out
		}
	}
	if len(answers) == 0 {
		return []map[string]any{answerOf(newValue)}
	}
	for _, a := range answers {
		if answerHasValue(a, newValue) {
			return answers
		}
	}
	return append(slices.Clone(answers), answerOf(newValue))
}

// GetRecords 查询 fulldomain 所在 zone 下指定类型的记录（每个 answer 一条）；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zd, err := c.findZone(ctx, fulldomain)
	if err != nil {
		return nil, err
	}
	zoneName := strings.TrimSuffix(strings.ToLower(zd.Zone), ".")

	result := make([]ddns.RecordInfo, 0, len(zd.Records))
	for _, r := range zd.Records {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		name := strings.TrimSuffix(strings.ToLower(r.Domain), ".")
		for _, ans := range r.ShortAnswers {
			result = append(result, ddns.RecordInfo{
				ID:    name + "|" + ans, // NS1 无记录 ID，用 域名|值 携带旧值供 Delete 使用
				Name:  name,
				Zone:  zoneName,
				Type:  r.Type,
				Value: ans,
				TTL:   r.TTL,
			})
		}
	}
	return result, nil
}

// resolve 解析 zone 与完整域名。zoneHint 非空时直接信任；为空则探测 zone。
func (c *Client) resolve(ctx context.Context, name, zoneHint string) (zone, fqdn string, err error) {
	if zoneHint == "" {
		zd, err := c.findZone(ctx, name)
		if err != nil {
			return "", "", err
		}
		zoneHint = zd.Zone
	}
	zone, sub := domainutil.SplitDomain(name, zoneHint)
	fqdn = zone
	if sub != "@" {
		fqdn = sub + "." + zone
	}
	return zone, fqdn, nil
}

// findZone 按 ZoneCandidates 从长到短探测 fulldomain 所属 zone（404 继续，其他错误立即返回）。
func (c *Client) findZone(ctx context.Context, fulldomain string) (*zoneData, error) {
	fulldomain = strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	for _, candidate := range domainutil.ZoneCandidates(fulldomain) {
		zd, err := c.getZone(ctx, candidate)
		if err != nil {
			if isNotFound(err) {
				continue
			}
			return nil, err
		}
		zd.Zone = cmp.Or(zd.Zone, candidate)
		return zd, nil
	}
	return nil, fmt.Errorf("ns1 zone not found for %s", fulldomain)
}

// rrsetPath 构造 RRset 资源路径 /zones/{zone}/{domain}/{type}。
func rrsetPath(zone, fqdn, recordType string) string {
	return fmt.Sprintf("/zones/%s/%s/%s", url.PathEscape(zone), url.PathEscape(fqdn), url.PathEscape(recordType))
}

// answerOf 构造单值 answer（A / AAAA 的 answer 为单元素数组）。
func answerOf(value string) map[string]any {
	return map[string]any{"answer": []string{value}}
}

// answerHasValue 判断 answer 的值列表是否包含 value（不区分大小写，兼容 IPv6 十六进制大小写）。
func answerHasValue(a map[string]any, value string) bool {
	vals, _ := a["answer"].([]any)
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.EqualFold(s, value) {
			return true
		}
	}
	return false
}

// buildPayload 构造 RRset 创建 / 更新请求体。
func buildPayload(zone, fqdn, recordType string, ttl int, answers []map[string]any) []byte {
	// map 与基础类型序列化不会失败
	b, _ := json.Marshal(map[string]any{
		"zone":    zone,
		"domain":  fqdn,
		"type":    recordType,
		"ttl":     ddns.RecordTTL(ttl),
		"answers": answers,
	})
	return b
}

// getZone 拉取 zone 及其记录，跟随 Link rel=next（NS1 约每 2500 条分页）。
func (c *Client) getZone(ctx context.Context, candidate string) (*zoneData, error) {
	reqURL := c.baseURL + "/zones/" + url.PathEscape(candidate)
	var all zoneData
	const maxPages = 1000
	for page := 1; page <= maxPages; page++ {
		body, hdr, err := c.doRequestURL(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, err
		}
		var zd zoneData
		if err := json.Unmarshal(body, &zd); err != nil {
			return nil, fmt.Errorf("failed to decode ns1 zone: %w", err)
		}
		if page == 1 {
			all = zd
		} else {
			all.Records = append(all.Records, zd.Records...)
		}
		next := providerkit.LinkRel(hdr, "next")
		if next == "" {
			return &all, nil
		}
		abs, err := sameHostURL(c.baseURL, reqURL, next)
		if err != nil {
			return nil, err
		}
		reqURL = abs
	}
	return nil, fmt.Errorf("ns1: zone pagination exceeded maxPages=%d", maxPages)
}

// sameHostURL 将 next 解析为绝对 URL，并要求与 API 基址同主机，避免跟随外链。
func sameHostURL(baseURL, current, next string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("ns1 base url: %w", err)
	}
	cur, err := url.Parse(current)
	if err != nil {
		return "", fmt.Errorf("ns1 current url: %w", err)
	}
	ref, err := url.Parse(next)
	if err != nil {
		return "", fmt.Errorf("ns1 next link: %w", err)
	}
	abs := cur.ResolveReference(ref)
	if !strings.EqualFold(abs.Host, base.Host) {
		return "", fmt.Errorf("ns1 pagination next host %q differs from api host %q", abs.Host, base.Host)
	}
	return abs.String(), nil
}

// doRequest 执行带 X-NSONE-Key 认证的 HTTP 请求，检查 2xx 并返回响应体。
func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	respBody, _, err := c.doRequestURL(ctx, method, c.baseURL+path, body)
	return respBody, err
}

// doRequestURL 对绝对 URL 发请求并返回响应体与响应头。
func (c *Client) doRequestURL(ctx context.Context, method, reqURL string, body []byte) ([]byte, http.Header, error) {
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, reqURL, nil)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("X-NSONE-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("ns1 api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read ns1 response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, &httpStatusError{status: resp.StatusCode, body: string(respBody)}
	}
	return respBody, resp.Header, nil
}
