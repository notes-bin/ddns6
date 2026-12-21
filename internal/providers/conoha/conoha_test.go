package conoha

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// conohaServer 同时模拟 Identity API（/v2.0/tokens）与 DNS API（/v1/...）。
type conohaServer struct {
	*httptest.Server
	tokenCalls atomic.Int32
	expires    string        // 令牌到期时间（RFC3339）
	catalogURL func() string // serviceCatalog 中 DNS 服务的 publicURL；默认指向本服务
	handleDNS  func(w http.ResponseWriter, r *http.Request, body string)
}

// newConohaServer 创建模拟服务；DNS 请求须携带最新签发的令牌。
func newConohaServer(t *testing.T, handleDNS func(w http.ResponseWriter, r *http.Request, body string)) *conohaServer {
	t.Helper()
	s := &conohaServer{
		expires:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		handleDNS: handleDNS,
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v2.0/tokens" {
			n := s.tokenCalls.Add(1)
			var req struct {
				Auth struct {
					PasswordCredentials struct{ Username, Password string } `json:"passwordCredentials"`
					TenantID            string                              `json:"tenantId"`
				} `json:"auth"`
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Errorf("bad token request: %v", err)
			}
			if req.Auth.PasswordCredentials.Username != "user" || req.Auth.PasswordCredentials.Password != "pass" || req.Auth.TenantID != "tenant-1" {
				t.Errorf("unexpected credentials: %s", raw)
			}
			dnsURL := "http://" + r.Host
			if s.catalogURL != nil {
				dnsURL = s.catalogURL()
			}
			fmt.Fprintf(w, `{"access":{"token":{"id":"tok-%d","expires":%q},"serviceCatalog":[
				{"type":"compute","endpoints":[{"publicURL":"https://compute.example.test/v2"}]},
				{"type":"dns","endpoints":[{"publicURL":%q}]}]}}`, n, s.expires, dnsURL)
			return
		}
		if got, want := r.Header.Get("X-Auth-Token"), fmt.Sprintf("tok-%d", s.tokenCalls.Load()); got != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.handleDNS(w, r, string(raw))
	}))
	return s
}

// client 创建指向模拟服务的客户端（使用 serviceCatalog 端点发现）。
func (s *conohaServer) client(opts ...Option) *Client {
	return NewClient("user", "pass", "tenant-1", s.URL+"/v2.0", opts...)
}

// domainsOK 处理域名查询路由（仅 example.com. 存在）；已处理返回 true。
func domainsOK(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/v1/domains" {
		name := r.URL.Query().Get("name")
		if name == "example.com." {
			_, _ = w.Write([]byte(`{"domains":[{"id":"dom-1","name":"example.com."}]}`))
		} else {
			_, _ = w.Write([]byte(`{"domains":[]}`))
		}
		return true
	}
	return false
}

// TestClient_GetRecords 验证令牌换取、域名探测（逐级回退）、记录解析与类型过滤。
func TestClient_GetRecords(t *testing.T) {
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		if r.URL.Path != "/v1/domains/dom-1/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"records":[
			{"id":"r1","name":"www.example.com.","type":"AAAA","data":"2001:db8::1","ttl":600},
			{"id":"r2","name":"example.com.","type":"AAAA","data":"2001:db8::2","ttl":300},
			{"id":"r3","name":"www.example.com.","type":"A","data":"192.0.2.1","ttl":600}]}`))
	})
	defer server.Close()

	records, err := server.client().GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if r := records[0]; r.ID != "r1" || r.Name != "www.example.com" || r.Zone != "example.com" || r.Value != "2001:db8::1" || r.TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", r)
	}
	if records[1].Name != "example.com" {
		t.Errorf("unexpected apex name: %q", records[1].Name)
	}
}

// TestClient_AddRecord 验证 POST 请求体（带尾点的完整记录名）与域名 ID 缓存。
func TestClient_AddRecord(t *testing.T) {
	var gotBody recordBody
	var domainLookups atomic.Int32
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if r.URL.Path == "/v1/domains" {
			domainLookups.Add(1)
		}
		if domainsOK(w, r) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/domains/dom-1/records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.Unmarshal([]byte(body), &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"new"}`))
	})
	defer server.Close()

	client := server.client()
	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600}
	for range 2 {
		if err := client.AddRecord(t.Context(), rec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if gotBody != (recordBody{Name: "www.example.com.", Type: "AAAA", Data: "2001:db8::1", TTL: 600}) {
		t.Errorf("unexpected body: %+v", gotBody)
	}
	if n := server.tokenCalls.Load(); n != 1 {
		t.Errorf("token should be reused, got %d token requests", n)
	}
	if n := domainLookups.Load(); n != 1 {
		t.Errorf("zone id should be cached, got %d lookups", n)
	}
}

// TestClient_AddRecord_Apex 验证 apex 记录名为根域加尾点。
func TestClient_AddRecord_Apex(t *testing.T) {
	var gotBody recordBody
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if domainsOK(w, r) {
			return
		}
		_ = json.Unmarshal([]byte(body), &gotBody)
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()

	err := server.client().AddRecord(t.Context(), ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "example.com." || gotBody.TTL != ddns.DefaultTTL {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_ModifyRecord 验证 PUT 路径与请求体。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody recordBody
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if domainsOK(w, r) {
			return
		}
		if r.Method != http.MethodPut || r.URL.Path != "/v1/domains/dom-1/records/r1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.Unmarshal([]byte(body), &gotBody)
		_, _ = w.Write([]byte(`{"id":"r1"}`))
	})
	defer server.Close()

	err := server.client().ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "r1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody != (recordBody{Name: "www.example.com.", Type: "AAAA", Data: "2001:db8::2", TTL: 300}) {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_DeleteRecord 验证 DELETE 路径。
func TestClient_DeleteRecord(t *testing.T) {
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/domains/dom-1/records/r1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	})
	defer server.Close()

	err := server.client().DeleteRecord(t.Context(), ddns.RecordInfo{ID: "r1", Name: "www.example.com", Zone: "example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_TokenRefresh 验证令牌过期后重新换取，以及 401 时作废令牌并重试一次。
func TestClient_TokenRefresh(t *testing.T) {
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	defer server.Close()
	server.expires = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) // 签发即过期

	client := server.client()
	for range 2 {
		if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if n := server.tokenCalls.Load(); n < 2 {
		t.Errorf("expired token should be re-issued, got %d token requests", n)
	}

	// 401 重试：令牌未过期，但服务端已使其失效
	server.expires = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	client = server.client()
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	before := server.tokenCalls.Load()
	client.mu.Lock()
	client.token = "stale-token"
	client.mu.Unlock()
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error after 401 retry: %v", err)
	}
	if server.tokenCalls.Load() != before+1 {
		t.Errorf("expected exactly one re-auth after 401, before=%d after=%d", before, server.tokenCalls.Load())
	}
}

// TestClient_WithBaseURL 验证 WithBaseURL 覆盖 serviceCatalog 端点。
func TestClient_WithBaseURL(t *testing.T) {
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	defer server.Close()
	server.catalogURL = func() string { return "https://dns-service.invalid.example" } // 若被使用则请求必然失败

	if _, err := server.client(WithBaseURL(server.URL)).GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestFindDNSEndpoint 验证端点发现：优先 type=dns，其次 publicURL 前缀。
func TestFindDNSEndpoint(t *testing.T) {
	var byType, byPrefix, none tokenResponse
	if err := json.Unmarshal([]byte(`{"access":{"serviceCatalog":[
		{"type":"object-store","endpoints":[{"publicURL":"https://object-storage.tyo1.conoha.io/v1"}]},
		{"type":"dns","endpoints":[{"publicURL":"https://dns.example.test/"}]}]}}`), &byType); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"access":{"serviceCatalog":[
		{"type":"other","endpoints":[{"publicURL":"https://dns-service.tyo1.conoha.io"}]}]}}`), &byPrefix); err != nil {
		t.Fatal(err)
	}
	if got := findDNSEndpoint(byType); got != "https://dns.example.test" {
		t.Errorf("by type: got %q", got)
	}
	if got := findDNSEndpoint(byPrefix); got != "https://dns-service.tyo1.conoha.io" {
		t.Errorf("by prefix: got %q", got)
	}
	if got := findDNSEndpoint(none); got != "" {
		t.Errorf("none: got %q", got)
	}
}

// TestClient_GetRecords_Pagination 验证记录列表按 limit/offset 翻页。
func TestClient_GetRecords_Pagination(t *testing.T) {
	var offsets []string
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		if r.URL.Path != "/v1/domains/dom-1/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		offsets = append(offsets, r.URL.Query().Get("offset"))
		if r.URL.RawQuery == "" {
			var b strings.Builder
			b.WriteString(`{"total_count":101,"records":[`)
			for i := range 100 {
				if i > 0 {
					b.WriteByte(',')
				}
				fmt.Fprintf(&b, `{"id":"r%d","name":"h%d.example.com.","type":"AAAA","data":"2001:db8::1","ttl":600}`, i, i)
			}
			b.WriteString(`]}`)
			_, _ = w.Write([]byte(b.String()))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":101,"records":[{"uuid":"r100","name":"last.example.com.","type":"AAAA","data":"2001:db8::2","ttl":600}]}`))
	})
	defer server.Close()

	records, err := server.client().GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(offsets) != 2 || offsets[0] != "" || offsets[1] != "100" {
		t.Fatalf("offsets = %v", offsets)
	}
	if len(records) != 101 {
		t.Fatalf("got %d records, want 101", len(records))
	}
	if records[100].ID != "r100" {
		t.Fatalf("VPS3 uuid id = %q", records[100].ID)
	}
}

// TestClient_GetRecords_VPS2FullZone 验证 VPS2 一次返回全量时即使 ≥100 条也不翻页。
func TestClient_GetRecords_VPS2FullZone(t *testing.T) {
	var calls int
	server := newConohaServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if domainsOK(w, r) {
			return
		}
		if r.URL.Path != "/v1/domains/dom-1/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("VPS2 list should not send pagination query, got %s", r.URL.RawQuery)
		}
		calls++
		var b strings.Builder
		b.WriteString(`{"records":[`)
		for i := range 101 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":"r%d","name":"h%d.example.com.","type":"AAAA","data":"2001:db8::1","ttl":600}`, i, i)
		}
		b.WriteString(`]}`)
		_, _ = w.Write([]byte(b.String()))
	})
	defer server.Close()

	records, err := server.client().GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("VPS2 list calls = %d, want 1", calls)
	}
	if len(records) != 101 {
		t.Fatalf("got %d records, want 101", len(records))
	}
}

// TestClient_IdentityError 验证 Identity 认证失败的错误透传。
func TestClient_IdentityError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad credentials"}}`))
	}))
	defer server.Close()

	client := NewClient("user", "bad", "tenant-1", server.URL+"/v2.0")
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("expected identity error, got %v", err)
	}
}

// TestClient_ZoneNotFound 验证所有候选 zone 均不存在时返回错误。
func TestClient_ZoneNotFound(t *testing.T) {
	server := newConohaServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = w.Write([]byte(`{"domains":[]}`))
	})
	defer server.Close()

	if _, err := server.client().GetRecords(t.Context(), "www.other.org", "AAAA"); err == nil {
		t.Fatal("expected zone not found error")
	}
}

// TestAPIError_Error 验证错误字符串包含状态码。
func TestAPIError_Error(t *testing.T) {
	err := &apiError{Status: http.StatusUnauthorized, Body: "denied"}
	if got := err.Error(); !strings.Contains(got, "401") || !strings.Contains(got, "denied") {
		t.Fatalf("Error() = %q", got)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	hc := &http.Client{}
	c := NewClient("user", "pass", "tenant", "http://identity.example/v2.0", WithHTTPClient(hc))
	if c.httpClient != hc {
		t.Fatal("WithHTTPClient 未生效")
	}
}
