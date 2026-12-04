package scaleway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient 表驱动验证 Client CRUD、ZoneCandidates 匹配、认证头与错误路径。
func TestClient(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		run     func(t *testing.T, c *Client)
	}{
		{
			name: "GetRecords",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Auth-Token") != "test-token" {
					t.Error("missing or invalid X-Auth-Token header")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/dns-zones":
					json.NewEncoder(w).Encode(map[string]any{
						"dns_zones": []map[string]string{
							{"domain": "example.com", "subdomain": ""},
						},
					})
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/dns-zones/example.com/records"):
					if r.URL.Query().Get("type") != "AAAA" {
						t.Errorf("expected type=AAAA, got %q", r.URL.Query().Get("type"))
					}
					json.NewEncoder(w).Encode(map[string]any{
						"records": []dnsRecord{
							{ID: "rec-1", Type: "AAAA", Name: "www", Data: "2001:db8::1", TTL: 600},
						},
					})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 {
					t.Fatalf("expected 1 record, got %d", len(records))
				}
				if records[0].ID != "rec-1" || records[0].Value != "2001:db8::1" {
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
			name: "GetRecords_SubdomainZone",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/dns-zones":
					json.NewEncoder(w).Encode(map[string]any{
						"dns_zones": []map[string]string{
							{"domain": "example.com", "subdomain": "dev"},
						},
					})
				case strings.Contains(r.URL.Path, "/dns-zones/dev.example.com/records"):
					json.NewEncoder(w).Encode(map[string]any{
						"records": []dnsRecord{
							{ID: "rec-apex", Type: "AAAA", Name: "", Data: "2001:db8::9", TTL: 300},
						},
					})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "api.dev.example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 || records[0].Zone != "dev.example.com" {
					t.Fatalf("unexpected records: %+v", records)
				}
				if records[0].Name != "dev.example.com" {
					t.Errorf("expected apex name, got %s", records[0].Name)
				}
			},
		},
		{
			name: "AddRecord_ApexEmptyName",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dns-zones" {
					json.NewEncoder(w).Encode(map[string]any{
						"dns_zones": []map[string]string{{"domain": "example.com", "subdomain": ""}},
					})
					return
				}
				if r.Method != http.MethodPatch {
					t.Errorf("expected PATCH, got %s", r.Method)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read body: %v", err)
				}
				var payload recordChangeBody
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(payload.Changes) != 1 || payload.Changes[0].Add == nil {
					t.Fatalf("expected add change, got %+v", payload)
				}
				recs := payload.Changes[0].Add.Records
				if len(recs) != 1 || recs[0].Name != "" {
					t.Errorf("expected empty apex name, got %+v", recs)
				}
				if recs[0].Type != "AAAA" || recs[0].Data != "2001:db8::1" {
					t.Errorf("unexpected record: %+v", recs[0])
				}
				w.WriteHeader(http.StatusOK)
				json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
			},
			run: func(t *testing.T, c *Client) {
				err := c.AddRecord(t.Context(), ddns.RecordInfo{
					Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ModifyRecord_Set",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dns-zones" {
					json.NewEncoder(w).Encode(map[string]any{
						"dns_zones": []map[string]string{{"domain": "example.com", "subdomain": ""}},
					})
					return
				}
				if r.Method != http.MethodPatch {
					t.Errorf("expected PATCH, got %s", r.Method)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read body: %v", err)
				}
				var payload recordChangeBody
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if payload.Changes[0].Set == nil {
					t.Fatalf("expected set change, got %+v", payload)
				}
				set := payload.Changes[0].Set
				if set.IDFields == nil || set.IDFields.Name != "www" || set.IDFields.Type != "AAAA" {
					t.Errorf("unexpected id_fields: %+v", set.IDFields)
				}
				if strings.Contains(string(body), `"id":""`) || strings.Contains(string(body), `"ttl":0`) {
					t.Errorf("id_fields should omit empty fields, body=%s", body)
				}
				w.WriteHeader(http.StatusOK)
				json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
			},
			run: func(t *testing.T, c *Client) {
				err := c.ModifyRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord_ByID",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dns-zones" {
					json.NewEncoder(w).Encode(map[string]any{
						"dns_zones": []map[string]string{{"domain": "example.com", "subdomain": ""}},
					})
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read body: %v", err)
				}
				var payload recordChangeBody
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				del := payload.Changes[0].Delete
				if del == nil || del.ID != "rec-42" {
					t.Fatalf("expected delete by id, got %+v", del)
				}
				w.WriteHeader(http.StatusOK)
				json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "rec-42", Type: "AAAA", Value: "2001:db8::1",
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
				json.NewEncoder(w).Encode(map[string]string{"message": "denied_authentication"})
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "401") {
					t.Errorf("expected status in error, got: %v", err)
				}
			},
		},
		{
			name: "ZoneNotFound",
			handler: func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{
					"dns_zones": []map[string]string{
						{"domain": "other.net", "subdomain": ""},
					},
				})
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "not found") {
					t.Errorf("expected zone not found, got: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()
			client := NewClient("test-token", WithBaseURL(server.URL))
			tt.run(t, client)
		})
	}
}

// TestDNSZone_zoneName 覆盖 apex 与子域 zone 名称拼接。
func TestDNSZone_zoneName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		z    dnsZone
		want string
	}{
		{name: "apex", z: dnsZone{Domain: "Example.COM.", Subdomain: ""}, want: "example.com"},
		{name: "sub", z: dnsZone{Domain: "example.com", Subdomain: "Dev"}, want: "dev.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.z.zoneName(); got != tt.want {
				t.Errorf("zoneName() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestListRecords_TotalCountZero 回归：TotalCount=0 且首页满页时应继续拉第二页。
func TestListRecords_TotalCountZero(t *testing.T) {
	page1 := make([]dnsRecord, pageSize)
	for i := range page1 {
		page1[i] = dnsRecord{ID: fmt.Sprintf("p1-%d", i), Type: "AAAA", Name: "www", Data: "2001:db8::1", TTL: 300}
	}
	page2 := []dnsRecord{
		{ID: "p2-0", Type: "AAAA", Name: "api", Data: "2001:db8::2", TTL: 300},
	}

	var pages []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages = append(pages, page)
		switch page {
		case 1:
			json.NewEncoder(w).Encode(map[string]any{
				"records":     page1,
				"total_count": 0,
			})
		case 2:
			json.NewEncoder(w).Encode(map[string]any{
				"records":     page2,
				"total_count": 0,
			})
		default:
			t.Fatalf("unexpected page %d", page)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	got, err := client.listRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("listRecords: %v", err)
	}
	if len(got) != pageSize+1 {
		t.Fatalf("expected %d records, got %d", pageSize+1, len(got))
	}
	if len(pages) != 2 || pages[0] != 1 || pages[1] != 2 {
		t.Fatalf("expected pages [1 2], got %v", pages)
	}
	if got[pageSize].ID != "p2-0" {
		t.Errorf("unexpected last record: %+v", got[pageSize])
	}
}

// TestListDNSZones_TotalCountZero 回归：TotalCount=0 且首页满页时应继续拉第二页。
func TestListDNSZones_TotalCountZero(t *testing.T) {
	page1 := make([]dnsZone, pageSize)
	for i := range page1 {
		page1[i] = dnsZone{Domain: fmt.Sprintf("z%d.example.com", i), Subdomain: ""}
	}
	page2 := []dnsZone{{Domain: "example.com", Subdomain: ""}}

	var pages []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages = append(pages, page)
		switch page {
		case 1:
			json.NewEncoder(w).Encode(map[string]any{
				"dns_zones":   page1,
				"total_count": 0,
			})
		case 2:
			json.NewEncoder(w).Encode(map[string]any{
				"dns_zones":   page2,
				"total_count": 0,
			})
		default:
			t.Fatalf("unexpected page %d", page)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	zones, err := client.listDNSZones(t.Context())
	if err != nil {
		t.Fatalf("listDNSZones: %v", err)
	}
	if len(zones) != pageSize+1 {
		t.Fatalf("expected %d zones, got %d", pageSize+1, len(zones))
	}
	if _, ok := zones["example.com"]; !ok {
		t.Fatal("missing zone from second page")
	}
	if len(pages) != 2 {
		t.Fatalf("expected 2 pages, got %v", pages)
	}
}
