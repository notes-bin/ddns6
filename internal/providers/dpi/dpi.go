// Package dpi 实现 DNSPod.com 国际版 API 的 ddns.DNSProvider。
//
// 基址为 https://api.dnspod.com；login_token 格式为 "ID,Key"。
//
// 与 dnspod 包（dnsapi.cn 国内旧版）不同。
//
// 构造：NewClient(loginToken, opts…)。
package dpi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

// defaultBaseURL 为 DNSPod 国际版 API 基址。
const defaultBaseURL = "https://api.dnspod.com"

// Client DNSPod 国际版 API 客户端。
type Client struct {
	loginToken string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DNSPod 国际版客户端。
// loginToken 格式为 "ID,Key"（与 acme.sh DPI_Id,DPI_Key 相同）。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(loginToken string, options ...Option) *Client {
	c := &Client{
		loginToken: loginToken,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(15 * time.Second),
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

// apiStatus 为国际版 API 响应 status 字段。
type apiStatus struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// record 为列表接口返回的单条记录。
// 经典 API 的 id 为字符串，json.Number 同时兼容数字形态。
type record struct {
	ID    json.Number `json:"id"`
	Name  string      `json:"name"`
	Type  string      `json:"type"`
	Value string      `json:"value"`
	TTL   string      `json:"ttl"`
}

// recordListResponse 为 Record.List 响应。
type recordListResponse struct {
	Status  apiStatus `json:"status"`
	Records []record  `json:"records"`
}

// recordResponse 为写操作响应。
type recordResponse struct {
	Status apiStatus `json:"status"`
	Record struct {
		ID json.Number `json:"id"`
	} `json:"record"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	domain, sub := domainutil.SplitDomain(info.Name, info.Zone)
	params := url.Values{
		"login_token": {c.loginToken},
		"format":      {"json"},
		"domain":      {domain},
		"sub_domain":  {sub},
		"record_type": {info.Type},
		"record_line": {"default"},
		"value":       {info.Value},
		"ttl":         {strconv.Itoa(ddns.RecordTTL(info.TTL))},
	}
	slog.Debug("adding DNSPod intl record", "module", "dpi", "domain", domain, "sub", sub, "type", info.Type)
	var resp recordResponse
	if err := c.post(ctx, "/Record.Create", params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod intl api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}
	slog.Info("DNSPod intl record added", "module", "dpi", "domain", domain, "type", info.Type, "ipv6", info.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	domain, sub := domainutil.SplitDomain(info.Name, info.Zone)
	params := url.Values{
		"login_token": {c.loginToken},
		"format":      {"json"},
		"domain":      {domain},
		"record_id":   {info.ID},
		"sub_domain":  {sub},
		"record_type": {info.Type},
		"record_line": {"default"},
		"value":       {info.Value},
		"ttl":         {strconv.Itoa(ddns.RecordTTL(info.TTL))},
	}
	var resp recordResponse
	if err := c.post(ctx, "/Record.Modify", params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod intl api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	domain, _ := domainutil.SplitDomain(info.Name, info.Zone)
	params := url.Values{
		"login_token": {c.loginToken},
		"format":      {"json"},
		"domain":      {domain},
		"record_id":   {info.ID},
	}
	var resp recordResponse
	if err := c.post(ctx, "/Record.Remove", params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod intl api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}
	return nil
}

// GetRecords 查询 DNS 记录。
// fulldomain 已是配置根域，整段作为 domain；不传 sub_domain，列出该域下指定类型的全部记录。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))
	params := url.Values{
		"login_token":    {c.loginToken},
		"format":         {"json"},
		"error_on_empty": {"no"},
		"domain":         {domain},
	}
	if recordType != "" {
		params.Set("record_type", recordType)
	}
	const pageSize = 100
	const maxPages = 1000
	var all []record
	for page := range maxPages {
		pageParams := params.Clone()
		pageParams.Set("offset", strconv.Itoa(page*pageSize))
		pageParams.Set("length", strconv.Itoa(pageSize))
		var resp recordListResponse
		if err := c.post(ctx, "/Record.List", pageParams, &resp); err != nil {
			return nil, err
		}
		// code 10：Empty result；视为空列表
		if resp.Status.Code == "10" {
			break
		}
		if resp.Status.Code != "1" {
			return nil, fmt.Errorf("dnspod intl api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
		}
		all = append(all, resp.Records...)
		if len(resp.Records) < pageSize {
			break
		}
		if page == maxPages-1 {
			return nil, fmt.Errorf("dpi: records pagination exceeded maxPages=%d", maxPages)
		}
	}
	result := make([]ddns.RecordInfo, 0, len(all))
	for _, r := range all {
		ttl, _ := strconv.Atoi(r.TTL)
		name := domain
		if r.Name != "" && r.Name != "@" {
			name = r.Name + "." + domain
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID.String(),
			Name:  name,
			Zone:  domain,
			Type:  r.Type,
			Value: r.Value,
			TTL:   ttl,
		})
	}
	return result, nil
}

// post 以 form-urlencoded 发起 POST 并解码 JSON；会剥离响应 BOM。
func (c *Client) post(ctx context.Context, path string, params url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(params.Encode()))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "ddns6/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("dnspod intl api request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &httpStatusError{status: resp.StatusCode, body: string(body)}
	}
	if len(body) >= 3 && body[0] == 0xEF && body[1] == 0xBB && body[2] == 0xBF {
		body = body[3:]
	}
	if err := json.Unmarshal(body, result); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}
	return nil
}

// httpStatusError 表示 DNSPod 国际版 API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

// Error 返回含状态码与响应正文的错误描述。
func (e *httpStatusError) Error() string {
	return fmt.Sprintf("DNSPod intl API error: status %d, body: %s", e.status, e.body)
}
