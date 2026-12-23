package vercel

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient_GetRecords 验证 GetRecords 解析与 Bearer 认证（入参为根域）。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing or invalid Authorization header")
		}
		if !strings.Contains(r.URL.Path, "/v5/domains/example.com/records") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"records": []dnsRecord{
				{ID: "rec_1", Type: "AAAA", Name: "www", Value: "2001:db8::1", TTL: 60},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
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
	if records[0].ID != "rec_1" {
		t.Errorf("expected ID rec_1, got %s", records[0].ID)
	}
	if records[0].Name != "www.example.com" {
		t.Errorf("expected www.example.com, got %s", records[0].Name)
	}
	if records[0].Zone != "example.com" {
		t.Errorf("expected Zone example.com, got %s", records[0].Zone)
	}
}

// TestClient_GetRecords_Apex 验证 apex（空 name）拼为根域。
func TestClient_GetRecords_Apex(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"records": []dnsRecord{
				{ID: "rec_apex", Type: "AAAA", Name: "", Value: "2001:db8::9", TTL: 60},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Name != "example.com" {
		t.Fatalf("unexpected records: %+v", records)
	}
	if records[0].Zone != "example.com" {
		t.Errorf("expected Zone example.com, got %s", records[0].Zone)
	}
}

// TestClient_GetRecords_MultiPartTLD 验证多段 TLD 根域不误拆为末两段。
func TestClient_GetRecords_MultiPartTLD(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/v5/domains/example.co.uk/records") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"records": []dnsRecord{
				{ID: "rec_2", Type: "AAAA", Name: "@", Value: "2001:db8::9", TTL: 60},
			},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.co.uk", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Name != "example.co.uk" {
		t.Fatalf("unexpected records: %+v", records)
	}
	if records[0].Zone != "example.co.uk" {
		t.Errorf("expected Zone example.co.uk, got %s", records[0].Zone)
	}
}

// TestClient_AddRecord 验证 AddRecord 发送 POST 且 apex name 为空字符串。
func TestClient_AddRecord(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.Contains(r.URL.Path, "/v2/domains/example.com/records") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(dnsRecord{ID: "rec_new"})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name:  "example.com",
		Zone:  "example.com",
		Type:  "AAAA",
		Value: "2001:db8::1",
		TTL:   60,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "" {
		t.Errorf("expected empty apex name, got %q", gotBody.Name)
	}
	if gotBody.Type != "AAAA" || gotBody.Value != "2001:db8::1" {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_AddRecord_Subdomain 验证子域名 POST name 为相对主机名。
func TestClient_AddRecord_Subdomain(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(dnsRecord{ID: "rec_www"})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name:  "www.example.com",
		Zone:  "example.com",
		Type:  "AAAA",
		Value: "2001:db8::1",
		TTL:   60,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "www" {
		t.Errorf("expected name www, got %q", gotBody.Name)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 发送 PATCH（无 domain 在 path）。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody updateRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("expected PATCH, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/v1/domains/records/rec_42") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(dnsRecord{ID: "rec_42"})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name:  "www.example.com",
		ID:    "rec_42",
		Type:  "AAAA",
		Value: "2001:db8::2",
		TTL:   60,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Value != "2001:db8::2" || gotBody.TTL != 60 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE 请求。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if !strings.Contains(r.URL.Path, "/v2/domains/example.com/records/rec_42") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", ID: "rec_42"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{"code": "forbidden", "message": "unauthorized"},
		})
	}))
	defer server.Close()

	client := NewClient("bad-token", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestClient_GetRecords_PaginationNextNull 验证满页且 next=null 时停止，不用记录 ID 当 until。
func TestClient_GetRecords_PaginationNextNull(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Query().Get("until") != "" {
			t.Errorf("until should be empty when pagination.next is null, got %q", r.URL.Query().Get("until"))
		}
		records := make([]dnsRecord, 100)
		for i := range records {
			records[i] = dnsRecord{ID: fmt.Sprintf("rec_%d", i), Type: "AAAA", Name: "www", Value: "2001:db8::1", TTL: 60}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"records":    records,
			"pagination": map[string]any{"next": nil},
		})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	got, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected 1 page, hits=%d", hits)
	}
	if len(got) != 100 {
		t.Fatalf("expected 100 records, got %d", len(got))
	}
}

// TestClient_GetRecords_PaginationNextTimestamp 验证 pagination.next 时间戳作为 until。
func TestClient_GetRecords_PaginationNextTimestamp(t *testing.T) {
	var untils []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		untils = append(untils, r.URL.Query().Get("until"))
		if r.URL.Query().Get("until") == "" {
			json.NewEncoder(w).Encode(map[string]any{
				"records":    []dnsRecord{{ID: "rec_1", Type: "AAAA", Name: "www", Value: "2001:db8::1", TTL: 60}},
				"pagination": map[string]any{"next": 1612264332000},
			})
			return
		}
		if r.URL.Query().Get("until") != "1612264332000" {
			t.Errorf("until = %q, want timestamp", r.URL.Query().Get("until"))
		}
		json.NewEncoder(w).Encode(map[string]any{
			"records":    []dnsRecord{{ID: "rec_2", Type: "AAAA", Name: "api", Value: "2001:db8::2", TTL: 60}},
			"pagination": map[string]any{"next": nil},
		})
	}))
	defer server.Close()

	got, err := NewClient("test-token", WithBaseURL(server.URL)).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 records, got %+v", got)
	}
}
