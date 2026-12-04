package dreamhost

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient_GetRecords 验证 list 命令参数、zone/类型过滤及 ID 编码。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("key") != "test-key" || q.Get("cmd") != "dns-list_records" || q.Get("format") != "json" {
			t.Errorf("unexpected query: %v", q)
		}
		_, _ = io.WriteString(w, `{"result":"success","data":[
			{"account_id":"1","zone":"example.com","record":"www.example.com","type":"AAAA","value":"2001:db8::1","editable":"1"},
			{"account_id":"1","zone":"example.com","record":"example.com","type":"AAAA","value":"2001:db8::2","editable":"1"},
			{"account_id":"1","zone":"example.com","record":"www.example.com","type":"A","value":"192.0.2.1","editable":"1"},
			{"account_id":"1","zone":"other.org","record":"www.other.org","type":"AAAA","value":"2001:db8::9","editable":"1"}
		]}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d: %+v", len(records), records)
	}
	if records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].Zone != "example.com" {
		t.Errorf("unexpected record[0]: %+v", records[0])
	}
	if records[0].ID != "www.example.com|2001:db8::1" || records[0].ValueFromID() != "2001:db8::1" {
		t.Errorf("unexpected ID: %q", records[0].ID)
	}
}

// TestClient_AddRecord 验证 add 命令携带 AAAA 类型与值。
func TestClient_AddRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("cmd") != "dns-add_record" || q.Get("record") != "www.example.com" ||
			q.Get("type") != "AAAA" || q.Get("value") != "2001:db8::1" || q.Get("key") != "test-key" {
			t.Errorf("unexpected query: %v", q)
		}
		_, _ = io.WriteString(w, `{"result":"success","data":"record_added"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ModifyRecord 验证 Modify 先 add 新值再 remove 旧值（旧值取自 ID）。
func TestClient_ModifyRecord(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		calls = append(calls, q.Get("cmd")+" "+q.Get("value"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"result":"success","data":"ok"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"dns-add_record 2001:db8::2", "dns-remove_record 2001:db8::1"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Errorf("unexpected calls: %v, want %v", calls, want)
	}
}

// TestClient_ModifyRecord_NoOldValue 验证 ID 不含旧值时报错且不发请求。
func TestClient_ModifyRecord_NoOldValue(t *testing.T) {
	client := NewClient("test-key", WithBaseURL("http://127.0.0.1:0"))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Type: "AAAA", Value: "2001:db8::2"})
	if err == nil {
		t.Fatal("expected error")
	}
}

// TestClient_ModifyRecord_RemoveFails 验证删旧失败时回滚新建记录。
func TestClient_ModifyRecord_RemoveFails(t *testing.T) {
	var removed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		cmd, value := q.Get("cmd"), q.Get("value")
		switch {
		case cmd == "dns-add_record":
			_, _ = io.WriteString(w, `{"result":"success","data":"record_added"}`)
		case cmd == "dns-remove_record" && value == "2001:db8::1":
			_, _ = io.WriteString(w, `{"result":"error","data":"record_remove_failed"}`)
		case cmd == "dns-remove_record" && value == "2001:db8::2":
			removed = append(removed, value)
			_, _ = io.WriteString(w, `{"result":"success","data":"record_removed"}`)
		default:
			_, _ = io.WriteString(w, `{"result":"error","data":"unexpected"}`)
		}
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if len(removed) != 1 || removed[0] != "2001:db8::2" {
		t.Fatalf("expected rollback delete of new value 2001:db8::2, got %v", removed)
	}
}

// TestClient_GetRecords_SkipsNonEditable 验证不可编辑记录被过滤。
func TestClient_GetRecords_SkipsNonEditable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"result":"success","data":[
			{"zone":"example.com","record":"www.example.com","type":"AAAA","value":"2001:db8::1","editable":"1"},
			{"zone":"example.com","record":"locked.example.com","type":"AAAA","value":"2001:db8::9","editable":"0"}
		]}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Name != "www.example.com" {
		t.Fatalf("expected only editable record, got %+v", records)
	}
}

// TestClient_DeleteRecord 验证 remove 命令使用 ID 中的值。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("cmd") != "dns-remove_record" || q.Get("record") != "www.example.com" ||
			q.Get("type") != "AAAA" || q.Get("value") != "2001:db8::1" {
			t.Errorf("unexpected query: %v", q)
		}
		_, _ = io.WriteString(w, `{"result":"success","data":"record_removed"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Type: "AAAA",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证 result=error 时返回错误并带上 data 信息。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"result":"error","data":"invalid_key"}`)
	}))
	defer server.Close()

	client := NewClient("bad-key", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "invalid_key") {
		t.Fatalf("expected invalid_key error, got %v", err)
	}
}

// TestClient_RequestErrorRedactsKey 验证网络错误中不泄露 key 参数。
func TestClient_RequestErrorRedactsKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := server.URL
	server.Close() // 关闭后请求必然失败

	client := NewClient("super-secret", WithBaseURL(baseURL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Errorf("error leaks api key: %v", err)
	}
}
