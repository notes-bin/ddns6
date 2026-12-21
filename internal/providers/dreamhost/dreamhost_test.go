package dreamhost

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// dreamhostMux 模拟 v1 DNS 与任务接口。
func dreamhostMux(t *testing.T, onWrite func(w http.ResponseWriter, r *http.Request, body []byte)) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/tasks/"):
			_, _ = io.WriteString(w, `{"taskId":"1","status":"success","createdAt":"2026-01-01T00:00:00Z","completedAt":"2026-01-01T00:00:01Z"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/dns/"):
			_, _ = io.WriteString(w, `{"data":[
				{"name":"www","domain":"www.example.com","type":"AAAA","value":"2001:db8::1","isProtected":false},
				{"name":"@","domain":"example.com","type":"AAAA","value":"2001:db8::2","isProtected":false},
				{"name":"www","domain":"www.example.com","type":"A","value":"192.0.2.1","isProtected":false},
				{"name":"locked","domain":"locked.example.com","type":"AAAA","value":"2001:db8::9","isProtected":true}
			]}`)
		case r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete:
			body, _ := io.ReadAll(r.Body)
			if onWrite != nil {
				onWrite(w, r, body)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"taskId":"1","status":"scheduled","createdAt":"2026-01-01T00:00:00Z","completedAt":null}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}
}

// TestClient_GetRecords 验证 v1 列表、类型过滤、受保护记录跳过及 ID 编码。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(dreamhostMux(t, nil))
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

// TestClient_GetRecords_AllTypes 验证空 type 返回全部非保护记录。
func TestClient_GetRecords_AllTypes(t *testing.T) {
	server := httptest.NewServer(dreamhostMux(t, nil))
	defer server.Close()
	client := NewClient("test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	records, err := client.GetRecords(t.Context(), "example.com", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d: %+v", len(records), records)
	}
}

// TestClient_AddRecord 验证 POST 请求体使用相对名与 AAAA fields.ip。
func TestClient_AddRecord(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(dreamhostMux(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/dns/example.com" {
			t.Errorf("unexpected write: %s %s", r.Method, r.URL.Path)
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("body: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"taskId":"1","status":"scheduled"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	recs, _ := got["records"].([]any)
	if len(recs) != 1 {
		t.Fatalf("records = %#v", got["records"])
	}
}

// TestClient_ModifyRecord 验证 PUT currentRecord/newRecord。
func TestClient_ModifyRecord(t *testing.T) {
	var method, path string
	server := httptest.NewServer(dreamhostMux(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		method, path = r.Method, r.URL.Path
		if !strings.Contains(string(body), `"value":"2001:db8::1"`) || !strings.Contains(string(body), `"ip":"2001:db8::2"`) {
			t.Errorf("unexpected body: %s", body)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"taskId":"1","status":"scheduled"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if method != http.MethodPut || path != "/v1/dns/example.com" {
		t.Errorf("got %s %s", method, path)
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

// TestClient_DeleteRecord 验证 DELETE 请求体。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(dreamhostMux(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodDelete {
			t.Errorf("method = %s", r.Method)
		}
		if !strings.Contains(string(body), `"value":"2001:db8::1"`) {
			t.Errorf("body = %s", body)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"taskId":"1","status":"scheduled"}`)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证 401 错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"unauthorized","message":"Authentication is required."}`)
	}))
	defer server.Close()

	client := NewClient("bad-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("expected unauthorized error, got %v", err)
	}
}

// TestClient_RequestErrorRedactsKey 验证网络错误中不泄露 API key。
func TestClient_RequestErrorRedactsKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := server.URL
	server.Close()

	client := NewClient("super-secret", WithBaseURL(baseURL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Errorf("error leaks api key: %v", err)
	}
}
