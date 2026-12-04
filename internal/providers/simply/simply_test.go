package simply

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// checkBasicAuth 校验请求带有正确的 Basic 认证。
func checkBasicAuth(t *testing.T, r *http.Request) {
	t.Helper()
	user, pass, ok := r.BasicAuth()
	if !ok || user != "S123" || pass != "test-key" {
		t.Errorf("unexpected basic auth: %q %q %v", user, pass, ok)
	}
}

// TestClient_GetRecords 验证 GetRecords 的路径、认证、类型过滤与名称还原。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkBasicAuth(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/my/products/example.com/dns/records/" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"records":[
			{"record_id":11,"name":"www","type":"AAAA","data":"2001:db8::1","ttl":600,"priority":0},
			{"record_id":12,"name":"@","type":"AAAA","data":"2001:db8::2","ttl":300,"priority":0},
			{"record_id":13,"name":"www","type":"A","data":"192.0.2.1","ttl":600,"priority":0}
		],"status":200}`)
	}))
	defer server.Close()

	client := NewClient("S123", "test-key", WithBaseURL(server.URL), WithHTTPClient(server.Client()))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d: %+v", len(records), records)
	}
	if records[0].ID != "11" || records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].Zone != "example.com" {
		t.Errorf("unexpected record[0]: %+v", records[0])
	}
	if records[1].Name != "example.com" || records[1].TTL != 300 {
		t.Errorf("unexpected record[1]: %+v", records[1])
	}
}

// TestClient_AddRecord 验证 AddRecord 发送 POST 与请求体（apex 使用 "@"）。
func TestClient_AddRecord(t *testing.T) {
	var got recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkBasicAuth(t, r)
		if r.Method != http.MethodPost || r.URL.Path != "/my/products/example.com/dns/records/" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, _ = io.WriteString(w, `{"record":{"id":99},"status":200}`)
	}))
	defer server.Close()

	client := NewClient("S123", "test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Name != "@" || got.Type != "AAAA" || got.Data != "2001:db8::1" || got.TTL != 600 {
		t.Errorf("unexpected body: %+v", got)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 发送 PUT 到记录 URL。
func TestClient_ModifyRecord(t *testing.T) {
	var got recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkBasicAuth(t, r)
		if r.Method != http.MethodPut || r.URL.Path != "/my/products/example.com/dns/records/42/" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, _ = io.WriteString(w, `{"status":200}`)
	}))
	defer server.Close()

	client := NewClient("S123", "test-key", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "42", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Name != "www" || got.Data != "2001:db8::2" {
		t.Errorf("unexpected body: %+v", got)
	}
}

// TestClient_ModifyRecord_NoID 验证缺少 ID 时直接报错而不发请求。
func TestClient_ModifyRecord_NoID(t *testing.T) {
	client := NewClient("S123", "test-key", WithBaseURL("http://127.0.0.1:0"))
	if err := client.ModifyRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com"}); err == nil {
		t.Fatal("expected error for missing ID")
	}
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com"}); err == nil {
		t.Fatal("expected error for missing ID")
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE 请求。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkBasicAuth(t, r)
		if r.Method != http.MethodDelete || r.URL.Path != "/my/products/example.com/dns/records/42/" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"status":200}`)
	}))
	defer server.Close()

	client := NewClient("S123", "test-key", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{ID: "42", Name: "www.example.com", Zone: "example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Invalid account authorization"}`)
	}))
	defer server.Close()

	client := NewClient("S123", "bad-key", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err == nil {
		t.Fatal("expected error, got nil")
	}
}
