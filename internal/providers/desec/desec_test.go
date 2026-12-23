package desec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient 表驱动验证 Client CRUD 与错误路径。
func TestClient(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		run     func(t *testing.T, c *Client)
	}{
		{
			name: "GetRecords",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Token test-token" {
					t.Error("missing Authorization header")
				}
				switch {
				case r.URL.Path == "/api/v1/domains/":
					json.NewEncoder(w).Encode([]domainInfo{{Name: "example.com"}})
				case (strings.Contains(r.URL.Path, "/rrsets/") && r.URL.RawQuery != "") || strings.HasSuffix(r.URL.Path, "/rrsets/"):
					json.NewEncoder(w).Encode([]rrset{
						{Subname: "www", Type: "AAAA", TTL: 3600, Records: []string{"2001:db8::1"}},
					})
				case strings.Contains(r.URL.Path, "/rrsets/www/AAAA/"):
					json.NewEncoder(w).Encode(rrset{
						Subname: "www", Type: "AAAA", TTL: 3600, Records: []string{"2001:db8::1"},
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
				if len(records) != 1 || records[0].Value != "2001:db8::1" {
					t.Fatalf("unexpected records: %+v", records)
				}
			},
		},
		{
			name: "AddRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.Method != http.MethodPut {
					t.Errorf("expected PUT, got %s", r.Method)
				}
				w.WriteHeader(http.StatusOK)
				json.NewEncoder(w).Encode([]rrset{{Subname: "www", Type: "AAAA", Records: []string{"2001:db8::1"}}})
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
			name: "ModifyRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rrsets/www/AAAA/"):
					json.NewEncoder(w).Encode(rrset{
						Subname: "www", Type: "AAAA", TTL: 3600, Records: []string{"2001:db8::1"},
					})
				case r.Method == http.MethodPut:
					w.WriteHeader(http.StatusOK)
					json.NewEncoder(w).Encode([]rrset{{Subname: "www", Type: "AAAA", Records: []string{"2001:db8::2"}}})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				err := c.ModifyRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "www|2001:db8::1",
					Type: "AAAA", Value: "2001:db8::2", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ApiError",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "forbidden", http.StatusForbidden)
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "403") {
					t.Errorf("expected status 403 in error, got: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					json.NewEncoder(w).Encode(rrset{Subname: "www", Type: "AAAA", Records: []string{"2001:db8::1"}})
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "www|2001:db8::1", Type: "AAAA", Value: "2001:db8::1",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()
			client := NewClient("test-token", WithBaseURL(server.URL+"/api/v1"))
			tt.run(t, client)
		})
	}
}

// TestFindZone_LongestMatch 验证账户同时有委派子域与父域时选择更长 zone。
func TestFindZone_LongestMatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/domains/" || strings.HasSuffix(r.URL.Path, "/domains/") {
			json.NewEncoder(w).Encode([]domainInfo{{Name: "example.com"}, {Name: "www.example.com"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL+"/api/v1"))
	zone, sub, err := client.findZone(t.Context(), "www.example.com", "")
	if err != nil {
		t.Fatalf("findZone failed: %v", err)
	}
	if zone != "www.example.com" || sub != "@" {
		t.Fatalf("zone=%q sub=%q, want www.example.com/@", zone, sub)
	}
}

// TestHTTPStatusError_Error 验证错误字符串包含状态码与正文。
func TestHTTPStatusError_Error(t *testing.T) {
	t.Parallel()
	err := &httpStatusError{status: http.StatusBadRequest, body: "bad"}
	got := err.Error()
	if !strings.Contains(got, "400") || !strings.Contains(got, "bad") {
		t.Fatalf("Error() = %q", got)
	}
}

// TestGetRecords_Pagination 验证 rrset 列表跟随 Link rel=next cursor。
func TestGetRecords_Pagination(t *testing.T) {
	var pages int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/domains/":
			if !r.URL.Query().Has("cursor") {
				t.Error("domains list must send cursor")
			}
			json.NewEncoder(w).Encode([]domainInfo{{Name: "example.com"}})
		case strings.HasSuffix(r.URL.Path, "/rrsets/"):
			if !r.URL.Query().Has("cursor") {
				t.Error("rrsets list must send cursor")
			}
			pages++
			if r.URL.Query().Get("cursor") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/api/v1/domains/example.com/rrsets/?cursor=page2&type=AAAA>; rel="next"`, "http://"+r.Host))
				json.NewEncoder(w).Encode([]rrset{{Subname: "www", Type: "AAAA", TTL: 300, Records: []string{"2001:db8::1"}}})
				return
			}
			json.NewEncoder(w).Encode([]rrset{{Subname: "api", Type: "AAAA", TTL: 300, Records: []string{"2001:db8::2"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	records, err := NewClient("test-token", WithBaseURL(server.URL+"/api/v1")).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pages != 2 {
		t.Fatalf("pages = %d, want 2", pages)
	}
	if len(records) != 2 {
		t.Fatalf("records = %+v", records)
	}
}

// TestIsNotFound 覆盖 404、非 404 与非 httpStatusError。
func TestIsNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "404", err: &httpStatusError{status: http.StatusNotFound}, want: true},
		{name: "403", err: &httpStatusError{status: http.StatusForbidden}, want: false},
		{name: "普通错误", err: errors.New("boom"), want: false},
		{name: "nil", err: nil, want: false},
		{name: "包装 404", err: fmt.Errorf("wrap: %w", &httpStatusError{status: http.StatusNotFound}), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isNotFound(tt.err); got != tt.want {
				t.Errorf("isNotFound() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	hc := &http.Client{}
	c := NewClient("token", WithHTTPClient(hc))
	if c.httpClient != hc {
		t.Fatal("WithHTTPClient 未生效")
	}
}
