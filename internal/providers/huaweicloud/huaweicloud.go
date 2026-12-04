// Package huaweicloud 实现华为云 DNS API 服务。
//
// 认证方式：Access Key + Secret Key（IAM 用户）。
// 必填参数：--access-key、--secret-key。
// 使用 SDK-HMAC-SHA256 签名（AWS SigV4 变体）；路径段经 url.PathEscape 转义。
//
// API 文档：https://support.huaweicloud.com/api-dns/dns_api_64001.html
package huaweicloud

import (
	"bytes"
	"context"
	"encoding/json"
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

const (
	defaultBaseURL = "https://dns.myhuaweicloud.com"
)

// Client 华为云 DNS API 客户端。
type Client struct {
	accessKey  string
	secretKey  string
	baseURL    string
	httpClient *http.Client
	zoneCache  sync.Map // zone 名称 -> zone ID
}

// Option 客户端配置选项。
type Option func(*Client)

// NewClient 创建华为云 DNS 客户端。
// 默认使用 httputil.NewHTTPClient（超时 + 同主机重定向限制）。
func NewClient(accessKey, secretKey string, options ...Option) *Client {
	c := &Client{
		accessKey:  accessKey,
		secretKey:  secretKey,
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

// dnsRecord 华为云 DNS 记录集。
type dnsRecord struct {
	ID      string   `json:"id,omitempty"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
	Weight  *int     `json:"weight,omitzero"`
	ZoneID  string   `json:"zone_id,omitempty"`
}

// recordSetPayload 创建记录集请求体；weight 仅创建时需要，更新时不传。
type recordSetPayload struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
	Weight  int      `json:"weight"`
}

// AddRecord 添加 DNS 记录。
func (c *Client) AddRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, err := c.getZoneID(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get zone id: %w", err)
	}

	payload := recordSetPayload{
		Name:    record.Name + ".",
		Type:    record.Type,
		TTL:     ddns.RecordTTL(record.TTL),
		Records: []string{record.Value},
		Weight:  1,
	}

	url := c.baseURL + "/v2.1/zones/" + url.PathEscape(zoneID) + "/recordsets"
	slog.Debug("adding HuaweiCloud DNS record", "module", "huaweicloud", "zone", zoneID, "domain", record.Name, "type", record.Type)

	_, err = c.request(ctx, http.MethodPost, url, payload)
	if err != nil {
		return err
	}

	slog.Info("HuaweiCloud DNS record added successfully", "module", "huaweicloud", "zone", zoneID, "name", record.Name, "ipv6", record.Value)
	return nil
}

// ModifyRecord 修改 DNS 记录。
func (c *Client) ModifyRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, err := c.getZoneID(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get zone id: %w", err)
	}

	payload := map[string]any{
		"name":    record.Name + ".",
		"type":    record.Type,
		"ttl":     ddns.RecordTTL(record.TTL),
		"records": []string{record.Value},
	}

	url := c.baseURL + "/v2.1/zones/" + url.PathEscape(zoneID) + "/recordsets/" + url.PathEscape(record.ID)
	slog.Debug("modifying HuaweiCloud DNS record", "module", "huaweicloud", "zone", zoneID, "record_id", record.ID)

	_, err = c.request(ctx, http.MethodPut, url, payload)
	if err != nil {
		return err
	}

	slog.Info("HuaweiCloud DNS record modified successfully", "module", "huaweicloud", "zone", zoneID, "record_id", record.ID, "ipv6", record.Value)
	return nil
}

// DeleteRecord 删除 DNS 记录。
func (c *Client) DeleteRecord(ctx context.Context, record ddns.RecordInfo) error {
	zoneID, err := c.getZoneID(ctx, record.Name, record.Zone)
	if err != nil {
		return fmt.Errorf("failed to get zone id: %w", err)
	}

	url := c.baseURL + "/v2.1/zones/" + url.PathEscape(zoneID) + "/recordsets/" + url.PathEscape(record.ID)
	slog.Debug("deleting HuaweiCloud DNS record", "module", "huaweicloud", "zone", zoneID, "record_id", record.ID)

	_, err = c.request(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return err
	}

	slog.Info("HuaweiCloud DNS record deleted successfully", "module", "huaweicloud", "zone", zoneID, "record_id", record.ID)
	return nil
}

// GetRecords 查询 DNS 记录（分页列出 zone 下指定类型的全部 recordsets，不按 name 过滤）。
func (c *Client) GetRecords(ctx context.Context, fulldomain, recordType string) ([]ddns.RecordInfo, error) {
	zoneID, err := c.getZoneID(ctx, fulldomain, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get zone id: %w", err)
	}

	// 查询租户下指定 zone 的记录集列表（不按 name 过滤，由编排层匹配子域名）
	params := url.Values{}
	params.Set("type", recordType)
	params.Set("limit", "500")

	// 华为云 API 分页获取全部 recordsets
	var allRecordsets []dnsRecord
	marker := ""
	for {
		if marker != "" {
			params.Set("marker", marker)
		}
		reqURL := c.baseURL + "/v2.1/zones/" + url.PathEscape(zoneID) + "/recordsets?" + params.Encode()

		var apiResult struct {
			Recordsets []dnsRecord `json:"recordsets"`
			Links      struct {
				Next string `json:"next"`
			} `json:"links"`
		}

		if err := c.requestRaw(ctx, http.MethodGet, reqURL, &apiResult); err != nil {
			return nil, err
		}

		allRecordsets = append(allRecordsets, apiResult.Recordsets...)

		if apiResult.Links.Next == "" {
			break
		}
		// 从 next link 中提取 marker
		if u, parseErr := url.Parse(apiResult.Links.Next); parseErr == nil {
			marker = u.Query().Get("marker")
		}
		if marker == "" {
			break
		}
	}

	zoneName, _ := domainutil.SplitDomain(fulldomain, fulldomain)
	if zoneName == "" {
		zoneName = strings.TrimSuffix(fulldomain, ".")
	}
	records := make([]ddns.RecordInfo, 0, len(allRecordsets))
	for _, r := range allRecordsets {
		value := ""
		if len(r.Records) > 0 {
			value = r.Records[0]
		}
		records = append(records, ddns.RecordInfo{
			ID:    r.ID,
			Name:  strings.TrimSuffix(r.Name, "."),
			Zone:  zoneName,
			Type:  r.Type,
			Value: value,
			TTL:   r.TTL,
		})
	}
	return records, nil
}

// getZoneID 按域名解析华为云 DNS Zone ID。
//
// 优先 zoneHint/缓存直查，避免对 FQDN 做后缀探测。
func (c *Client) getZoneID(ctx context.Context, domain, zoneHint string) (string, error) {
	root, _ := domainutil.SplitDomain(domain, zoneHint)
	if root == "" {
		root = domain
	}

	if v, ok := c.zoneCache.Load(root); ok {
		if id, ok := v.(string); ok {
			return id, nil
		}
	}

	if id, err := c.lookupZoneID(ctx, root); err == nil {
		c.zoneCache.Store(root, id)
		return id, nil
	}

	parts := strings.Split(domain, ".")
	for i := range len(parts) - 1 {
		h := strings.Join(parts[i+1:], ".")
		if id, err := c.lookupZoneID(ctx, h); err == nil {
			c.zoneCache.Store(h, id)
			c.zoneCache.Store(root, id)
			return id, nil
		}
	}

	if id, err := c.lookupZoneID(ctx, domain); err == nil {
		c.zoneCache.Store(domain, id)
		return id, nil
	}

	return "", fmt.Errorf("zone not found for domain %s", domain)
}

// lookupZoneID 按精确 zone 名称查询一次。
func (c *Client) lookupZoneID(ctx context.Context, zoneName string) (string, error) {
	zoneName = strings.TrimSuffix(zoneName, ".")
	slog.Debug("looking up HuaweiCloud zone", "module", "huaweicloud", "domain", zoneName)
	reqURL := c.baseURL + "/v2/zones?name=" + url.QueryEscape(zoneName)
	var result struct {
		Zones []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"zones"`
	}
	if err := c.requestRaw(ctx, http.MethodGet, reqURL, &result); err != nil {
		return "", err
	}
	want := zoneName + "."
	for _, zone := range result.Zones {
		got := strings.TrimSuffix(zone.Name, ".")
		if got == zoneName || zone.Name == want {
			slog.Info("HuaweiCloud zone found",
				"module", "huaweicloud",
				"zone", zoneName, "zone_id", zone.ID)
			return zone.ID, nil
		}
	}
	return "", fmt.Errorf("zone not found")
}

// request 执行已签名 HTTP 请求并返回原始响应体。
func (c *Client) request(ctx context.Context, method, url string, payload any) ([]byte, error) {
	var bodyBytes []byte
	var err error
	if payload != nil {
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal payload: %w", err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	signer := &Signer{Key: c.accessKey, Secret: c.secretKey}
	if err := signer.Sign(req); err != nil {
		return nil, fmt.Errorf("failed to sign request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("huaweicloud api request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputil.ReadBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("huaweicloud api error: status %d, body: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}

// requestRaw 执行已签名 GET/写请求并将 JSON 解码到 result。
func (c *Client) requestRaw(ctx context.Context, method, url string, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	signer := &Signer{Key: c.accessKey, Secret: c.secretKey}
	if err := signer.Sign(req); err != nil {
		return fmt.Errorf("failed to sign request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("huaweicloud api request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, readErr := httputil.ReadBody(resp.Body)
		if readErr != nil {
			return fmt.Errorf("failed to read error response body: %w", readErr)
		}
		return fmt.Errorf("huaweicloud api error: status %d, body: %s", resp.StatusCode, string(bodyBytes))
	}

	return json.NewDecoder(httputil.LimitBody(resp.Body)).Decode(result)
}
