// Package namecheap 实现 Namecheap DNS 的 ddns.DNSProvider。
//
// 认证需 API Key、Username 与白名单 Client IP；主机变更通过 getHosts/setHosts 全量重写并串行化。
//
// 构造：NewClient(apiKey, username, clientIP, opts…)。域名拆为 SLD/TLD。
package namecheap

import (
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"maps"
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

const defaultBaseURL = "https://api.namecheap.com/xml.response"

// Client Namecheap DNS API 客户端。
type Client struct {
	apiKey     string
	username   string
	clientIP   string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 保护 getHosts+setHosts 读写改写并发安全
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 Namecheap 客户端。
func NewClient(apiKey, username, clientIP string, options ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		username:   username,
		clientIP:   clientIP,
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

// apiReply 为 Namecheap XML API 通用响应结构。
type apiReply struct {
	Status string `xml:"Status,attr"`
	Errors struct {
		Error []struct {
			Text string `xml:",chardata"`
		} `xml:"Error"`
	} `xml:"Errors"`
	CommandResponse struct {
		DomainDNSGetHostsResult struct {
			EmailType string      `xml:"EmailType,attr"`
			Hosts     []hostEntry `xml:"host"`
		} `xml:"DomainDNSGetHostsResult"`
		DomainDNSSetHostsResult struct {
			IsSuccess bool `xml:"IsSuccess,attr"`
		} `xml:"DomainDNSSetHostsResult"`
	} `xml:"CommandResponse"`
}

// hostEntry 为 getHosts/setHosts 使用的单条主机记录。
type hostEntry struct {
	Name    string `xml:"Name,attr"`
	Type    string `xml:"Type,attr"`
	Address string `xml:"Address,attr"`
	MXPref  string `xml:"MXPref,attr"`
	TTL     string `xml:"TTL,attr"`
	HostID  string `xml:"HostId,attr"`
}

// AddRecord 添加 DNS 记录（通过 setHosts 重写主机列表）。
func (c *Client) AddRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.upsert(ctx, info, false)
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, info ddns.RecordInfo) error {
	return c.upsert(ctx, info, true)
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, info ddns.RecordInfo) error {
	sld, tld, sub, err := c.splitDomain(info.Name, info.Zone)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	hosts, emailType, err := c.getHosts(ctx, sld, tld)
	if err != nil {
		return err
	}
	filtered := make([]hostEntry, 0, len(hosts))
	for _, h := range hosts {
		if strings.EqualFold(h.Type, info.Type) && strings.EqualFold(h.Name, sub) && h.Address == info.Value {
			continue
		}
		filtered = append(filtered, h)
	}
	return c.setHosts(ctx, sld, tld, emailType, filtered)
}

// GetRecords 查询 DNS 记录。
// fulldomain 已是配置根域，以 zoneHint=fulldomain 拆 SLD/TLD；
// 返回该 zone 下指定类型的全部主机（主机过滤由编排层完成）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	sld, tld, _, err := c.splitDomain(fulldomain, fulldomain)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	hosts, _, err := c.getHosts(ctx, sld, tld)
	if err != nil {
		return nil, err
	}
	zone := sld + "." + tld
	result := make([]ddns.RecordInfo, 0, len(hosts))
	for _, h := range hosts {
		if recordType != "" && !strings.EqualFold(h.Type, recordType) {
			continue
		}
		ttl, _ := strconv.Atoi(h.TTL)
		name := zone
		if h.Name != "" && !strings.EqualFold(h.Name, "@") {
			name = h.Name + "." + zone
		}
		// 复合 ID 以 "|" + Address 结尾，供 Modify 的 ValueFromID 识别旧值
		id := h.Name + "|" + h.Type + "|" + h.Address
		if h.HostID != "" {
			id = h.HostID + "|" + h.Address
		}
		result = append(result, ddns.RecordInfo{
			ID:    id,
			Name:  name,
			Zone:  zone,
			Type:  h.Type,
			Value: h.Address,
			TTL:   ttl,
		})
	}
	return result, nil
}

// upsert 通过 setHosts 全量重写主机列表以添加或替换记录。
func (c *Client) upsert(ctx context.Context, info ddns.RecordInfo, replace bool) error {
	sld, tld, sub, err := c.splitDomain(info.Name, info.Zone)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	hosts, emailType, err := c.getHosts(ctx, sld, tld)
	if err != nil {
		return err
	}
	ttl := strconv.Itoa(ddns.RecordTTL(info.TTL))
	newHosts := make([]hostEntry, 0, len(hosts)+1)
	replaced := false
	oldValue := info.ValueFromID()
	for _, h := range hosts {
		if replace && strings.EqualFold(h.Type, info.Type) && strings.EqualFold(h.Name, sub) {
			// 无复合 ID 时 ValueFromID 回退为新值；此时替换第一条同名记录，其余兄弟值保留
			if !replaced && (oldValue == "" || oldValue == info.Value || h.Address == oldValue) {
				newHosts = append(newHosts, hostEntry{
					Name: sub, Type: info.Type, Address: info.Value, MXPref: "10", TTL: ttl,
				})
				replaced = true
				continue
			}
			if h.Address == info.Value {
				continue
			}
			newHosts = append(newHosts, h)
			continue
		}
		newHosts = append(newHosts, h)
	}
	if !replaced {
		newHosts = append(newHosts, hostEntry{
			Name: sub, Type: info.Type, Address: info.Value, MXPref: "10", TTL: ttl,
		})
	}
	slog.Debug("updating Namecheap hosts", "module", "namecheap", "domain", sld+"."+tld, "type", info.Type)
	return c.setHosts(ctx, sld, tld, emailType, newHosts)
}

// getHosts 调用 namecheap.domains.dns.getHosts 获取当前主机列表与 EmailType。
func (c *Client) getHosts(ctx context.Context, sld, tld string) ([]hostEntry, string, error) {
	reply, err := c.call(ctx, http.MethodGet, "namecheap.domains.dns.getHosts", url.Values{
		"SLD": {sld},
		"TLD": {tld},
	})
	if err != nil {
		return nil, "", err
	}
	res := reply.CommandResponse.DomainDNSGetHostsResult
	return res.Hosts, res.EmailType, nil
}

// setHosts 以 POST 调用 namecheap.domains.dns.setHosts 提交完整主机列表。
// 官方建议超过 10 条主机时用 POST，避免 GET URL 过长；并回写 EmailType 以免邮件转发被重置。
func (c *Client) setHosts(ctx context.Context, sld, tld, emailType string, hosts []hostEntry) error {
	params := url.Values{
		"SLD": {sld},
		"TLD": {tld},
	}
	if emailType != "" {
		params.Set("EmailType", emailType)
	}
	for i := range len(hosts) {
		h := hosts[i]
		n := strconv.Itoa(i + 1)
		params.Set("HostName"+n, h.Name)
		params.Set("RecordType"+n, h.Type)
		params.Set("Address"+n, h.Address)
		params.Set("MXPref"+n, cmp.Or(h.MXPref, "10"))
		params.Set("TTL"+n, cmp.Or(h.TTL, strconv.Itoa(ddns.DefaultTTL)))
	}
	reply, err := c.call(ctx, http.MethodPost, "namecheap.domains.dns.setHosts", params)
	if err != nil {
		return err
	}
	// Status=OK 仍可能 IsSuccess=false，必须单独检查
	if !reply.CommandResponse.DomainDNSSetHostsResult.IsSuccess {
		return fmt.Errorf("namecheap setHosts failed: IsSuccess=false")
	}
	return nil
}

// call 发起 Namecheap XML API 请求并解析响应。GET 把参数放在 query；POST 放在表单 body。
func (c *Client) call(ctx context.Context, method, command string, extra url.Values) (*apiReply, error) {
	params := url.Values{
		"ApiUser":  {c.username},
		"ApiKey":   {c.apiKey},
		"UserName": {c.username},
		"ClientIp": {c.clientIP},
		"Command":  {command},
	}
	maps.Copy(params, extra)
	var req *http.Request
	var err error
	if method == http.MethodPost {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, strings.NewReader(params.Encode()))
		if err != nil {
			return nil, fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"?"+params.Encode(), nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create request: %w", err)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, httputil.WrapRequestError("namecheap api request failed", err)
	}
	defer resp.Body.Close()
	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read namecheap response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(body)}
	}
	var reply apiReply
	if err := xml.Unmarshal(body, &reply); err != nil {
		return nil, fmt.Errorf("failed to decode namecheap response: %w", err)
	}
	if reply.Status != "OK" {
		msg := "unknown error"
		if len(reply.Errors.Error) > 0 {
			msg = reply.Errors.Error[0].Text
		}
		return nil, fmt.Errorf("namecheap api error: %s", msg)
	}
	return &reply, nil
}

// splitDomain 结合 zoneHint 拆分，返回 SLD、TLD 与主机标签（API 要求）。
// root 已知时：sld 为第一段，tld 为剩余段拼接（支持 co.uk 等多段 TLD）。
func (c *Client) splitDomain(name, zoneHint string) (sld, tld, sub string, err error) {
	root, sub := domainutil.SplitDomain(name, zoneHint)
	parts := strings.Split(strings.ToLower(strings.TrimSuffix(root, ".")), ".")
	if len(parts) < 2 {
		return "", "", "", fmt.Errorf("invalid namecheap domain: %s", name)
	}
	sld = parts[0]
	tld = strings.Join(parts[1:], ".")
	sub = cmp.Or(sub, "@")
	return sld, tld, sub, nil
}

// httpStatusError 表示 Namecheap API 返回的非 2xx 响应。
type httpStatusError struct {
	status int
	body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("Namecheap API error: status %d, body: %s", e.status, e.body)
}
