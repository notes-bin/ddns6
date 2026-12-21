// Package dreamhost 实现 DreamHost DNS 的 ddns.DNSProvider。
//
// 使用 https://api.dreamhost.com/v1 ，以 Authorization: Bearer 认证。
// 旧版 query key + cmd=dns-* 接口已下线，须使用面板签发的新 API Key（dns:read / dns:write）。
//
// 无记录 ID、无 TTL：以 (name, type, value) 唯一标识；
// RecordInfo.ID 编码为 "name|value"。写操作返回 202 后轮询 /v1/tasks/{id}。
//
// 构造：NewClient(apiKey, opts…)。
package dreamhost

import (
	"bytes"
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
	"uuid"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/httputil"
	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// 编译期断言：Client 实现 ddns.DNSProvider。
var _ ddns.DNSProvider = (*Client)(nil)

const (
	defaultBaseURL = "https://api.dreamhost.com"
	taskPollEvery  = 200 * time.Millisecond
)

// Client DreamHost DNS API 客户端。
type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	mu         sync.Mutex // 串行化写路径，避免并发 PUT/DELETE 交错
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建 DreamHost DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{
		apiKey:     apiKey,
		baseURL:    defaultBaseURL,
		httpClient: httputil.NewHTTPClient(30 * time.Second),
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

// dnsRecord 为 GET /v1/dns/{domain} 返回的单条记录。
type dnsRecord struct {
	Name        string `json:"name"`
	Domain      string `json:"domain"`
	Type        string `json:"type"`
	Value       string `json:"value"`
	IsProtected bool   `json:"isProtected"`
}

// recordList 为列表响应。
type recordList struct {
	Data []dnsRecord `json:"data"`
}

// task 为异步写操作状态。
type task struct {
	TaskID json.RawMessage `json:"taskId"`
	Status string          `json:"status"`
}

// apiError 为 v1 错误体。
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// recordID 将记录名与旧值编码为复合 ID（供 ValueFromID 取回旧值）。
func recordID(name, value string) string {
	return name + "|" + value
}

// AddRecord 添加 DNS 记录（POST /v1/dns/{domain}）。DreamHost 不支持自定义 TTL。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addRecordLocked(ctx, record)
}

// addRecordLocked 在已持有 mu 时创建记录。
func (c *Client) addRecordLocked(ctx context.Context, record ddns.RecordInfo) error {
	zone, rel := splitName(record.Name, record.Zone)
	slog.Debug("adding DreamHost DNS record", "module", "dreamhost", "name", record.Name, "type", record.Type)
	payload := map[string]any{
		"records": []map[string]any{{
			"name":   rel,
			"type":   record.Type,
			"fields": recordFields(record.Type, record.Value),
		}},
	}
	if err := c.write(ctx, http.MethodPost, zone, payload); err != nil {
		return err
	}
	slog.Info("DreamHost DNS record added successfully", "module", "dreamhost", "name", record.Name, "type", record.Type, "ipv6", record.Value)
	return nil
}

// ModifyRecord 用 PUT 更新记录值（旧值取自 ID）。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	if !strings.Contains(record.ID, "|") {
		return fmt.Errorf("dreamhost: record id must carry the old value (name|value) to modify a record")
	}
	oldValue := record.ValueFromID()
	if oldValue == record.Value {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	zone, rel := splitName(record.Name, record.Zone)
	payload := map[string]any{
		"currentRecord": map[string]string{
			"name": rel, "type": record.Type, "value": oldValue,
		},
		"newRecord": map[string]any{
			"name": rel, "type": record.Type, "fields": recordFields(record.Type, record.Value),
		},
	}
	if err := c.write(ctx, http.MethodPut, zone, payload); err != nil {
		return err
	}
	slog.Info("DreamHost DNS record modified successfully", "module", "dreamhost", "name", record.Name, "type", record.Type, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录；值取自 ID，缺省回退到 Value。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteRecordLocked(ctx, record)
}

// deleteRecordLocked 在已持有 mu 时删除记录；记录已不存在视为成功。
func (c *Client) deleteRecordLocked(ctx context.Context, record ddns.RecordInfo) error {
	zone, rel := splitName(record.Name, record.Zone)
	value := record.ValueFromID()
	slog.Debug("deleting DreamHost DNS record", "module", "dreamhost", "name", record.Name, "type", record.Type)
	payload := map[string]any{
		"record": map[string]string{
			"name": rel, "type": record.Type, "value": value,
		},
	}
	err := c.write(ctx, http.MethodDelete, zone, payload)
	if err != nil && isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	slog.Info("DreamHost DNS record deleted successfully", "module", "dreamhost", "name", record.Name, "type", record.Type)
	return nil
}

// GetRecords 查询指定 zone 下的 DNS 记录；空 recordType 返回全部类型。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zone := normalizeName(fulldomain)
	slog.Debug("querying DreamHost DNS records", "module", "dreamhost", "zone", zone, "type", recordType)

	path := "/v1/dns/" + url.PathEscape(zone)
	if recordType != "" {
		path += "?type=" + url.QueryEscape(strings.ToUpper(recordType))
	}
	body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	var listed recordList
	if err := json.Unmarshal(body, &listed); err != nil {
		return nil, fmt.Errorf("failed to decode records: %w", err)
	}

	result := make([]ddns.RecordInfo, 0, len(listed.Data))
	for _, r := range listed.Data {
		if recordType != "" && !strings.EqualFold(r.Type, recordType) {
			continue
		}
		if r.IsProtected {
			continue
		}
		name := recordFQDN(zone, r)
		result = append(result, ddns.RecordInfo{
			ID:    recordID(name, r.Value),
			Name:  name,
			Zone:  zone,
			Type:  strings.ToUpper(r.Type),
			Value: r.Value,
		})
	}
	return result, nil
}

// write 发送写请求并等待异步任务完成。
func (c *Client) write(ctx context.Context, method, zone string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal dreamhost request: %w", err)
	}
	respBody, status, err := c.doStatus(ctx, method, "/v1/dns/"+url.PathEscape(zone), body, true)
	if err != nil {
		return err
	}
	if status != http.StatusAccepted && (status < 200 || status >= 300) {
		return fmt.Errorf("dreamhost api error: status %d, body: %s", status, httputil.TruncateForLog(string(respBody)))
	}
	var t task
	if err := json.Unmarshal(respBody, &t); err != nil {
		return fmt.Errorf("failed to decode dreamhost task: %w", err)
	}
	taskID := strings.Trim(string(t.TaskID), `"`)
	if taskID == "" || taskID == "null" {
		return fmt.Errorf("dreamhost api error: write accepted without taskId")
	}
	return c.waitTask(ctx, taskID)
}

// waitTask 轮询任务直到成功或失败。
func (c *Client) waitTask(ctx context.Context, taskID string) error {
	ticker := time.NewTicker(taskPollEvery)
	defer ticker.Stop()
	for {
		body, err := c.do(ctx, http.MethodGet, "/v1/tasks/"+url.PathEscape(taskID), nil)
		if err != nil {
			return err
		}
		var t task
		if err := json.Unmarshal(body, &t); err != nil {
			return fmt.Errorf("failed to decode dreamhost task: %w", err)
		}
		switch strings.ToLower(t.Status) {
		case "success":
			return nil
		case "failure", "died", "killed", "canceled":
			return fmt.Errorf("dreamhost task %s %s", taskID, t.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// do 发送请求并要求 2xx。
func (c *Client) do(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	body, status, err := c.doStatus(ctx, method, path, payload, false)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, statusError(status, body)
	}
	return body, nil
}

// doStatus 发送带 Bearer 的请求，返回响应体与状态码。
func (c *Client) doStatus(ctx context.Context, method, path string, payload []byte, idempotent bool) ([]byte, int, error) {
	var rdr *bytes.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, 0, httputil.WrapRequestError("failed to create request", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotent {
		req.Header.Set("Idempotency-Key", uuid.New().String())
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, httputil.WrapRequestError("dreamhost api request failed", err)
	}
	defer resp.Body.Close()

	body, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to read response: %w", err)
	}
	return body, resp.StatusCode, nil
}

type statusErr struct {
	status int
	body   string
}

func (e *statusErr) Error() string {
	var api apiError
	if json.Unmarshal([]byte(e.body), &api) == nil && (api.Message != "" || api.Code != "") {
		return fmt.Sprintf("dreamhost api error: status %d: %s %s", e.status, api.Code, httputil.TruncateForLog(api.Message))
	}
	return fmt.Sprintf("dreamhost api error: status %d, body: %s", e.status, httputil.TruncateForLog(e.body))
}

func statusError(status int, body []byte) error {
	return &statusErr{status: status, body: string(body)}
}

func isNotFound(err error) bool {
	se, ok := errors.AsType[*statusErr](err)
	return ok && se.status == http.StatusNotFound
}

// recordFields 按类型构造 v1 fields；A/AAAA 使用 ip，其余用 content。
func recordFields(recordType, value string) map[string]string {
	switch strings.ToUpper(recordType) {
	case "A", "AAAA":
		return map[string]string{"ip": value}
	default:
		return map[string]string{"content": value}
	}
}

// splitName 返回 zone 与相对记录名（apex 为 @）。
func splitName(name, zoneHint string) (zone, rel string) {
	zone, sub := domainutil.SplitDomain(name, zoneHint)
	if zone == "" {
		zone = normalizeName(name)
	}
	if sub == "" {
		sub = "@"
	}
	return zone, sub
}

// recordFQDN 将相对名还原为 FQDN。
func recordFQDN(zone string, r dnsRecord) string {
	if r.Domain != "" {
		return normalizeName(r.Domain)
	}
	if r.Name == "" || r.Name == "@" {
		return zone
	}
	return normalizeName(r.Name + "." + zone)
}

// normalizeName 将域名规范为小写、无尾点形式。
func normalizeName(s string) string {
	return strings.ToLower(strings.TrimSuffix(s, "."))
}
