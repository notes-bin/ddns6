// Package dreamhost 实现 DreamHost DNS 的 ddns.DNSProvider。
//
// 使用 DreamHost API（https://api.dreamhost.com/），以 key 查询参数认证，
// 通过 cmd=dns-list_records / dns-add_record / dns-remove_record 管理记录，响应格式为 JSON。
//
// DreamHost 无记录 ID、无 TTL 字段：记录以 (name, type, value) 唯一标识，
// 因此 RecordInfo.ID 编码为 "name|value"，ModifyRecord 先 add 新值再 remove 旧值。
//
// 构造：NewClient(apiKey, opts…)。
package dreamhost

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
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
	defaultBaseURL = "https://api.dreamhost.com"
)

// Client DreamHost DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DreamHost DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(10 * time.Second),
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

// dnsRecord 表示 dns-list_records 返回的单条记录。
type dnsRecord struct {
	Record   string `json:"record"`
	Zone     string `json:"zone"`
	Type     string `json:"type"`
	Value    string `json:"value"`
	Editable string `json:"editable"`
}

// envelope 为 DreamHost 通用响应包：成功时 data 为结果，失败时 data 为错误信息字符串。
type envelope struct {
	Result string          `json:"result"`
	Data   json.RawMessage `json:"data"`
	Reason string          `json:"reason"`
}

// recordID 将记录名与旧值编码为复合 ID（供 ValueFromID 取回旧值）。
func recordID(name, value string) string {
	return name + "|" + value
}

// AddRecord 添加 DNS 记录（dns-add_record）。DreamHost 不支持自定义 TTL。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	name := normalizeName(record.Name)
	slog.Debug("adding DreamHost DNS record", "module", "dreamhost", "name", name, "type", record.Type)

	_, err := c.call(ctx, "dns-add_record", url.Values{
		"record": {name},
		"type":   {record.Type},
		"value":  {record.Value},
	})
	if err != nil {
		return err
	}
	slog.Info("DreamHost DNS record added successfully", "module", "dreamhost", "name", name, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录：先 add 新值，再 remove 旧值（旧值取自 ID）。
//
// 先增后删可避免 add 失败时丢失原记录；新旧值相同则无需处理。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if !strings.Contains(record.ID, "|") {
		return fmt.Errorf("dreamhost: record ID must carry the old value (name|value) to modify a record")
	}
	oldValue := record.ValueFromID()
	if oldValue == record.Value {
		return nil
	}
	if err := c.AddRecord(ctx, record); err != nil {
		return err
	}
	return c.DeleteRecord(ctx, ddns.RecordInfo{
		ID: record.ID, Name: record.Name, Zone: record.Zone, Type: record.Type, Value: oldValue,
	})
}

// DeleteRecord 删除 DNS 记录（dns-remove_record）；值取自 ID，缺省回退到 Value。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	name := normalizeName(record.Name)
	value := record.ValueFromID()
	slog.Debug("deleting DreamHost DNS record", "module", "dreamhost", "name", name, "type", record.Type)

	_, err := c.call(ctx, "dns-remove_record", url.Values{
		"record": {name},
		"type":   {record.Type},
		"value":  {value},
	})
	if err != nil {
		return err
	}
	slog.Info("DreamHost DNS record deleted successfully", "module", "dreamhost", "name", name, "type", record.Type)
	return nil
}

// GetRecords 查询 DNS 记录（dns-list_records 列出账号下全部记录，再按 zone 与类型过滤）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone := normalizeName(fulldomain)
	slog.Debug("querying DreamHost DNS records", "module", "dreamhost", "zone", zone, "type", recordType)

	data, err := c.call(ctx, "dns-list_records", nil)
	if err != nil {
		return nil, err
	}

	var records []dnsRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("failed to decode records: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(records))
	for _, r := range records {
		if normalizeName(r.Zone) != zone {
			continue
		}
		if recordType != "" && r.Type != recordType {
			continue
		}
		name := normalizeName(r.Record)
		result = append(result, ddns.RecordInfo{
			ID:    recordID(name, r.Value),
			Name:  name,
			Zone:  zone,
			Type:  r.Type,
			Value: r.Value,
		})
	}
	return result, nil
}

// normalizeName 将域名规范为小写、无尾点形式。
func normalizeName(s string) string {
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

// call 执行一次 API 命令（GET + key/cmd/format 查询参数），校验 result=success 并返回 data 原文。
func (c *Client) call(ctx context.Context, cmd string, params url.Values) (json.RawMessage, error) {
	q := url.Values{}
	maps.Copy(q, params)
	q.Set("key", c.apiKey)
	q.Set("cmd", cmd)
	q.Set("format", "json")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/?"+q.Encode(), nil)
	if err != nil {
		return nil, httputil.WrapRequestError("failed to create request", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// 错误中的 URL 含 key 参数，经 WrapRequestError 脱敏
		return nil, httputil.WrapRequestError("dreamhost api request failed", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("dreamhost api error: status %d, body: %s", resp.StatusCode, httputil.TruncateForLog(string(body)))
	}

	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	if env.Result != "success" {
		msg := strings.Trim(string(env.Data), `"`)
		if msg == "" || msg == "null" {
			msg = env.Reason
		}
		return nil, fmt.Errorf("dreamhost api error: %s: %s", cmd, httputil.TruncateForLog(msg))
	}
	return env.Data, nil
}
