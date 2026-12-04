package netlify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient_GetRecords 验证 GetRecords 解析、Bearer 认证与 Zone 回填。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing or invalid Authorization header")
		}
		switch {
		case r.URL.Path == "/dns_zones" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case strings.HasSuffix(r.URL.Path, "/dns_zones/zone-1/dns_records") && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode([]dnsRecord{
				{ID: "rec-1", Type: "AAAA", Hostname: "www", Value: "2001:db8::1", TTL: 600},
				{ID: "rec-2", Type: "A", Hostname: "www", Value: "1.2.3.4", TTL: 600},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].Value != "2001:db8::1" {
		t.Errorf("expected 2001:db8::1, got %s", records[0].Value)
	}
	if records[0].ID != "rec-1" {
		t.Errorf("expected ID rec-1, got %s", records[0].ID)
	}
	if records[0].Name != "www.example.com" {
		t.Errorf("expected www.example.com, got %s", records[0].Name)
	}
	if records[0].Zone != "example.com" {
		t.Errorf("expected Zone example.com, got %s", records[0].Zone)
	}
}

// TestClient_GetRecords_ApexFQDNHostname 验证 API 返回 FQDN hostname 时不重复拼接。
func TestClient_GetRecords_ApexFQDNHostname(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case strings.Contains(r.URL.Path, "/dns_records"):
			json.NewEncoder(w).Encode([]dnsRecord{
				{ID: "rec-apex", Type: "AAAA", Hostname: "example.com", Value: "2001:db8::9", TTL: 600},
			})
		default:
			http.NotFound(w, r)
		}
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
}

// TestClient_GetRecords_ZoneCache 验证 zone id 缓存后不再重复拉取 /dns_zones。
func TestClient_GetRecords_ZoneCache(t *testing.T) {
	var zoneListCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			zoneListCalls++
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case strings.Contains(r.URL.Path, "/dns_records"):
			json.NewEncoder(w).Encode([]dnsRecord{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err != nil {
		t.Fatalf("first GetRecords: %v", err)
	}
	if _, err := client.GetRecords(t.Context(), "www.example.com", "AAAA"); err != nil {
		t.Fatalf("second GetRecords: %v", err)
	}
	if zoneListCalls != 1 {
		t.Fatalf("expected 1 zone list call, got %d", zoneListCalls)
	}
}

// TestClient_AddRecord 验证 AddRecord 发送 POST 且 apex hostname 为 "@"。
func TestClient_AddRecord(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_zones/zone-1/dns_records"):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if err := json.Unmarshal(body, &gotBody); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(dnsRecord{ID: "rec-new"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Hostname != "@" {
		t.Errorf("expected apex hostname @, got %q", gotBody.Hostname)
	}
	if gotBody.Type != "AAAA" || gotBody.Value != "2001:db8::1" || gotBody.TTL != 600 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_AddRecord_Subdomain 验证子域名 POST hostname 为相对名。
func TestClient_AddRecord_Subdomain(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &gotBody)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(dnsRecord{ID: "rec-new"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Hostname != "www" {
		t.Errorf("expected hostname www, got %q", gotBody.Hostname)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 先 POST 再 DELETE。
func TestClient_ModifyRecord(t *testing.T) {
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case strings.Contains(r.URL.Path, "/dns_records"):
			methods = append(methods, r.Method)
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(dnsRecord{ID: "rec-new"})
				return
			}
			if r.Method == http.MethodDelete {
				if !strings.HasSuffix(r.URL.Path, "/rec-42") {
					t.Errorf("unexpected delete path: %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "rec-42", Type: "AAAA", Value: "2001:db8::3", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(methods) != 2 || methods[0] != http.MethodPost || methods[1] != http.MethodDelete {
		t.Fatalf("expected POST then DELETE, got %v", methods)
	}
}

// TestClient_ModifyRecord_Rollback 验证删旧失败时回滚新建记录。
func TestClient_ModifyRecord_Rollback(t *testing.T) {
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/dns_records"):
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(dnsRecord{ID: "rec-new"})
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/rec-42"):
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/rec-new"):
			deleted = append(deleted, "rec-new")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "rec-42", Type: "AAAA", Value: "2001:db8::3", TTL: 600,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if len(deleted) != 1 || deleted[0] != "rec-new" {
		t.Fatalf("expected rollback delete of rec-new, got %v", deleted)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE 请求。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns_zones":
			json.NewEncoder(w).Encode([]dnsZone{{ID: "zone-1", Name: "example.com"}})
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/dns_records/rec-42"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", ID: "rec-42",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
	}))
	defer server.Close()

	client := NewClient("bad-token", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected status in error, got: %v", err)
	}
}

// TestRecordFQDN 覆盖相对名、apex 与已是 FQDN 的 hostname。
func TestRecordFQDN(t *testing.T) {
	t.Parallel()
	tests := []struct {
		hostname string
		zone     string
		want     string
	}{
		{hostname: "www", zone: "example.com", want: "www.example.com"},
		{hostname: "@", zone: "example.com", want: "example.com"},
		{hostname: "", zone: "example.com", want: "example.com"},
		{hostname: "example.com", zone: "example.com", want: "example.com"},
		{hostname: "www.example.com", zone: "example.com", want: "www.example.com"},
		{hostname: "WWW.Example.COM.", zone: "example.com", want: "www.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.hostname+"|"+tt.zone, func(t *testing.T) {
			t.Parallel()
			if got := recordFQDN(tt.hostname, tt.zone); got != tt.want {
				t.Errorf("recordFQDN(%q, %q) = %q, want %q", tt.hostname, tt.zone, got, tt.want)
			}
		})
	}
}
