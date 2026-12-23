package dpi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestClient 创建指向 mock 服务器的客户端，并自动 ParseForm。
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return NewClient("id,key", WithBaseURL(server.URL))
}

// TestClient_GetRecords 验证 Record.List 解析与认证参数。
func TestClient_GetRecords(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.PostFormValue("login_token"), "id,key") {
			t.Error("missing login_token")
		}
		if !strings.HasSuffix(r.URL.Path, "/Record.List") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"status":{"code":"1","message":"success"},"records":[{"id":"1","name":"www","type":"AAAA","value":"2001:db8::1","ttl":"600"}]}`))
	})
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].ID != "1" {
		t.Fatalf("unexpected records: %+v", records)
	}
}

// TestClient_GetRecords_MultiPartTLD 验证多段 TLD 根域整段作为 domain。
func TestClient_GetRecords_MultiPartTLD(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.PostFormValue("domain"); got != "example.co.uk" {
			t.Errorf("domain = %q, want example.co.uk", got)
		}
		if r.PostFormValue("sub_domain") != "" {
			t.Errorf("sub_domain should be empty, got %q", r.PostFormValue("sub_domain"))
		}
		_, _ = w.Write([]byte(`{"status":{"code":"1","message":"success"},"records":[{"id":"2","name":"@","type":"AAAA","value":"2001:db8::9","ttl":"600"}]}`))
	})
	records, err := client.GetRecords(t.Context(), "example.co.uk", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Name != "example.co.uk" {
		t.Fatalf("unexpected records: %+v", records)
	}
}

// TestClient_AddRecord 验证 Record.Create 成功路径。
func TestClient_AddRecord(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Record.Create") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(recordResponse{Status: apiStatus{Code: "1", Message: "success"}})
	})
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ModifyRecord 验证 Record.Modify 携带 record_id。
func TestClient_ModifyRecord(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Record.Modify") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.PostFormValue("record_id") != "123" {
			t.Errorf("expected record_id 123, got %q", r.PostFormValue("record_id"))
		}
		json.NewEncoder(w).Encode(recordResponse{Status: apiStatus{Code: "1", Message: "success"}})
	})
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "123", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 Record.Remove 携带 record_id。
func TestClient_DeleteRecord(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Record.Remove") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.PostFormValue("record_id") != "123" {
			t.Errorf("expected record_id 123, got %q", r.PostFormValue("record_id"))
		}
		json.NewEncoder(w).Encode(recordResponse{Status: apiStatus{Code: "1", Message: "success"}})
	})
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "123",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ApiError 验证业务错误码被正确返回。
func TestClient_ApiError(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(recordListResponse{
			Status: apiStatus{Code: "6", Message: "domain banned"},
		})
	})
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "domain banned") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestClient_GetRecords_EmptyCode10 验证 code 10（Empty result）视为空列表。
func TestClient_GetRecords_EmptyCode10(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("error_on_empty") != "no" {
			t.Errorf("error_on_empty = %q, want no", r.PostFormValue("error_on_empty"))
		}
		_, _ = w.Write([]byte(`{"status":{"code":"10","message":"Empty result"},"records":[]}`))
	})
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Fatalf("expected empty records, got %+v", records)
	}
}

// TestHTTPStatusError_Error 验证错误字符串包含状态码与正文。
func TestHTTPStatusError_Error(t *testing.T) {
	t.Parallel()
	err := &httpStatusError{status: http.StatusForbidden, body: "denied"}
	got := err.Error()
	if !strings.Contains(got, "403") || !strings.Contains(got, "denied") {
		t.Fatalf("Error() = %q", got)
	}
}
