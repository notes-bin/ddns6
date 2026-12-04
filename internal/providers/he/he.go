// Package he 实现 Hurricane Electric（dns.he.net）DDNS 的 ddns.DNSProvider。
//
// HTTP Basic：固定用户名 hosted_dns_editapi，密码为 DDNS Key；仅支持 update。
//
// GetRecords 恒为空；DeleteRecord 为有意 no-op；ListsRemoteRecords()=false。
//
// 构造：NewClient(ddnsKey, opts…)。
package he

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://dyn.dns.he.net"
	updatePath     = "/nic/update"
)

// Client HE DNS API 客户端。
type Client struct {
	password   string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 HE DNS 客户端。
// HE DDNS 使用固定用户名 "hosted_dns_editapi"，只需传入 DDNS Key 作为 password。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(password string, options ...Option) *Client {
	c := &Client{
		password:   password,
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
// HE DDNS API 使用单次更新请求覆盖记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record.Name, record.Value)
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	return c.update(ctx, record.Name, record.Value)
}

// DeleteRecord 删除 DNS 记录。
// HE DDNS API 不支持删除记录；此处为有意空操作（no-op），直接返回 nil 以避免上层报错。
// 如需删除记录，请登录 dns.he.net 控制台手动操作。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	slog.Debug("HE DNS does not support deleting records via DDNS API, skipping",
		"module", "he",
		"domain", record.Name)
	return nil
}

// GetRecords 查询 DNS 记录。
// HE DDNS API 不提供记录查询接口，返回空列表。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	slog.Debug("HE DNS does not support querying records via DDNS API, returning empty list",
		"module", "he",
		"domain", fulldomain)
	return []ddns.RecordInfo{}, nil
}

// ListsRemoteRecords 标明 GetRecords 非权威（仅 DDNS update API）。
func (c *Client) ListsRemoteRecords() bool { return false }

// update 执行 HE DNS DDNS 更新请求（hostname/myip 经 url.Values 编码，Basic Auth）。
func (c *Client) update(ctx context.Context, hostname, ip string) error {
	q := url.Values{}
	q.Set("hostname", hostname)
	if ip != "" {
		q.Set("myip", ip)
	}
	reqURL := c.baseURL + updatePath + "?" + q.Encode()

	slog.Debug("updating HE DNS record", "module", "he", "hostname", hostname, "ipv6", ip)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// HE 使用固定用户名 "hosted_dns_editapi" 和 DDNS 密钥认证
	req.SetBasicAuth("hosted_dns_editapi", c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Debug("HE DNS API request failed", "module", "he", "hostname", hostname, "err", httputil.ErrForLog(err))
		return httputil.WrapRequestError("he dns request failed", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("he dns update failed: HTTP %d: %s", resp.StatusCode, httputil.TruncateForLog(string(body)))
	}

	response := strings.TrimSpace(string(body))

	// 解析 HE DDNS 响应码
	switch {
	case strings.HasPrefix(response, "good"):
		slog.Info("HE DNS record updated successfully", "module", "he", "hostname", hostname, "ipv6", ip)
		return nil
	case strings.HasPrefix(response, "nochg"):
		slog.Debug("HE DNS record unchanged", "module", "he", "hostname", hostname, "ipv6", ip)
		return nil
	case response == "nohost":
		return fmt.Errorf("he dns hostname not found: %s", hostname)
	case response == "badauth":
		return fmt.Errorf("he dns authentication failed: invalid ddns key")
	case response == "badagent":
		return fmt.Errorf("he dns bad agent")
	case response == "!":
		return fmt.Errorf("he dns abuse detected")
	default:
		slog.Debug("HE DNS API returned unexpected response",
			"module", "he",
			"hostname", hostname, "response", response)
		return fmt.Errorf("he dns update failed: %s", httputil.TruncateForLog(response))
	}
}
