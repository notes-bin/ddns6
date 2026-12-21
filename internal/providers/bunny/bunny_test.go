package bunny

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient 表驱动验证 Client CRUD、ZoneCandidates 探测与 API 错误。
func TestClient(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		run     func(t *testing.T, c *Client)
	}{
		{
			name: "GetRecords",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("AccessKey") != "test-api-key" {
					t.Error("missing or invalid AccessKey header")
				}
				if r.URL.Path == "/dnszone" || strings.HasPrefix(r.URL.Path, "/dnszone?") {
					json.NewEncoder(w).Encode(zonesListResponse{
						Items: []dnsZone{{ID: 10, Domain: "example.com"}},
					})
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == "/dnszone/10" {
					json.NewEncoder(w).Encode(dnsZone{
						ID:     10,
						Domain: "example.com",
						Records: []dnsRecord{
							{ID: 1, Type: recordTypeAAAA, Name: "www", Value: "2001:db8::1", TTL: 600},
							{ID: 2, Type: recordTypeA, Name: "www", Value: "203.0.113.1", TTL: 600},
						},
					})
					return
				}
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 {
					t.Fatalf("expected 1 record, got %d", len(records))
				}
				if records[0].ID != "1" || records[0].Value != "2001:db8::1" {
					t.Fatalf("unexpected record: %+v", records[0])
				}
				if records[0].Name != "www.example.com" {
					t.Errorf("expected www.example.com, got %s", records[0].Name)
				}
				if records[0].Zone != "example.com" {
					t.Errorf("expected Zone example.com, got %s", records[0].Zone)
				}
			},
		},
		{
			name: "AddRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dnszone" || strings.HasPrefix(r.URL.Path, "/dnszone?") {
					json.NewEncoder(w).Encode(zonesListResponse{
						Items: []dnsZone{{ID: 10, Domain: "example.com"}},
					})
					return
				}
				if r.Method == http.MethodPut && r.URL.Path == "/dnszone/10/records" {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Fatalf("read body: %v", err)
					}
					var payload recordPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("unmarshal: %v", err)
					}
					if payload.Type != recordTypeAAAA || payload.Name != "www" || payload.Value != "2001:db8::1" {
						t.Errorf("unexpected payload: %+v", payload)
					}
					if payload.ID != 0 {
						t.Error("create body must not include Id")
					}
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(dnsRecord{ID: 99})
					return
				}
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				err := c.AddRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "AddRecordApex",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dnszone" || strings.HasPrefix(r.URL.Path, "/dnszone?") {
					json.NewEncoder(w).Encode(zonesListResponse{
						Items: []dnsZone{{ID: 10, Domain: "example.com"}},
					})
					return
				}
				if r.Method == http.MethodPut && r.URL.Path == "/dnszone/10/records" {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Fatalf("read body: %v", err)
					}
					var payload recordPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("unmarshal: %v", err)
					}
					if payload.Name != "" {
						t.Errorf("expected empty apex name, got %q", payload.Name)
					}
					w.WriteHeader(http.StatusCreated)
					return
				}
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				err := c.AddRecord(t.Context(), ddns.RecordInfo{
					Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::9", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ModifyRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dnszone" || strings.HasPrefix(r.URL.Path, "/dnszone?") {
					json.NewEncoder(w).Encode(zonesListResponse{
						Items: []dnsZone{{ID: 10, Domain: "example.com"}},
					})
					return
				}
				if r.Method == http.MethodPost && r.URL.Path == "/dnszone/10/records/42" {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Fatalf("read body: %v", err)
					}
					var payload recordPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("unmarshal: %v", err)
					}
					if payload.ID != 42 || payload.Type != recordTypeAAAA || payload.Value != "2001:db8::2" {
						t.Errorf("unexpected payload: %+v", payload)
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				err := c.ModifyRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "42",
					Type: "AAAA", Value: "2001:db8::2", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dnszone" || strings.HasPrefix(r.URL.Path, "/dnszone?") {
					json.NewEncoder(w).Encode(zonesListResponse{
						Items: []dnsZone{{ID: 10, Domain: "example.com"}},
					})
					return
				}
				if r.Method == http.MethodDelete && r.URL.Path == "/dnszone/10/records/42" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "42",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ApiError",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(map[string]string{"Message": "unauthorized"})
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "401") {
					t.Errorf("expected status 401 in error, got: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()
			client := NewClient("test-api-key", WithBaseURL(server.URL))
			tt.run(t, client)
		})
	}
}

// TestFindZone_LongestMatchDespiteParentCache 验证父 zone 已缓存时仍优先命中更长子 zone。
func TestFindZone_LongestMatchDespiteParentCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dnszone" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{
				"Items": []dnsZone{
					{ID: 1, Domain: "example.com"},
					{ID: 2, Domain: "delegated.example.com"},
				},
			})
		case r.URL.Path == "/dnszone/2" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(dnsZone{
				ID: 2, Domain: "delegated.example.com",
				Records: []dnsRecord{{ID: 9, Type: 1, Name: "", Value: "2001:db8::9", TTL: 300}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("test-api-key", WithBaseURL(server.URL))
	client.zoneCache.Store("example.com", int64(1))

	records, err := client.GetRecords(t.Context(), "delegated.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 || records[0].Zone != "delegated.example.com" {
		t.Fatalf("expected delegated zone, got %+v", records)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	hc := &http.Client{}
	c := NewClient("key", WithHTTPClient(hc))
	if c.httpClient != hc {
		t.Fatal("WithHTTPClient 未生效")
	}
}
