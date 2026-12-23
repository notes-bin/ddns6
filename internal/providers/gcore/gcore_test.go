package gcore

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 校验 Authorization: apikey 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "apikey test-key" {
			t.Errorf("unexpected auth: %s", r.Header.Get("Authorization"))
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
	return NewClient("test-key", WithBaseURL(srv.URL))
}

// TestNormalizeAuthorization 验证 apikey 前缀补全。
func TestNormalizeAuthorization(t *testing.T) {
	if got := normalizeAuthorization("abc"); got != "apikey abc" {
		t.Errorf("got %q", got)
	}
	if got := normalizeAuthorization("APIKey abc"); got != "APIKey abc" {
		t.Errorf("got %q", got)
	}
}

// TestClient_GetRecords 验证 zone 探测、分页与类型过滤。
func TestClient_GetRecords(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch {
		case r.URL.Path == "/zones/www.example.com":
			http.NotFound(w, r)
		case r.URL.Path == "/zones/example.com" && !strings.Contains(r.URL.Path, "rrsets"):
			_, _ = w.Write([]byte(`{"name":"example.com"}`))
		case strings.HasPrefix(r.URL.Path, "/zones/example.com/rrsets"):
			if r.URL.Query().Get("offset") == "100" {
				_, _ = w.Write([]byte(`{"rrsets":[{"name":"example.com","type":"AAAA","ttl":300,"resource_records":[{"content":["2001:db8::9"],"enabled":true}]}],"total_amount":2}`))
				return
			}
			_, _ = w.Write([]byte(`{"rrsets":[
				{"name":"www.example.com","type":"AAAA","ttl":600,"resource_records":[{"content":["2001:db8::1"],"enabled":true},{"content":["2001:db8::8"],"enabled":false}]},
				{"name":"www.example.com","type":"A","ttl":600,"resource_records":[{"content":["192.0.2.1"],"enabled":true}]}
			],"total_amount":3}`))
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
	if records[0].Value != "2001:db8::1" || records[1].Name != "example.com" {
		t.Errorf("unexpected records: %+v", records)
	}
}

// TestClient_GetRecords_Errors 验证鉴权失败不降级为 zone not found。
func TestClient_GetRecords_Errors(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		http.Error(w, `{"error":"invalid"}`, http.StatusUnauthorized)
	})
	defer server.Close()
	_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("expected 401, got %v", err)
	}
}

// TestClient_AddModifyDelete 验证 RRset 创建、读改写保留兄弟值/meta，以及删光后 DELETE。
func TestClient_AddModifyDelete(t *testing.T) {
	exists := false
	var stored rrset
	var lastPut rrsetWrite
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones/example.com/www.example.com/AAAA":
			if !exists {
				http.NotFound(w, r)
				return
			}
			payload, err := json.Marshal(stored)
			if err != nil {
				t.Fatalf("marshal stored: %v", err)
			}
			_, _ = w.Write(payload)
		case r.Method == http.MethodPost && r.URL.Path == "/zones/example.com/www.example.com/AAAA":
			var got rrsetWrite
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(got.ResourceRecords) != 1 || recordContent(got.ResourceRecords[0]) != "2001:db8::1" {
				t.Errorf("create records = %+v", got)
			}
			exists = true
			stored = rrset{
				Name: "www.example.com", Type: "AAAA", TTL: 600,
				ResourceRecords: []resourceRecord{
					{Content: []any{"2001:db8::1"}, Enabled: new(true)},
					{Content: []any{"2001:db8::3"}, Enabled: new(true)},
					{Content: []any{"2001:db8::9"}, Enabled: new(false)},
				},
				Meta:    map[string]any{"geodns_link": "cdn"},
				Pickers: []map[string]any{{"type": "geodns"}},
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPut && r.URL.Path == "/zones/example.com/www.example.com/AAAA":
			if err := json.Unmarshal(body, &lastPut); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			stored.ResourceRecords = lastPut.ResourceRecords
			stored.TTL = lastPut.TTL
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/example.com/www.example.com/AAAA":
			exists = false
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newClient(server)
	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600}
	if err := client.AddRecord(t.Context(), rec); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|AAAA|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	}); err != nil {
		t.Fatalf("modify: %v", err)
	}
	if lastPut.Meta["geodns_link"] != "cdn" || len(lastPut.Pickers) != 1 {
		t.Fatalf("put lost meta/pickers: %+v", lastPut)
	}
	gotVals := recordValues(lastPut.ResourceRecords)
	if !containsAll(gotVals, "2001:db8::2", "2001:db8::3", "2001:db8::9") || containsAll(gotVals, "2001:db8::1") {
		t.Fatalf("modify values = %v", gotVals)
	}
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|AAAA|2001:db8::3", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	}); err != nil {
		t.Fatalf("modify sibling: %v", err)
	}
	gotVals = recordValues(lastPut.ResourceRecords)
	if len(gotVals) != 2 || !containsAll(gotVals, "2001:db8::2", "2001:db8::9") {
		t.Fatalf("dedup values = %v", gotVals)
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|AAAA|2001:db8::2", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	}); err != nil {
		t.Fatalf("delete remain: %v", err)
	}
	gotVals = recordValues(lastPut.ResourceRecords)
	if len(gotVals) != 1 || gotVals[0] != "2001:db8::9" {
		t.Fatalf("remain disabled = %v", gotVals)
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|AAAA|2001:db8::9", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::9",
	}); err != nil {
		t.Fatalf("delete last: %v", err)
	}
	if exists {
		t.Fatal("expected rrset deleted")
	}
	if err := client.DeleteRecord(t.Context(), rec); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
}

// recordValues 取出 RRset 中各条记录的 content。
func recordValues(recs []resourceRecord) []string {
	out := make([]string, 0, len(recs))
	for _, rec := range recs {
		out = append(out, recordContent(rec))
	}
	return out
}

// containsAll 判断 values 是否包含全部 want。
func containsAll(values []string, want ...string) bool {
	for _, w := range want {
		if !slices.Contains(values, w) {
			return false
		}
	}
	return true
}

// TestHelpers 覆盖值替换辅助函数。
func TestHelpers(t *testing.T) {
	got := replaceValue([]string{"a", "b"}, "a", "c")
	if len(got) != 2 || got[0] != "c" {
		t.Errorf("replace = %v", got)
	}
	got = replaceValue([]string{"a"}, "z", "c")
	if len(got) != 2 {
		t.Errorf("append = %v", got)
	}
	got = replaceValue([]string{"old1", "old2"}, "old2", "new")
	got = replaceValue(got, "old1", "new")
	if len(got) != 1 || got[0] != "new" {
		t.Errorf("dedup = %v", got)
	}
	got = removeValue([]string{"a", "b"}, "a")
	if len(got) != 1 || got[0] != "b" {
		t.Errorf("remove = %v", got)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	c := NewClient("k", WithHTTPClient(http.DefaultClient), WithBaseURL("http://example.invalid/"))
	if c.httpClient != http.DefaultClient || c.baseURL != "http://example.invalid" {
		t.Fatalf("options not applied")
	}
}
