package dnsimple

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient_GetRecords 验证 GetRecords 解析、Bearer 认证与 FQDN 拼接（入参为根域）。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing or invalid Authorization header")
		}
		if r.URL.Path != "/1010/zones/example.com/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("type") != "AAAA" {
			t.Errorf("unexpected type: %s", r.URL.Query().Get("type"))
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("unexpected per_page: %s", r.URL.Query().Get("per_page"))
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": []zoneRecord{
				{ID: 1, Type: "AAAA", Name: "www", Content: "2001:db8::1", TTL: 600},
				{ID: 2, Type: "AAAA", Name: "", Content: "2001:db8::2", TTL: 600},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d", len(records))
	}
	if records[0].Value != "2001:db8::1" || records[0].Name != "www.example.com" || records[0].ID != "1" {
		t.Errorf("unexpected first record: %+v", records[0])
	}
	if records[1].Name != "example.com" || records[1].ID != "2" {
		t.Errorf("unexpected apex record: %+v", records[1])
	}
}

// TestClient_GetRecords_MultiPartTLD 验证多段 TLD 根域不误拆为末两段。
func TestClient_GetRecords_MultiPartTLD(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/zones/example.co.uk/records") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": []zoneRecord{
				{ID: 3, Type: "AAAA", Name: "", Content: "2001:db8::9", TTL: 600},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.co.uk", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Name != "example.co.uk" {
		t.Fatalf("unexpected records: %+v", records)
	}
}

// TestClient_Whoami 验证未配置 accountID 时通过 whoami 解析并缓存。
func TestClient_Whoami(t *testing.T) {
	var whoamiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/whoami":
			whoamiCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"account": map[string]any{"id": 4242},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/4242/zones/"):
			json.NewEncoder(w).Encode(map[string]any{"data": []zoneRecord{}})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("first GetRecords: %v", err)
	}
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("second GetRecords: %v", err)
	}
	if got := whoamiCalls.Load(); got != 1 {
		t.Fatalf("expected whoami once, got %d", got)
	}
}

// TestClient_AddRecord 验证 AddRecord 发送 POST，且子域 name 正确。
func TestClient_AddRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/1010/zones/example.com/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if payload["name"] != "www" || payload["type"] != "AAAA" || payload["content"] != "2001:db8::1" {
			t.Errorf("unexpected payload: %v", payload)
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"data": zoneRecord{ID: 9}})
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_AddRecord_Apex 验证 apex（"@"）转为 API name ""。
func TestClient_AddRecord_Apex(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if name, ok := payload["name"].(string); !ok || name != "" {
			t.Errorf("expected empty name for apex, got %#v", payload["name"])
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"data": zoneRecord{ID: 10}})
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::3", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 发送 PATCH。
func TestClient_ModifyRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("expected PATCH, got %s", r.Method)
		}
		if r.URL.Path != "/1010/zones/example.com/records/42" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if payload["content"] != "2001:db8::2" {
			t.Errorf("unexpected payload: %v", payload)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{"data": zoneRecord{ID: 42}})
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "42", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if r.URL.Path != "/1010/zones/example.com/records/42" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient("test-token", WithAccountID("1010"), WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "42",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"message": "unauthorized"})
	}))
	defer server.Close()

	client := NewClient("bad-token", WithAccountID("1010"), WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected status in error, got: %v", err)
	}
}
