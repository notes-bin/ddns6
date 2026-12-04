// Package dnsexit 实现 DNSExit 公共 DNS 更新 API。
//
// 认证方式：API Key（请求体 apikey 与 Header apikey）。
// 必填参数：--api-key。
//
// 公共 API 无 list records：GetRecords 恒返回空；
// AddRecord/ModifyRecord 均走 update；DeleteRecord 走 delete。
// 无 GetRecords，CLI 应 noListClean。
//
// API 文档：https://dnsexit.com/dns/dns-api/
package dnsexit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const defaultBaseURL = "https://api.dnsexit.com/dns/"

// Client DNSExit API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DNSExit 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey string, options ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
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

// AddRecord 添加或更新 DNS 记录。
// DNSExit 无独立添加接口，调用 update 覆盖设置。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record)
}

// ModifyRecord 修改 DNS 记录。
// DNSExit 无独立修改接口，调用 update 覆盖设置。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record)
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	domain, name := c.split(record)
	payload := apiRequest{
		APIKey: c.apiKey,
		Domain: domain,
		Delete: &deleteOp{
			Type: record.Type,
			Name: name,
		},
	}
	slog.Debug("deleting DNSExit record", "module", "dnsexit", "domain", domain, "name", name, "type", record.Type)
	return c.do(ctx, payload, false)
}

// GetRecords 查询 DNS 记录。
// DNSExit 公共 API 不提供记录列表，恒返回空（编排层冷启动走 Add→实际 update）。
// 无 GetRecords，CLI 应 noListClean。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	slog.Debug("DNSExit does not support listing records, returning empty list",
		"module", "dnsexit",
		"domain", fulldomain)
	return nil, nil
}

// ListsRemoteRecords 标明 GetRecords 非权威（仅 update API）。
func (c *Client) ListsRemoteRecords() bool { return false }

// update 执行 DNSExit update 请求（TTL 单位为分钟）。
func (c *Client) update(ctx context.Context, record ddns.RecordInfo) error {
	domain, name := c.split(record)
	payload := apiRequest{
		APIKey: c.apiKey,
		Domain: domain,
		Update: &updateOp{
			Type:    record.Type,
			Name:    name,
			Content: record.Value,
			TTL:     max(1, ddns.RecordTTL(record.TTL)/60),
		},
	}
	slog.Debug("updating DNSExit record",
		"module", "dnsexit",
		"domain", domain, "name", name, "type", record.Type, "ipv6", record.Value)
	return c.do(ctx, payload, true)
}

// split 解析 zone 与主机名：Zone 优先；apex（"@"）时 name 为空串。
func (c *Client) split(record ddns.RecordInfo) (domain, name string) {
	root, sub := domainutil.SplitDomain(record.Name, record.Zone)
	domain = cmp.Or(record.Zone, root)
	if sub == "@" {
		return domain, ""
	}
	return domain, sub
}

// apiRequest 为 DNSExit POST JSON 请求体。
type apiRequest struct {
	APIKey string    `json:"apikey"`
	Domain string    `json:"domain"`
	Update *updateOp `json:"update,omitempty"`
	Delete *deleteOp `json:"delete,omitempty"`
}

// updateOp 为 update 命令字段。
type updateOp struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
}

// deleteOp 为 delete 命令字段。
type deleteOp struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// apiResponse 为 DNSExit JSON 响应。
type apiResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// do 向 DNSExit API 发送 POST JSON；allowUnchanged 时 code==1 视为成功。
func (c *Client) do(ctx context.Context, payload apiRequest, allowUnchanged bool) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("apikey", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Debug("DNSExit API request failed", "module", "dnsexit", "domain", payload.Domain, "err", httputil.ErrForLog(err))
		return httputil.WrapRequestError("dnsexit request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("dnsexit api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	var apiResp apiResponse
	if err := json.Unmarshal(respBody, &apiResp); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if apiResp.Code == 0 || (allowUnchanged && apiResp.Code == 1) {
		slog.Info("DNSExit operation succeeded",
			"module", "dnsexit",
			"domain", payload.Domain, "code", apiResp.Code)
		return nil
	}

	slog.Debug("DNSExit API returned error",
		"module", "dnsexit",
		"domain", payload.Domain, "code", apiResp.Code, "message", apiResp.Message)
	return fmt.Errorf("dnsexit api error: %s (code: %d)", apiResp.Message, apiResp.Code)
}
