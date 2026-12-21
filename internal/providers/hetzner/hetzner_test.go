package hetzner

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
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("missing Authorization header")
				}
				switch {
				case strings.HasPrefix(r.URL.Path, "/v1/zones/example.com"):
					json.NewEncoder(w).Encode(zoneResponse{Zone: zone{ID: 99, Name: "example.com."}})
				case strings.Contains(r.URL.Path, "/rrsets") && r.URL.RawQuery != "":
					json.NewEncoder(w).Encode(map[string]any{
						"rrsets": []map[string]any{{
							"id": "rs1", "name": "www", "type": "AAAA", "ttl": 600,
							"records": []map[string]string{{"value": "2001:db8::1"}},
						}},
					})
				case strings.Contains(r.URL.Path, "/rrsets/www/AAAA"):
					json.NewEncoder(w).Encode(rrsetResponse{RRSet: rrset{
						ID: "rs1", Name: "www", Type: "AAAA", TTL: 600,
						Records: []rrRecord{{Value: "2001:db8::1"}},
					}})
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
				if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "add_records") {
					w.WriteHeader(http.StatusOK)
					return
				}
				json.NewEncoder(w).Encode(zoneResponse{Zone: zone{ID: 99, Name: "example.com."}})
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
				if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "set_records") {
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rrsets/www/AAAA") {
					json.NewEncoder(w).Encode(rrsetResponse{RRSet: rrset{
						ID: "rs1", Name: "www", Type: "AAAA", TTL: 600,
						Records: []rrRecord{{Value: "2001:db8::1"}},
					}})
					return
				}
				json.NewEncoder(w).Encode(zoneResponse{Zone: zone{ID: 99, Name: "example.com."}})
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
			name: "ApiError",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "forbidden", http.StatusForbidden)
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "www.example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				// 区域探测遇到 403 必须向上返回，不得伪装成 zone not found。
				if strings.Contains(strings.ToLower(err.Error()), "not found") {
					t.Errorf("auth error must not be masked as not found: %v", err)
				}
				if !strings.Contains(err.Error(), "403") {
					t.Errorf("expected 403 status in error, got: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "remove_records") {
					w.WriteHeader(http.StatusOK)
					return
				}
				json.NewEncoder(w).Encode(zoneResponse{Zone: zone{ID: 99, Name: "example.com."}})
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					Name: "www.example.com", Zone: "example.com", ID: "rs1|2001:db8::1", Type: "AAAA", Value: "2001:db8::1",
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
			client := NewClient("test-token", WithBaseURL(server.URL+"/v1"))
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
