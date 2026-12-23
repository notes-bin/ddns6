package domeneshop

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 校验 HTTP Basic 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "tok" || pass != "sec" {
			t.Errorf("unexpected basic auth")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		handle(w, r, body)
	}))
}

// newClient 创建指向测试服务的客户端。
func newClient(srv *httptest.Server) *Client {
	return NewClient("tok", "sec", WithBaseURL(srv.URL))
}

// TestClient_GetRecords 验证域名匹配、类型过滤与 apex。
func TestClient_GetRecords(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch r.URL.Path {
		case "/domains":
			_, _ = w.Write([]byte(`[{"id":7,"domain":"example.com"}]`))
		case "/domains/7/dns":
			_, _ = w.Write([]byte(`[
				{"id":1,"host":"www","ttl":600,"type":"AAAA","data":"2001:db8::1"},
				{"id":2,"host":"www","ttl":600,"type":"A","data":"192.0.2.1"},
				{"id":3,"host":"@","ttl":300,"type":"AAAA","data":"2001:db8::9"}
			]`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	records, err := newClient(server).GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA, got %+v", records)
	}
	if records[0].ID != "1" || records[0].Name != "www.example.com" {
		t.Errorf("record 0: %+v", records[0])
	}
	if records[1].Name != "example.com" {
		t.Errorf("apex: %+v", records[1])
	}
}

// TestClient_GetRecords_Errors 验证域名不存在与鉴权失败。
func TestClient_GetRecords_Errors(t *testing.T) {
	t.Run("not_found", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			_, _ = w.Write([]byte(`[]`))
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "domain not found") {
			t.Fatalf("expected not found, got %v", err)
		}
	})
	t.Run("unauthorized", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Error(w, `nope`, http.StatusUnauthorized)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "status 401") {
			t.Fatalf("expected 401, got %v", err)
		}
	})
}

// TestClient_CRUD 验证增改删路径与 TTL 规范。
func TestClient_CRUD(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.URL.Path == "/domains" {
			_, _ = w.Write([]byte(`[{"id":7,"domain":"example.com"}]`))
			return
		}
		var got dnsRecord
		if len(body) > 0 {
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/domains/7/dns":
			if got.Host != "@" || got.TTL != 60 || got.Type != "AAAA" {
				t.Errorf("add body %+v", got)
			}
		case r.Method == http.MethodPut && r.URL.Path == "/domains/7/dns/9":
			if got.Data != "2001:db8::2" {
				t.Errorf("modify body %+v", got)
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/domains/7/dns/9":
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	defer server.Close()
	client := newClient(server)
	if err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 1,
	}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "9", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	}); err != nil {
		t.Fatalf("modify: %v", err)
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "9", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// TestClient_ModifyDelete_RequireID 验证缺少记录 ID 时拒绝改删。
func TestClient_ModifyDelete_RequireID(t *testing.T) {
	c := NewClient("tok", "sec")
	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"}
	if err := c.ModifyRecord(t.Context(), rec); err == nil {
		t.Fatal("expected modify id error")
	}
	if err := c.DeleteRecord(t.Context(), rec); err == nil {
		t.Fatal("expected delete id error")
	}
}

// TestNormalizeTTL 验证 TTL 对齐到 60 秒倍数。
func TestNormalizeTTL(t *testing.T) {
	if got := normalizeTTL(1); got != 60 {
		t.Errorf("got %d", got)
	}
	if got := normalizeTTL(90); got != 120 {
		t.Errorf("got %d", got)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	c := NewClient("t", "s", WithHTTPClient(http.DefaultClient), WithBaseURL("http://example.invalid/"))
	if c.httpClient != http.DefaultClient || c.baseURL != "http://example.invalid" {
		t.Fatal("options not applied")
	}
}
