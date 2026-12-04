package arvan

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestNormalizeAuthorization 验证 Apikey 前缀的补全规则。
func TestNormalizeAuthorization(t *testing.T) {
	tests := []struct{ in, want string }{
		{"1234-abcd", "Apikey 1234-abcd"},
		{"  1234-abcd \n", "Apikey 1234-abcd"},
		{`"1234-abcd"`, "Apikey 1234-abcd"},
		{"Apikey 1234-abcd", "Apikey 1234-abcd"},
		{"Bearer xyz", "Bearer xyz"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := normalizeAuthorization(tt.in); got != tt.want {
			t.Errorf("normalizeAuthorization(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestClient_GetRecords 验证分页、类型大小写归一、value.ip 解析与认证头。
func TestClient_GetRecords(t *testing.T) {
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Apikey test-token" {
			t.Errorf("unexpected Authorization: %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path != "/example.com/dns-records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("type") != "aaaa" {
			t.Errorf("unexpected type query: %s", r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		switch page {
		case "1":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"a1","type":"aaaa","name":"www","value":{"ip":"2001:db8::1"},"ttl":600},
				{"id":"a2","type":"a","name":"www","value":{"ip":"192.0.2.1"},"ttl":600}
			],"meta":{"current_page":1,"last_page":2}}`))
		case "2":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"a3","type":"aaaa","name":"@","value":{"ip":"2001:db8::3"},"ttl":300}
			],"meta":{"current_page":2,"last_page":2}}`))
		default:
			t.Errorf("unexpected page %q", page)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pages) != 2 {
		t.Errorf("expected 2 pages fetched, got %v", pages)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA records, got %+v", records)
	}
	if r := records[0]; r.ID != "a1" || r.Name != "www.example.com" || r.Zone != "example.com" || r.Type != "AAAA" || r.Value != "2001:db8::1" || r.TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", r)
	}
	if records[1].Name != "example.com" || records[1].Value != "2001:db8::3" {
		t.Errorf("unexpected apex record: %+v", records[1])
	}
}

// TestClient_AddRecord 验证 POST 请求体（value.ip、apex 为 @、TTL 取整）。
func TestClient_AddRecord(t *testing.T) {
	var gotBody recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/example.com/dns-records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected Content-Type: %q", r.Header.Get("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"id":"new"}}`))
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 0,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "@" || gotBody.Type != "AAAA" || gotBody.Value.IP != "2001:db8::1" || gotBody.TTL != 600 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_ModifyRecord 验证 PUT 路径与请求体。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/example.com/dns-records/rec-1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		_, _ = w.Write([]byte(`{"data":{"id":"rec-1"}}`))
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "rec-1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 200,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "www" || gotBody.Value.IP != "2001:db8::2" || gotBody.TTL != 300 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_DeleteRecord 验证 DELETE 路径。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/example.com/dns-records/rec-1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{ID: "rec-1", Name: "www.example.com", Zone: "example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
	}))
	defer server.Close()

	client := NewClient("bad-token", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err == nil {
		t.Fatal("expected error, got nil")
	}
}
