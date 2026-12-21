package infomaniak

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerkit"
)

// successJSON 包装 Infomaniak 成功响应。
func successJSON(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"result": "success",
		"data":   data,
	}); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

// respondZoneOK 响应 zoneExists 的 GET /2/zones/{zone}/records。
func respondZoneOK(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/2/zones/") && strings.HasSuffix(r.URL.Path, "/records") {
		successJSON(t, w, []dnsRecord{})
		return true
	}
	return false
}

// TestClient_GetRecords 验证 GetRecords 解析、Bearer 认证与 Zone 回填。
func TestClient_GetRecords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing or invalid Authorization header")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/2/domains/example.com/zones"):
			successJSON(t, w, []map[string]string{{"fqdn": "example.com"}})
		case strings.HasSuffix(r.URL.Path, "/2/zones/example.com/records"):
			successJSON(t, w, []dnsRecord{
				{ID: 42, Type: "AAAA", Source: "www", Target: "2001:db8::1", TTL: 600},
				{ID: 43, Type: "A", Source: "www", Target: "1.2.3.4", TTL: 600},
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
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].ID != "42" {
		t.Errorf("expected ID 42, got %s", records[0].ID)
	}
	if records[0].Name != "www.example.com" {
		t.Errorf("expected www.example.com, got %s", records[0].Name)
	}
	if records[0].Zone != "example.com" {
		t.Errorf("expected Zone example.com, got %s", records[0].Zone)
	}
	if records[0].Value != "2001:db8::1" {
		t.Errorf("expected 2001:db8::1, got %s", records[0].Value)
	}
}

// TestClient_GetRecords_Apex 验证 apex source（zone 自身或空）拼成根域名。
func TestClient_GetRecords_Apex(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/domains/"):
			successJSON(t, w, []map[string]string{{"fqdn": "example.com"}})
		case strings.Contains(r.URL.Path, "/records"):
			successJSON(t, w, []dnsRecord{
				{ID: 1, Type: "AAAA", Source: "example.com", Target: "2001:db8::9", TTL: 300},
				{ID: 2, Type: "AAAA", Source: "", Target: "2001:db8::a", TTL: 300},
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
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d", len(records))
	}
	for _, rec := range records {
		if rec.Name != "example.com" || rec.Zone != "example.com" {
			t.Fatalf("unexpected apex record: %+v", rec)
		}
	}
}

// TestClient_GetRecords_ZoneCandidates 验证 domains API 失败时按 ZoneCandidates 探测。
func TestClient_GetRecords_ZoneCandidates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/domains/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error"})
		case r.URL.Path == "/2/zones/example.com/records":
			successJSON(t, w, []dnsRecord{
				{ID: 7, Type: "AAAA", Source: "www", Target: "2001:db8::7", TTL: 600},
			})
		case strings.HasPrefix(r.URL.Path, "/2/zones/") && strings.HasSuffix(r.URL.Path, "/records"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error"})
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
	if len(records) != 1 || records[0].Zone != "example.com" {
		t.Fatalf("unexpected records: %+v", records)
	}
}

// TestClient_AddRecord 验证 AddRecord 发送 POST，apex source 为空字符串。
func TestClient_AddRecord(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondZoneOK(t, w, r) {
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/2/zones/example.com/records") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		successJSON(t, w, map[string]any{"id": 99})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Source != "" {
		t.Errorf("expected apex source empty, got %q", gotBody.Source)
	}
	if gotBody.Type != "AAAA" || gotBody.Target != "2001:db8::1" || gotBody.TTL != 600 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_AddRecord_Subdomain 验证子域名 source 为相对主机名。
func TestClient_AddRecord_Subdomain(t *testing.T) {
	var gotBody createRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondZoneOK(t, w, r) {
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		successJSON(t, w, map[string]any{"id": 100})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Source != "www" {
		t.Errorf("expected source www, got %q", gotBody.Source)
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 发送 PUT。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody updateRecordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondZoneOK(t, w, r) {
			return
		}
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/records/42") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		successJSON(t, w, map[string]any{"id": 42})
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "42", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::3", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Target != "2001:db8::3" || gotBody.TTL != 600 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 发送 DELETE。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondZoneOK(t, w, r) {
			return
		}
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/records/42") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		successJSON(t, w, true)
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "42", Name: "www.example.com", Zone: "example.com",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_APIError 验证非 success / 非 2xx 错误透传。
func TestClient_APIError(t *testing.T) {
	t.Run("http status", func(t *testing.T) {
		var hits int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error", "error": "unauthorized"})
		}))
		defer server.Close()

		client := NewClient("bad-token", WithBaseURL(server.URL))
		_, err := client.GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "401") {
			t.Errorf("expected status 401 in error, got: %v", err)
		}
		if hits != 1 {
			t.Errorf("auth error should abort after first probe, got %d requests", hits)
		}
	})

	t.Run("result not success", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				successJSON(t, w, []dnsRecord{})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error"})
		}))
		defer server.Close()

		client := NewClient("tok", WithBaseURL(server.URL))
		err := client.AddRecord(t.Context(), ddns.RecordInfo{
			Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), `result="error"`) {
			t.Errorf("unexpected error: %v", err)
		}
	})
}

// TestClient_FindZone_AbortOnUnauthorized 验证 zoneExists 遇 401 立即中止，不继续候选。
func TestClient_FindZone_AbortOnUnauthorized(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch {
		case strings.Contains(r.URL.Path, "/domains/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error"})
		case strings.HasSuffix(r.URL.Path, "/records"):
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "error"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("bad-token", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected 401 abort, got: %v", err)
	}
	for _, p := range paths {
		if strings.Contains(p, "/zones/example.com/") {
			t.Fatalf("should abort before shorter candidate, paths=%v", paths)
		}
	}
}

// TestClassifyZoneErr 覆盖 ClassifyZoneHTTP 映射与非 HTTP 错误中止。
func TestClassifyZoneErr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want providerkit.ZoneProbeAction
	}{
		{name: "404", err: &httpStatusError{status: http.StatusNotFound}, want: providerkit.ZoneTryNext},
		{name: "401", err: &httpStatusError{status: http.StatusUnauthorized}, want: providerkit.ZoneAbort},
		{name: "403", err: &httpStatusError{status: http.StatusForbidden}, want: providerkit.ZoneAbort},
		{name: "500", err: &httpStatusError{status: http.StatusInternalServerError}, want: providerkit.ZoneAbort},
		{name: "other", err: errors.New("decode"), want: providerkit.ZoneAbort},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := classifyZoneErr(tt.err); got != tt.want {
				t.Errorf("classifyZoneErr() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRecordSourceName 验证 source/name 互转辅助函数。
func TestRecordSourceName(t *testing.T) {
	if got := recordSource("example.com", "example.com"); got != "" {
		t.Errorf("apex source = %q", got)
	}
	if got := recordSource("www.example.com", "example.com"); got != "www" {
		t.Errorf("sub source = %q", got)
	}
	if got := recordName("www", "example.com"); got != "www.example.com" {
		t.Errorf("sub name = %q", got)
	}
	if got := recordName("example.com", "example.com"); got != "example.com" {
		t.Errorf("apex name = %q", got)
	}
	if got := recordName("", "example.com"); got != "example.com" {
		t.Errorf("empty source name = %q", got)
	}
}

// TestClient_GetRecords_Pagination 验证 records 列表按 page/pages 翻页。
func TestClient_GetRecords_Pagination(t *testing.T) {
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/2/domains/example.com/zones"):
			successJSON(t, w, []map[string]string{{"fqdn": "example.com"}})
		case strings.HasSuffix(r.URL.Path, "/2/zones/example.com/records"):
			pages = append(pages, r.URL.Query().Get("page"))
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"page":   1,
					"pages":  2,
					"data": []dnsRecord{
						{ID: 1, Type: "AAAA", Source: "www", Target: "2001:db8::1", TTL: 600},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"page":   2,
				"pages":  2,
				"data": []dnsRecord{
					{ID: 2, Type: "AAAA", Source: "api", Target: "2001:db8::2", TTL: 600},
				},
			})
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
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
}
