package azure

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestClient 创建带 mock handler 的测试客户端（预置有效 token）。
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c := NewClient("sub", "tenant", "app", "secret", WithManagementBase(server.URL))
	c.token = "tok"
	c.tokenExpiry = time.Now().Add(time.Hour)
	return c
}

// defaultHandler 提供 Azure DNS 常见 API 的默认 mock 响应。
func defaultHandler(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.Contains(r.URL.Path, "/recordsets") && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(recordSetList{Value: []recordSet{
			{
				Name: "www",
				Type: "Microsoft.Network/dnszones/AAAA",
				Properties: recordSetProperties{
					TTL:         600,
					AAAARecords: []aaaaRecord{{IPv6Address: "2001:db8::1"}},
				},
			},
			{
				Name: "alias",
				Type: "Microsoft.Network/dnszones/CNAME",
				Properties: recordSetProperties{
					TTL: 300,
					CNAMERecord: &struct {
						CNAME string `json:"cname"`
					}{CNAME: "www.example.com"},
				},
			},
		}})
	case strings.Contains(r.URL.Path, "dnsZones") && r.Method == http.MethodGet && !strings.Contains(r.URL.Path, "AAAA") && !strings.Contains(r.URL.Path, "/A"):
		json.NewEncoder(w).Encode(zoneList{Value: []dnsZone{{
			ID:   "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Network/dnsZones/example.com",
			Name: "example.com",
		}}})
	case strings.Contains(r.URL.Path, "/AAAA") && r.Method == http.MethodGet && !strings.HasSuffix(strings.Split(r.URL.Path, "?")[0], "/AAAA"):
		// 单条记录集 GET（.../AAAA/www）
		json.NewEncoder(w).Encode(recordSet{
			Name: "www",
			Properties: recordSetProperties{
				TTL:         600,
				AAAARecords: []aaaaRecord{{IPv6Address: "2001:db8::1"}},
			},
		})
	case strings.HasSuffix(strings.Split(r.URL.Path, "?")[0], "/AAAA") && r.Method == http.MethodGet:
		// zone 级列表 GET（.../AAAA）
		json.NewEncoder(w).Encode(recordSetList{Value: []recordSet{{
			Name: "www",
			Properties: recordSetProperties{
				TTL:         600,
				AAAARecords: []aaaaRecord{{IPv6Address: "2001:db8::1"}},
			},
		}}})
	case strings.Contains(r.URL.Path, "AAAA") && (r.Method == http.MethodPut || r.Method == http.MethodDelete):
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

// TestExtractResourceGroup 验证 extractResourceGroup 从 ARM ID 提取资源组。
func TestExtractResourceGroup(t *testing.T) {
	id := "/subscriptions/sub/resourceGroups/my-rg/providers/Microsoft.Network/dnsZones/example.com"
	if got := extractResourceGroup(id); got != "my-rg" {
		t.Fatalf("expected my-rg, got %s", got)
	}
}

// TestClient_GetRecords 验证 GetRecords 解析 AAAA 记录。
func TestClient_GetRecords(t *testing.T) {
	client := newTestClient(t, defaultHandler)
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Value != "2001:db8::1" {
		t.Fatalf("unexpected records: %+v", records)
	}
}

// TestClient_GetRecords_AllTypes 验证空 type 走 /recordsets 并展开非 A/AAAA。
func TestClient_GetRecords_AllTypes(t *testing.T) {
	client := newTestClient(t, defaultHandler)
	records, err := client.GetRecords(t.Context(), "www.example.com", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if records[0].Type != "AAAA" || records[0].Value != "2001:db8::1" {
		t.Errorf("unexpected AAAA: %+v", records[0])
	}
	if records[1].Type != "CNAME" || records[1].Value != "www.example.com" {
		t.Errorf("unexpected CNAME: %+v", records[1])
	}
}

// TestClient_AddRecord 验证 AddRecord 使用 PUT upsert。
func TestClient_AddRecord(t *testing.T) {
	var method string
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "AAAA") && r.Method == http.MethodPut {
			method = r.Method
			w.WriteHeader(http.StatusOK)
			return
		}
		defaultHandler(w, r)
	})
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if method != http.MethodPut {
		t.Errorf("expected PUT, got %s", method)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 使用 PUT upsert。
func TestClient_ModifyRecord(t *testing.T) {
	var method string
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "AAAA") && r.Method == http.MethodPut {
			method = r.Method
			w.WriteHeader(http.StatusOK)
			return
		}
		defaultHandler(w, r)
	})
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::3", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if method != http.MethodPut {
		t.Errorf("expected PUT, got %s", method)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE 请求。
func TestClient_DeleteRecord(t *testing.T) {
	var method string
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "AAAA") && r.Method == http.MethodDelete {
			method = r.Method
			w.WriteHeader(http.StatusOK)
			return
		}
		defaultHandler(w, r)
	})
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if method != http.MethodDelete {
		t.Errorf("expected DELETE, got %s", method)
	}
}

// TestClient_ApiError 验证非 2xx 响应的错误透传。
func TestClient_ApiError(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "dnsZones") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	})
	_, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("expected status 403 in error, got: %v", err)
	}
}

// TestClient_AccessToken 验证 OAuth2 令牌获取与缓存。
func TestClient_AccessToken(t *testing.T) {
	var gotGrant, gotClientID string
	login := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		gotGrant = r.Form.Get("grant_type")
		gotClientID = r.Form.Get("client_id")
		if !strings.Contains(r.URL.Path, "/tenant/oauth2/v2.0/token") {
			t.Errorf("unexpected token path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}{AccessToken: "fresh-token", ExpiresIn: 3600})
	}))
	t.Cleanup(login.Close)

	mgmt := httptest.NewServer(http.HandlerFunc(defaultHandler))
	t.Cleanup(mgmt.Close)

	c := NewClient("sub", "tenant", "app", "secret",
		WithLoginBase(login.URL),
		WithManagementBase(mgmt.URL),
	)
	records, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("unexpected records: %+v", records)
	}
	if gotGrant != "client_credentials" || gotClientID != "app" {
		t.Errorf("unexpected token request: grant=%q client_id=%q", gotGrant, gotClientID)
	}
	if c.token != "fresh-token" {
		t.Errorf("expected cached token fresh-token, got %q", c.token)
	}

	// 缓存未过期时不应再请求登录端点
	login.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not refresh token when still valid")
		http.Error(w, "unexpected", http.StatusInternalServerError)
	})
	if _, err := c.GetRecords(t.Context(), "www.example.com", "AAAA"); err != nil {
		t.Fatalf("cached token path failed: %v", err)
	}
}

// TestClient_AccessTokenError 验证令牌请求失败时的错误处理。
func TestClient_AccessTokenError(t *testing.T) {
	login := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(login.Close)

	c := NewClient("sub", "tenant", "app", "secret", WithLoginBase(login.URL), WithManagementBase("http://127.0.0.1:1"))
	_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected 401 in error, got: %v", err)
	}
}

// TestHTTPStatusError_Error 验证错误字符串包含状态码与正文。
func TestHTTPStatusError_Error(t *testing.T) {
	t.Parallel()
	err := &httpStatusError{status: http.StatusBadRequest, body: "bad"}
	got := err.Error()
	if !strings.Contains(got, "400") || !strings.Contains(got, "bad") {
		t.Fatalf("Error() = %q", got)
	}
}

// TestIsNotFound 覆盖 404、非 404 与非 httpStatusError。
func TestIsNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "404", err: &httpStatusError{status: http.StatusNotFound}, want: true},
		{name: "403", err: &httpStatusError{status: http.StatusForbidden}, want: false},
		{name: "普通错误", err: errors.New("boom"), want: false},
		{name: "nil", err: nil, want: false},
		{name: "包装 404", err: fmt.Errorf("wrap: %w", &httpStatusError{status: http.StatusNotFound}), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isNotFound(tt.err); got != tt.want {
				t.Errorf("isNotFound() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAzureRecordType 验证空类型从 Azure type 字段回填。
func TestAzureRecordType(t *testing.T) {
	if got := azureRecordType(recordSet{Type: "Microsoft.Network/dnszones/CNAME"}, ""); got != "CNAME" {
		t.Errorf("got %q", got)
	}
	if got := azureRecordType(recordSet{Type: "TXT"}, "AAAA"); got != "AAAA" {
		t.Errorf("want override, got %q", got)
	}
	if got := azureRecordType(recordSet{Type: "MX"}, ""); got != "MX" {
		t.Errorf("got %q", got)
	}
}

// TestAppendAzureRecords 验证按类型展开记录集中的值。
func TestAppendAzureRecords(t *testing.T) {
	cname := "www.example.com"
	soa := "ns1.example.com"
	tests := []struct {
		name string
		typ  string
		rs   recordSet
		want []string
	}{
		{name: "AAAA", typ: "AAAA", rs: recordSet{Properties: recordSetProperties{TTL: 60, AAAARecords: []aaaaRecord{{IPv6Address: "2001:db8::1"}}}}, want: []string{"2001:db8::1"}},
		{name: "A", typ: "A", rs: recordSet{Properties: recordSetProperties{TTL: 60, ARecords: []aRecord{{IPv4Address: "192.0.2.1"}}}}, want: []string{"192.0.2.1"}},
		{name: "CNAME", typ: "CNAME", rs: recordSet{Properties: recordSetProperties{TTL: 60, CNAMERecord: &struct {
			CNAME string `json:"cname"`
		}{CNAME: cname}}}, want: []string{cname}},
		{name: "CNAME nil", typ: "CNAME", rs: recordSet{Properties: recordSetProperties{TTL: 60}}, want: nil},
		{name: "MX", typ: "MX", rs: recordSet{Properties: recordSetProperties{TTL: 60, MXRecords: []struct {
			Preference int    `json:"preference"`
			Exchange   string `json:"exchange"`
		}{{Preference: 10, Exchange: "mail.example.com"}}}}, want: []string{"10 mail.example.com"}},
		{name: "NS", typ: "NS", rs: recordSet{Properties: recordSetProperties{TTL: 60, NSRecords: []struct {
			NSDName string `json:"nsdname"`
		}{{NSDName: "ns1.example.com"}}}}, want: []string{"ns1.example.com"}},
		{name: "PTR", typ: "PTR", rs: recordSet{Properties: recordSetProperties{TTL: 60, PTRRecords: []struct {
			PTRDName string `json:"ptrdname"`
		}{{PTRDName: "host.example.com"}}}}, want: []string{"host.example.com"}},
		{name: "SRV", typ: "SRV", rs: recordSet{Properties: recordSetProperties{TTL: 60, SRVRecords: []struct {
			Priority int    `json:"priority"`
			Weight   int    `json:"weight"`
			Port     int    `json:"port"`
			Target   string `json:"target"`
		}{{Priority: 1, Weight: 2, Port: 443, Target: "sip.example.com"}}}}, want: []string{"1 2 443 sip.example.com"}},
		{name: "TXT", typ: "TXT", rs: recordSet{Properties: recordSetProperties{TTL: 60, TXTRecords: []struct {
			Value []string `json:"value"`
		}{{Value: []string{"v=spf1", " -all"}}}}}, want: []string{"v=spf1 -all"}},
		{name: "CAA", typ: "CAA", rs: recordSet{Properties: recordSetProperties{TTL: 60, CAARecords: []struct {
			Flags int    `json:"flags"`
			Tag   string `json:"tag"`
			Value string `json:"value"`
		}{{Flags: 0, Tag: "issue", Value: "letsencrypt.org"}}}}, want: []string{"0 issue letsencrypt.org"}},
		{name: "SOA", typ: "SOA", rs: recordSet{Properties: recordSetProperties{TTL: 60, SOARecord: &struct {
			Host string `json:"host"`
		}{Host: soa}}}, want: []string{soa}},
		{name: "SOA nil", typ: "SOA", rs: recordSet{Properties: recordSetProperties{TTL: 60}}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appendAzureRecords(nil, tt.rs, "www.example.com", "example.com", "www/AAAA", tt.typ)
			if len(got) != len(tt.want) {
				t.Fatalf("len=%d want %d (%v)", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i].Value != tt.want[i] || got[i].Type != tt.typ {
					t.Errorf("record[%d]=%+v want value %q type %s", i, got[i], tt.want[i], tt.typ)
				}
			}
		})
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	hc := &http.Client{}
	c := NewClient("sub", "tenant", "app", "secret", WithHTTPClient(hc))
	if c.httpClient != hc {
		t.Fatal("WithHTTPClient 未生效")
	}
}
