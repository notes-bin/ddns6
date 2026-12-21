package gandi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestClient 表驱动验证 Client CRUD、认证与错误路径。
func TestClient(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		run     func(t *testing.T, c *Client)
	}{
		{
			name: "GetRecords",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("missing or invalid Authorization header")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com" && r.URL.RawQuery == "":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"fqdn":"example.com"}`))
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/domains/example.com/records"):
					if r.URL.Query().Get("rrset_type") != "AAAA" {
						t.Errorf("expected rrset_type=AAAA, got %q", r.URL.Query().Get("rrset_type"))
					}
					json.NewEncoder(w).Encode([]rrset{{
						Name: "www", Type: "AAAA", TTL: 600,
						Values: []string{"2001:db8::1"},
					}})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 {
					t.Fatalf("expected 1 record, got %d", len(records))
				}
				got := records[0]
				if got.Value != "2001:db8::1" {
					t.Errorf("Value = %q, want 2001:db8::1", got.Value)
				}
				if got.Name != "www.example.com" {
					t.Errorf("Name = %q, want www.example.com", got.Name)
				}
				if got.Zone != "example.com" {
					t.Errorf("Zone = %q, want example.com", got.Zone)
				}
				if got.ID != "www|AAAA|2001:db8::1" {
					t.Errorf("ID = %q, want www|AAAA|2001:db8::1", got.ID)
				}
				if got.Type != "AAAA" || got.TTL != 600 {
					t.Errorf("Type/TTL = %s/%d", got.Type, got.TTL)
				}
			},
		},
		{
			name: "GetRecords_Apex",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com" && r.URL.RawQuery == "":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/records"):
					json.NewEncoder(w).Encode([]rrset{{
						Name: "@", Type: "AAAA", TTL: 300,
						Values: []string{"2001:db8::9"},
					}})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 || records[0].Name != "example.com" {
					t.Fatalf("unexpected records: %+v", records)
				}
				if records[0].ID != "@|AAAA|2001:db8::9" {
					t.Errorf("ID = %q, want @|AAAA|2001:db8::9", records[0].ID)
				}
			},
		},
		{
			name: "AddRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPut && r.URL.Path == "/domains/example.com/records/www/AAAA":
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Fatalf("read body: %v", err)
					}
					var got rrsetWriteBody
					if err := json.Unmarshal(body, &got); err != nil {
						t.Fatalf("unmarshal: %v", err)
					}
					if got.TTL != 600 || len(got.Values) != 1 || got.Values[0] != "2001:db8::1" {
						t.Errorf("unexpected body: %+v", got)
					}
					w.WriteHeader(http.StatusCreated)
				default:
					http.NotFound(w, r)
				}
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
			name: "AddRecord_Apex",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPut && r.URL.Path == "/domains/example.com/records/@/AAAA":
					w.WriteHeader(http.StatusCreated)
				default:
					http.NotFound(w, r)
				}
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
			name: "ModifyRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com/records/www/AAAA":
					json.NewEncoder(w).Encode(rrset{Name: "www", Type: "AAAA", TTL: 600, Values: []string{"2001:db8::1"}})
				case r.Method == http.MethodPut && r.URL.Path == "/domains/example.com/records/www/AAAA":
					var got rrsetWriteBody
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Fatalf("decode: %v", err)
					}
					if len(got.Values) != 1 || got.Values[0] != "2001:db8::2" {
						t.Errorf("unexpected values: %+v", got.Values)
					}
					w.WriteHeader(http.StatusOK)
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				err := c.ModifyRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", Type: "AAAA",
					Value: "2001:db8::2", TTL: 600, ID: "www|AAAA|2001:db8::1",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com":
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodGet && r.URL.Path == "/domains/example.com/records/www/AAAA":
					json.NewEncoder(w).Encode(rrset{Name: "www", Type: "AAAA", TTL: 600, Values: []string{"2001:db8::1"}})
				case r.Method == http.MethodDelete && r.URL.Path == "/domains/example.com/records/www/AAAA":
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", Type: "AAAA",
					ID: "www|AAAA|2001:db8::1", Value: "2001:db8::1",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ZoneProbe_Candidates",
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/domains/www.example.com":
					http.NotFound(w, r)
				case "/domains/example.com":
					w.WriteHeader(http.StatusOK)
				case "/domains/example.com/records":
					json.NewEncoder(w).Encode([]rrset{{
						Name: "www", Type: "AAAA", TTL: 600,
						Values: []string{"2001:db8::3"},
					}})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				// 无 Zone hint：应先探 www.example.com（404）再命中 example.com
				records, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 || records[0].Zone != "example.com" {
					t.Fatalf("unexpected records: %+v", records)
				}
			},
		},
		{
			name: "ApiError_Forbidden",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "forbidden", http.StatusForbidden)
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "403") {
					t.Errorf("expected 403 auth error, got: %v", err)
				}
			},
		},
		{
			name: "ApiError_DomainNotFound",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "not found") {
					t.Errorf("expected domain not found error, got: %v", err)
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

// TestHTTPStatusError_Error 验证错误字符串包含状态码与正文。
func TestHTTPStatusError_Error(t *testing.T) {
	t.Parallel()
	err := &httpStatusError{status: http.StatusBadRequest, body: "bad"}
	got := err.Error()
	if !strings.Contains(got, "400") || !strings.Contains(got, "bad") {
		t.Fatalf("Error() = %q", got)
	}
}

// TestGetRecords_Pagination 验证 records 列表按 page/per_page 翻页。
func TestGetRecords_Pagination(t *testing.T) {
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/domains/example.com":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"fqdn":"example.com"}`))
		case "/domains/example.com/records":
			pages = append(pages, r.URL.Query().Get("page"))
			if r.URL.Query().Get("per_page") != "100" {
				t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
			}
			if r.URL.Query().Get("page") == "1" {
				sets := make([]rrset, 100)
				for i := range sets {
					sets[i] = rrset{Name: fmt.Sprintf("h%d", i), Type: "AAAA", TTL: 600, Values: []string{"2001:db8::1"}}
				}
				json.NewEncoder(w).Encode(sets)
				return
			}
			json.NewEncoder(w).Encode([]rrset{{Name: "last", Type: "AAAA", TTL: 600, Values: []string{"2001:db8::2"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	records, err := NewClient("test-token", WithBaseURL(server.URL)).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pages) != 2 || pages[0] != "1" || pages[1] != "2" {
		t.Fatalf("pages = %v", pages)
	}
	if len(records) != 101 {
		t.Fatalf("got %d records, want 101", len(records))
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
