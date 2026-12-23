// Package dnspod 实现 DNSPod 旧版（dnsapi.cn）form API 的 ddns.DNSProvider。
//
// 与 tencent 包（腾讯云 DNSPod API v3 / TC3）不同：本包使用 login_token 调用经典接口。
//
// 构造：NewClient(loginToken)，token 格式为 "ID,Token"。
package dnspod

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

const (
	defaultBaseURL = "https://dnsapi.cn"
)

// Client DNSPod 旧版 API 客户端。
type Client struct {
	loginToken string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DNSPod 客户端。
// loginToken 格式为 "ID,Token"。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(loginToken string, options ...Option) *Client {
	c := &Client{
		loginToken: loginToken,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(10 * time.Second),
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

// dnspodStatus 为 API 响应中的 status 字段。
type dnspodStatus struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// dnspodRecord 为 DNSPod 列表接口返回的单条记录。
// 经典 API 的 id 为字符串（文档示例 "13608148"），json.Number 同时兼容数字形态。
type dnspodRecord struct {
	ID      json.Number `json:"id"`
	Name    string      `json:"name"`
	Type    string      `json:"type"`
	Value   string      `json:"value"`
	TTL     string      `json:"ttl"`
	Enabled string      `json:"enabled"`
}

// recordListResponse 为 Record.List 响应。
type recordListResponse struct {
	Status  dnspodStatus   `json:"status"`
	Records []dnspodRecord `json:"records"`
}

// recordResponse 为单条记录写操作响应。
type recordResponse struct {
	Status dnspodStatus `json:"status"`
	Record struct {
		ID json.Number `json:"id"`
	} `json:"record"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := domainutil.SplitDomain(record.Name, record.Zone)

	params := url.Values{}
	params.Set("login_token", c.loginToken)
	params.Set("format", "json")
	params.Set("domain", domain)
	params.Set("sub_domain", subDomain)
	params.Set("record_type", record.Type)
	params.Set("record_line", "默认")
	params.Set("value", record.Value)
	params.Set("ttl", strconv.Itoa(ddns.RecordTTL(record.TTL)))

	url := c.baseURL + "/Record.Create"
	slog.Debug("adding DNSPod record", "module", "dnspod", "domain", domain, "subdomain", subDomain, "type", record.Type)

	var resp recordResponse
	if err := c.post(ctx, url, params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}

	slog.Info("DNSPod record added successfully", "module", "dnspod", "domain", domain, "subdomain", subDomain, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, subDomain := domainutil.SplitDomain(record.Name, record.Zone)

	params := url.Values{}
	params.Set("login_token", c.loginToken)
	params.Set("format", "json")
	params.Set("domain", domain)
	params.Set("record_id", record.ID)
	params.Set("sub_domain", subDomain)
	params.Set("record_type", record.Type)
	params.Set("record_line", "默认")
	params.Set("value", record.Value)
	params.Set("ttl", strconv.Itoa(ddns.RecordTTL(record.TTL)))

	url := c.baseURL + "/Record.Modify"
	slog.Debug("modifying DNSPod record", "module", "dnspod", "domain", domain, "record_id", record.ID)

	var resp recordResponse
	if err := c.post(ctx, url, params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}

	slog.Info("DNSPod record modified successfully", "module", "dnspod", "domain", domain, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, _ := domainutil.SplitDomain(record.Name, record.Zone)

	params := url.Values{}
	params.Set("login_token", c.loginToken)
	params.Set("format", "json")
	params.Set("domain", domain)
	params.Set("record_id", record.ID)

	url := c.baseURL + "/Record.Remove"
	slog.Debug("deleting DNSPod record", "module", "dnspod", "domain", domain, "record_id", record.ID)

	var resp recordResponse
	if err := c.post(ctx, url, params, &resp); err != nil {
		return err
	}
	if resp.Status.Code != "1" {
		return fmt.Errorf("dnspod api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
	}

	slog.Info("DNSPod record deleted successfully", "module", "dnspod", "domain", domain, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录。
// fulldomain 已是配置根域，整段作为 domain；不传 sub_domain，列出该域下指定类型的全部记录。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	domain := strings.ToLower(strings.TrimSuffix(fulldomain, "."))

	params := url.Values{}
	params.Set("login_token", c.loginToken)
	params.Set("format", "json")
	params.Set("error_on_empty", "no")
	params.Set("domain", domain)
	if recordType != "" {
		params.Set("record_type", recordType)
	}

	url := c.baseURL + "/Record.List"
	slog.Debug("querying DNSPod records", "module", "dnspod", "domain", domain, "type", recordType)

	const pageSize = 100
	const maxPages = 1000
	var all []dnspodRecord
	for page := range maxPages {
		pageParams := params.Clone()
		pageParams.Set("offset", strconv.Itoa(page*pageSize))
		pageParams.Set("length", strconv.Itoa(pageSize))
		var resp recordListResponse
		if err := c.post(ctx, url, pageParams, &resp); err != nil {
			return nil, err
		}
		// code 10：没有记录（error_on_empty 默认 yes）；视为空列表
		if resp.Status.Code == "10" {
			break
		}
		if resp.Status.Code != "1" {
			return nil, fmt.Errorf("dnspod api error: %s (code: %s)", resp.Status.Message, resp.Status.Code)
		}
		all = append(all, resp.Records...)
		if len(resp.Records) < pageSize {
			break
		}
		if page == maxPages-1 {
			return nil, fmt.Errorf("dnspod: records pagination exceeded maxPages=%d", maxPages)
		}
	}

	result := make([]ddns.RecordInfo, 0, len(all))
	for _, r := range all {
		ttl, _ := strconv.Atoi(r.TTL)

		// 拼完整 FQDN，确保后续 DeleteRecord 能正确拆根域名
		recordName := domain
		if r.Name != "@" && r.Name != "" {
			recordName = r.Name + "." + domain
		}
		result = append(result, ddns.RecordInfo{
			ID:    r.ID.String(),
			Name:  recordName,
			Zone:  domain,
			Type:  r.Type,
			Value: r.Value,
			TTL:   ttl,
		})
	}
	return result, nil
}

// post 以 form-urlencoded 发起 POST 并解码 JSON；会剥离响应 BOM。
func (c *Client) post(ctx context.Context, reqURL string, params url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, strings.NewReader(params.Encode()))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "ddns6/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("dnspod api request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dnspod api error: status %d, body: %s", resp.StatusCode, string(body))
	}

	clean := body
	if len(clean) >= 3 && clean[0] == 0xEF && clean[1] == 0xBB && clean[2] == 0xBF {
		clean = clean[3:]
	}

	if err := json.Unmarshal(clean, result); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}
	return nil
}
