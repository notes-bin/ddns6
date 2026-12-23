package spaceship

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 校验 X-API-Key / X-API-Secret 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "key" || r.Header.Get("X-API-Secret") != "secret" {
			t.Errorf("missing spaceship auth headers")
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
	return NewClient("key", "secret", WithBaseURL(srv.URL))
}

// TestClient_GetRecords 验证探测、分页、类型过滤与 apex。
func TestClient_GetRecords(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if !strings.HasPrefix(r.URL.Path, "/dns/records/") {
			http.NotFound(w, r)
			return
		}
		domain := strings.TrimPrefix(r.URL.Path, "/dns/records/")
		if domain != "example.com" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("take") == "1" {
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
			return
		}
		if r.URL.Query().Get("skip") == "500" {
			_, _ = w.Write([]byte(`{"items":[{"type":"AAAA","name":"@","ttl":300,"address":"2001:db8::9"}],"total":3}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[
			{"type":"AAAA","name":"www","ttl":600,"address":"2001:db8::1"},
			{"type":"A","name":"www","ttl":600,"address":"192.0.2.1"}
		],"total":3}`))
	})
	defer server.Close()

	records, err := newClient(server).GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA, got %+v", records)
	}
	if records[0].Name != "www.example.com" || records[1].Name != "example.com" {
		t.Errorf("unexpected names: %+v", records)
	}
}

// TestClient_GetRecords_Unauthorized 验证 401 立即返回。
func TestClient_GetRecords_Unauthorized(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		http.Error(w, `{"detail":"unauthorized"}`, http.StatusUnauthorized)
	})
	defer server.Close()
	_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("expected 401, got %v", err)
	}
}

// TestClient_AddModifyDelete 验证 PUT/DELETE 请求体与 TTL 钳制。
func TestClient_AddModifyDelete(t *testing.T) {
	var methods []string
	var deleted []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		methods = append(methods, r.Method)
		if r.URL.Path != "/dns/records/example.com" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodPut:
			var got saveBody
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !got.Force || len(got.Items) != 1 || got.Items[0].Address == "" {
				t.Errorf("unexpected put body: %+v", got)
			}
			if got.Items[0].Address == "2001:db8::1" && got.Items[0].TTL != 3600 {
				t.Errorf("expected TTL clamped to 3600, got %d", got.Items[0].TTL)
			}
		case http.MethodDelete:
			var got []dnsRecord
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(got) != 1 || got[0].Name != "www" || got[0].Address == "" || got[0].TTL != 0 {
				t.Errorf("unexpected delete body: %+v", got)
			}
			deleted = append(deleted, got[0].Address)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	defer server.Close()
	client := newClient(server)
	if err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 7200,
	}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www|AAAA|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	}); err != nil {
		t.Fatalf("modify: %v", err)
	}
	if len(methods) < 3 || methods[1] != http.MethodPut || methods[2] != http.MethodDelete {
		t.Fatalf("modify should PUT then DELETE, methods=%v", methods)
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(deleted) != 2 || deleted[0] != "2001:db8::1" || deleted[1] != "2001:db8::2" {
		t.Errorf("deleted addresses = %v", deleted)
	}
}

// TestHelpers 覆盖 TTL 与内容提取。
func TestHelpers(t *testing.T) {
	if clampTTL(0) != 600 || clampTTL(10) != 60 || clampTTL(7200) != 3600 {
		t.Fatalf("clampTTL")
	}
	if recordContent(dnsRecord{Type: "TXT", Value: "x"}) != "x" {
		t.Fatal("txt")
	}
	if recordContent(dnsRecord{Type: "CNAME", CName: "a.example.com"}) != "a.example.com" {
		t.Fatal("cname")
	}
	if fqdn("example.com", "@") != "example.com" {
		t.Fatal("apex")
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	c := NewClient("k", "s", WithHTTPClient(http.DefaultClient), WithBaseURL("http://example.invalid/"))
	if c.httpClient != http.DefaultClient || c.baseURL != "http://example.invalid" {
		t.Fatal("options not applied")
	}
}
