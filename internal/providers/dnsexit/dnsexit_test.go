package dnsexit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// decodeBody 解析 POST JSON 请求体。
func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body
}

// writeOK 写入 code==0 成功响应。
func writeOK(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "Success"})
}

// TestClient_GetRecords_Empty 验证无列表 API 时 GetRecords 恒返回空。
func TestClient_GetRecords_Empty(t *testing.T) {
	client := NewClient("test-key")
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected empty records, got %d", len(records))
	}
}

// TestClient_AddRecord_Update 验证 AddRecord 发送 update，且含 apikey/domain/AAAA。
func TestClient_AddRecord_Update(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		if got := r.Header.Get("apikey"); got != "test-key" {
			t.Errorf("apikey header = %q, want test-key", got)
		}
		body := decodeBody(t, r)
		if body["apikey"] != "test-key" {
			t.Errorf("body apikey = %v, want test-key", body["apikey"])
		}
		if body["domain"] != "example.com" {
			t.Errorf("domain = %v, want example.com", body["domain"])
		}
		if _, hasEdit := body["edit"]; hasEdit {
			t.Error("expected update command, got edit")
		}
		update, ok := body["update"].(map[string]any)
		if !ok {
			t.Fatalf("missing update object: %#v", body)
		}
		if update["type"] != "AAAA" {
			t.Errorf("type = %v, want AAAA", update["type"])
		}
		if update["name"] != "www" {
			t.Errorf("name = %v, want www", update["name"])
		}
		if update["content"] != "2001:db8::1" {
			t.Errorf("content = %v, want 2001:db8::1", update["content"])
		}
		// TTL 600 秒 → 10 分钟
		if update["ttl"] != float64(10) {
			t.Errorf("ttl = %v, want 10", update["ttl"])
		}
		writeOK(w)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ModifyRecord_Update 验证 ModifyRecord 同样发送 update。
func TestClient_ModifyRecord_Update(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		update, ok := body["update"].(map[string]any)
		if !ok {
			t.Fatalf("missing update object: %#v", body)
		}
		if update["content"] != "2001:db8::2" {
			t.Errorf("content = %v, want 2001:db8::2", update["content"])
		}
		if _, hasDelete := body["delete"]; hasDelete {
			t.Error("ModifyRecord must not send delete")
		}
		writeOK(w)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 delete。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		if _, hasUpdate := body["update"]; hasUpdate {
			t.Error("DeleteRecord must not send update")
		}
		del, ok := body["delete"].(map[string]any)
		if !ok {
			t.Fatalf("missing delete object: %#v", body)
		}
		if del["type"] != "AAAA" {
			t.Errorf("type = %v, want AAAA", del["type"])
		}
		if del["name"] != "www" {
			t.Errorf("name = %v, want www", del["name"])
		}
		writeOK(w)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证 code!=0 时 AddRecord 报错。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 2, "message": "Invalid API key"})
	}))
	defer server.Close()

	client := NewClient("bad-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestClient_HTTPStatusError 验证非 2xx HTTP 状态在解析 JSON 前失败。
func TestClient_HTTPStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal server error"))
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err == nil {
		t.Fatal("expected error for HTTP 500, got nil")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error should contain status 500, got: %v", err)
	}
}

// TestClient_Update_Code1_Unchanged 验证 update 返回 code==1（未变化）视为成功。
func TestClient_Update_Code1_Unchanged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "message": "No change"})
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("code==1 should succeed for update: %v", err)
	}
}

// TestClient_MultiPartTLD 验证 Zone=example.co.uk 时 domain 字段正确。
func TestClient_MultiPartTLD(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		if body["domain"] != "example.co.uk" {
			t.Errorf("domain = %v, want example.co.uk", body["domain"])
		}
		update, ok := body["update"].(map[string]any)
		if !ok {
			t.Fatalf("missing update object: %#v", body)
		}
		if update["name"] != "www" {
			t.Errorf("name = %v, want www", update["name"])
		}
		writeOK(w)
	}))
	defer server.Close()

	client := NewClient("test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.co.uk", Zone: "example.co.uk", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
