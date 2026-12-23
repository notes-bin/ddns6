package dynu

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 校验请求头 API-Key 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("API-Key") != "dynu-key" {
			t.Errorf("missing API-Key")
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
	return NewClient("dynu-key", WithBaseURL(srv.URL))
}

// TestClient_GetRecords 验证 getroot、类型过滤与 apex。
func TestClient_GetRecords(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch r.URL.Path {
		case "/dns/getroot/www.example.com":
			_, _ = w.Write([]byte(`{"statusCode":200,"id":11,"domainName":"example.com","hostname":"www.example.com","node":"www"}`))
		case "/dns/11/record":
			_, _ = w.Write([]byte(`{"statusCode":200,"dnsRecords":[
				{"id":1,"nodeName":"www","hostname":"www.example.com","recordType":"AAAA","ttl":600,"state":true,"ipv6Address":"2001:db8::1"},
				{"id":2,"nodeName":"www","recordType":"A","ttl":600,"ipv4Address":"192.0.2.1"},
				{"id":3,"nodeName":"","hostname":"example.com","recordType":"AAAA","ttl":300,"ipv6Address":"2001:db8::9"}
			]}`))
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
	if records[0].ID != "1" || records[0].Value != "2001:db8::1" {
		t.Errorf("record 0: %+v", records[0])
	}
	if records[1].Name != "example.com" {
		t.Errorf("apex: %+v", records[1])
	}
}

// TestClient_GetRecords_BodyStatus 验证 HTTP 200 但业务 statusCode 失败。
func TestClient_GetRecords_BodyStatus(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		_, _ = w.Write([]byte(`{"statusCode":401,"message":"Unauthorized","type":"Authentication Exception"}`))
	})
	defer server.Close()
	_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("expected 401, got %v", err)
	}
}

// TestClient_CRUD 验证 apex nodeName 为空、更新走 POST。
func TestClient_CRUD(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if strings.HasPrefix(r.URL.Path, "/dns/getroot/") {
			_, _ = w.Write([]byte(`{"statusCode":200,"id":11,"domainName":"example.com"}`))
			return
		}
		var got dnsRecord
		if len(body) > 0 {
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/dns/11/record":
			if got.NodeName != "" || got.IPv6Address != "2001:db8::1" || !got.State {
				t.Errorf("add body %+v", got)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/dns/11/record/5":
			if got.IPv6Address != "2001:db8::2" || got.NodeName != "www" {
				t.Errorf("modify body %+v", got)
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/dns/11/record/5":
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"statusCode":200}`))
	})
	defer server.Close()
	client := newClient(server)
	if err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "5", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	}); err != nil {
		t.Fatalf("modify: %v", err)
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "5", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// TestClient_ModifyDelete_RequireID 验证缺少记录 ID 时拒绝改删。
func TestClient_ModifyDelete_RequireID(t *testing.T) {
	c := NewClient("dynu-key")
	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"}
	if err := c.ModifyRecord(t.Context(), rec); err == nil {
		t.Fatal("expected modify id error")
	}
	if err := c.DeleteRecord(t.Context(), rec); err == nil {
		t.Fatal("expected delete id error")
	}
}

// TestRecordValue 覆盖不同类型取值。
func TestRecordValue(t *testing.T) {
	if recordValue(dnsRecord{RecordType: "A", IPv4Address: "192.0.2.1"}) != "192.0.2.1" {
		t.Fatal("a")
	}
	if recordValue(dnsRecord{RecordType: "TXT", TextData: "v"}) != "v" {
		t.Fatal("txt")
	}
	if recordValue(dnsRecord{RecordType: "CNAME", Host: "x"}) != "x" {
		t.Fatal("cname")
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	c := NewClient("k", WithHTTPClient(http.DefaultClient), WithBaseURL("http://example.invalid/"))
	if c.httpClient != http.DefaultClient || c.baseURL != "http://example.invalid" {
		t.Fatal("options not applied")
	}
}
