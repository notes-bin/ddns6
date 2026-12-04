package servercow

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// fakeServer 是带状态的 Servercow 模拟服务：记录集列表 + 收到的写请求。
type fakeServer struct {
	mu     sync.Mutex
	list   string   // GET 返回的 JSON
	writes []string // 形如 "POST {body}" / "DELETE {body}"
}

// newFakeServer 启动模拟服务并校验认证头与路径。
func newFakeServer(t *testing.T, list string) (*fakeServer, *httptest.Server) {
	t.Helper()
	f := &fakeServer{list: list}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Username") != "user" || r.Header.Get("X-Auth-Password") != "pass" {
			t.Errorf("missing or invalid auth headers: %v", r.Header)
		}
		if r.URL.Path != "/example.com" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, f.list)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, r.Method+" "+string(body))
		_, _ = io.WriteString(w, `{"message":"ok"}`)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// TestClient_GetRecords 验证记录集展开、类型过滤与 ID 编码（含多值数组与 apex）。
func TestClient_GetRecords(t *testing.T) {
	_, srv := newFakeServer(t, `[
		{"name":"www","ttl":600,"type":"AAAA","content":"2001:db8::1"},
		{"name":"","ttl":300,"type":"AAAA","content":["2001:db8::2","2001:db8::3"]},
		{"name":"www","ttl":600,"type":"A","content":"192.0.2.1"}
	]`)

	client := NewClient("user", "pass", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d: %+v", len(records), records)
	}
	if records[0].Name != "www.example.com" || records[0].ID != "www.example.com|2001:db8::1" || records[0].TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", records[0])
	}
	if records[1].Name != "example.com" || records[2].Value != "2001:db8::3" {
		t.Errorf("unexpected apex records: %+v", records[1:])
	}
}

// TestClient_AddRecord_New 验证无现有记录时 POST 单值字符串 content。
func TestClient_AddRecord_New(t *testing.T) {
	f, srv := newFakeServer(t, `[]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 1 {
		t.Fatalf("expected 1 write, got %v", f.writes)
	}
	method, body, _ := strings.Cut(f.writes[0], " ")
	if method != http.MethodPost {
		t.Errorf("expected POST, got %s", method)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["name"] != "www" || got["type"] != "AAAA" || got["content"] != "2001:db8::1" || got["ttl"] != float64(600) {
		t.Errorf("unexpected body: %s", body)
	}
}

// TestClient_AddRecord_Apex 验证 apex 记录名为空字符串。
func TestClient_AddRecord_Apex(t *testing.T) {
	f, srv := newFakeServer(t, `[]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 1 || !strings.Contains(f.writes[0], `"name":""`) {
		t.Errorf("unexpected writes: %v", f.writes)
	}
}

// TestClient_AddRecord_Merge 验证已有其它值时合并为数组；值已存在时不写。
func TestClient_AddRecord_Merge(t *testing.T) {
	f, srv := newFakeServer(t, `[{"name":"www","ttl":600,"type":"AAAA","content":"2001:db8::1"}]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600}
	if err := client.AddRecord(t.Context(), rec); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 1 || !strings.Contains(f.writes[0], `"content":["2001:db8::1","2001:db8::2"]`) {
		t.Fatalf("unexpected writes: %v", f.writes)
	}

	f.writes = nil
	rec.Value = "2001:db8::1"
	if err := client.AddRecord(t.Context(), rec); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 0 {
		t.Errorf("expected no write for existing value, got %v", f.writes)
	}
}

// TestClient_ModifyRecord 验证旧值被替换而其它值保留。
func TestClient_ModifyRecord(t *testing.T) {
	f, srv := newFakeServer(t, `[{"name":"www","ttl":600,"type":"AAAA","content":["2001:db8::1","2001:db8::9"]}]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com",
		Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 1 || !strings.HasPrefix(f.writes[0], "POST ") ||
		!strings.Contains(f.writes[0], `"content":["2001:db8::9","2001:db8::2"]`) {
		t.Errorf("unexpected writes: %v", f.writes)
	}
}

// TestClient_DeleteRecord_Last 验证删除最后一个值时发送 DELETE（name+type，无 content）。
func TestClient_DeleteRecord_Last(t *testing.T) {
	f, srv := newFakeServer(t, `[{"name":"www","ttl":600,"type":"AAAA","content":"2001:db8::1"}]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := `DELETE {"type":"AAAA","name":"www"}`
	if len(f.writes) != 1 || f.writes[0] != want {
		t.Errorf("unexpected writes: %v, want %s", f.writes, want)
	}
}

// TestClient_DeleteRecord_Partial 验证仍有剩余值时用 POST 写回而非 DELETE。
func TestClient_DeleteRecord_Partial(t *testing.T) {
	f, srv := newFakeServer(t, `[{"name":"www","ttl":600,"type":"AAAA","content":["2001:db8::1","2001:db8::2"]}]`)
	client := NewClient("user", "pass", WithBaseURL(srv.URL))

	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.writes) != 1 || !strings.HasPrefix(f.writes[0], "POST ") || !strings.Contains(f.writes[0], `"content":"2001:db8::2"`) {
		t.Errorf("unexpected writes: %v", f.writes)
	}
}

// TestClient_APIError 验证 HTTP 非 2xx 与 200 + error 字段两种错误。
func TestClient_APIError(t *testing.T) {
	t.Run("http status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		client := NewClient("user", "bad", WithBaseURL(srv.URL))
		if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("error field", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"error":"no such domain in user context"}`)
		}))
		defer srv.Close()
		client := NewClient("user", "pass", WithBaseURL(srv.URL))
		_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "no such domain") {
			t.Fatalf("expected no such domain error, got %v", err)
		}
	})
}
