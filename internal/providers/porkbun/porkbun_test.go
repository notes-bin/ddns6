package porkbun

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient_GetRecords 验证 retrieve 整区列出、按类型过滤、PathEscape 与认证体。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/retrieve/example.com") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		// 验证认证信息
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["apikey"] != "test-key" || body["secretapikey"] != "test-secret" {
			t.Error("missing API credentials in body")
		}
		json.NewEncoder(w).Encode(apiResponse{
			Status: "SUCCESS",
			Records: []dnsRecord{
				{Name: "www.example.com", Type: "AAAA", Content: "2001:db8::1", TTL: "600"},
				{Name: "www.example.com", Type: "A", Content: "192.0.2.1", TTL: "600"},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].Value != "2001:db8::1" {
		t.Errorf("expected 2001:db8::1, got %s", records[0].Value)
	}
}

// TestClient_GetRecords_MultiPartTLD 验证多段 TLD 根域不误拆。
func TestClient_GetRecords_MultiPartTLD(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/retrieve/example.co.uk") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(apiResponse{
			Status:  "SUCCESS",
			Records: []dnsRecord{{Name: "example.co.uk", Type: "AAAA", Content: "2001:db8::9", TTL: "600"}},
		})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.co.uk", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
}

// TestClient_AddRecord 验证 AddRecord 调用 create 接口。
func TestClient_AddRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/create/example.com") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(apiResponse{Status: "SUCCESS"})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_AddRecord_Apex 验证 apex 创建时 name 为空字符串。
func TestClient_AddRecord_Apex(t *testing.T) {
	var gotName string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/create/example.com") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if name, ok := body["name"].(string); ok {
			gotName = name
		}
		json.NewEncoder(w).Encode(apiResponse{Status: "SUCCESS"})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotName != "" {
		t.Errorf("apex name = %q, want empty", gotName)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 调用 editByNameType 接口。
func TestClient_ModifyRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/editByNameType/example.com/AAAA/www") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(apiResponse{Status: "SUCCESS"})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", ID: "", Type: "AAAA", Value: "2001:db8::2", TTL: 600})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 调用 deleteByNameType 接口。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/deleteByNameType/example.com/AAAA/www") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(apiResponse{Status: "SUCCESS"})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", ID: ""})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ApiError 验证 API 业务错误状态的处理。
func TestClient_ApiError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(apiResponse{Status: "ERROR"})
	}))
	defer server.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}
