package luadns

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 启动模拟 LuaDNS 的服务，校验 Basic 认证并处理 /zones；其余路由交给 handle。
func newTestServer(t *testing.T, zoneLists *atomic.Int32, handle func(w http.ResponseWriter, r *http.Request, body string)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "me@example.com" || pass != "test-key" {
			t.Errorf("unexpected basic auth: %q %q %v", user, pass, ok)
		}
		if r.URL.Path == "/zones" {
			if zoneLists != nil {
				zoneLists.Add(1)
			}
			w.Header().Set("X-Total-Pages", "1")
			_, _ = w.Write([]byte(`[{"id":7,"name":"other.org"},{"id":123,"name":"example.com"}]`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		handle(w, r, string(raw))
	}))
}

// TestClient_GetRecords 验证 zone 探测、数字 ID 解析、去尾点与类型过滤。
func TestClient_GetRecords(t *testing.T) {
	server := newTestServer(t, nil, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/zones/123/records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("X-Total-Pages", "1")
		_, _ = w.Write([]byte(`[
			{"id":1,"name":"www.example.com.","type":"AAAA","content":"2001:db8::1","ttl":600},
			{"id":2,"name":"example.com.","type":"AAAA","content":"2001:db8::2","ttl":300},
			{"id":3,"name":"www.example.com.","type":"A","content":"192.0.2.1","ttl":600}]`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if r := records[0]; r.ID != "1" || r.Name != "www.example.com" || r.Zone != "example.com" || r.Value != "2001:db8::1" || r.TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", r)
	}
	if records[1].Name != "example.com" {
		t.Errorf("unexpected apex name: %q", records[1].Name)
	}
}

// TestClient_GetRecords_Paginated 验证 records 按 X-Total-Pages 多页拉取。
func TestClient_GetRecords_Paginated(t *testing.T) {
	var recordGETs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "me@example.com" || pass != "test-key" {
			t.Errorf("unexpected basic auth: %q %q %v", user, pass, ok)
		}
		switch r.URL.Path {
		case "/zones":
			w.Header().Set("X-Total-Pages", "1")
			_, _ = w.Write([]byte(`[{"id":123,"name":"example.com"}]`))
		case "/zones/123/records":
			recordGETs.Add(1)
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page == 0 {
				page = 1
			}
			w.Header().Set("X-Total-Pages", "2")
			switch page {
			case 1:
				_, _ = w.Write([]byte(`[{"id":1,"name":"a.example.com.","type":"AAAA","content":"2001:db8::1","ttl":600}]`))
			case 2:
				_, _ = w.Write([]byte(`[{"id":2,"name":"b.example.com.","type":"AAAA","content":"2001:db8::2","ttl":300}]`))
			default:
				t.Errorf("unexpected records page: %d", page)
				_, _ = w.Write([]byte(`[]`))
			}
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n := recordGETs.Load(); n != 2 {
		t.Errorf("expected 2 record list GETs, got %d", n)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records across pages, got %+v", records)
	}
	if records[0].ID != "1" || records[1].ID != "2" {
		t.Errorf("unexpected record IDs: %+v", records)
	}
}

// TestClient_ListZones_Paginated 验证 zones 按 X-Total-Pages 多页拉取并缓存全部 ID。
func TestClient_ListZones_Paginated(t *testing.T) {
	var zoneGETs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "me@example.com" || pass != "test-key" {
			t.Errorf("unexpected basic auth: %q %q %v", user, pass, ok)
		}
		if r.URL.Path != "/zones" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		zoneGETs.Add(1)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		limit := r.URL.Query().Get("limit")
		if limit != strconv.Itoa(pageLimit) {
			t.Errorf("unexpected limit: %q", limit)
		}
		w.Header().Set("X-Total-Pages", "2")
		switch page {
		case 1:
			_, _ = w.Write([]byte(`[{"id":7,"name":"other.org"}]`))
		case 2:
			_, _ = w.Write([]byte(`[{"id":123,"name":"example.com"}]`))
		default:
			t.Errorf("unexpected zones page: %d", page)
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	id, err := client.zoneID(t.Context(), "example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "123" {
		t.Errorf("unexpected zone id: %q", id)
	}
	if n := zoneGETs.Load(); n != 2 {
		t.Errorf("expected 2 zone list GETs, got %d", n)
	}
	// 第二页命中后，other.org 也应已缓存，无需再请求。
	otherID, err := client.zoneID(t.Context(), "other.org")
	if err != nil {
		t.Fatalf("cached other.org: %v", err)
	}
	if otherID != "7" {
		t.Errorf("unexpected other.org id: %q", otherID)
	}
	if n := zoneGETs.Load(); n != 2 {
		t.Errorf("zone list should stay cached, got %d lookups", n)
	}
}

// TestClient_AddRecord 验证 POST 请求体（带尾点完整记录名）与 zone ID 缓存。
func TestClient_AddRecord(t *testing.T) {
	var gotBody recordBody
	var zoneLists atomic.Int32
	server := newTestServer(t, &zoneLists, func(w http.ResponseWriter, r *http.Request, body string) {
		if r.Method != http.MethodPost || r.URL.Path != "/zones/123/records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.Unmarshal([]byte(body), &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		_, _ = w.Write([]byte(`{"id":9}`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	rec := ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600}
	for range 2 {
		if err := client.AddRecord(t.Context(), rec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if gotBody != (recordBody{Name: "www.example.com.", Type: "AAAA", Content: "2001:db8::1", TTL: 600}) {
		t.Errorf("unexpected body: %+v", gotBody)
	}
	if n := zoneLists.Load(); n != 1 {
		t.Errorf("zone list should be cached, got %d lookups", n)
	}
}

// TestClient_AddRecord_EmptyZone 验证 Zone 为空时经 ResolveZone 再写。
func TestClient_AddRecord_EmptyZone(t *testing.T) {
	var gotBody recordBody
	server := newTestServer(t, nil, func(w http.ResponseWriter, r *http.Request, body string) {
		if r.Method != http.MethodPost || r.URL.Path != "/zones/123/records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.Unmarshal([]byte(body), &gotBody)
		_, _ = w.Write([]byte(`{"id":9}`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "www.example.com." {
		t.Errorf("unexpected body name: %q", gotBody.Name)
	}
}

// TestClient_AddRecord_Apex 验证 apex 记录名为根域加尾点。
func TestClient_AddRecord_Apex(t *testing.T) {
	var gotBody recordBody
	server := newTestServer(t, nil, func(w http.ResponseWriter, _ *http.Request, body string) {
		_ = json.Unmarshal([]byte(body), &gotBody)
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "example.com." || gotBody.TTL != ddns.DefaultTTL {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_ModifyRecord 验证 PUT 路径与请求体。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody recordBody
	server := newTestServer(t, nil, func(w http.ResponseWriter, r *http.Request, body string) {
		if r.Method != http.MethodPut || r.URL.Path != "/zones/123/records/5" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.Unmarshal([]byte(body), &gotBody)
		_, _ = w.Write([]byte(`{"id":5}`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "5", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody != (recordBody{Name: "www.example.com.", Type: "AAAA", Content: "2001:db8::2", TTL: 300}) {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_DeleteRecord 验证 DELETE 路径。
func TestClient_DeleteRecord(t *testing.T) {
	server := newTestServer(t, nil, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.Method != http.MethodDelete || r.URL.Path != "/zones/123/records/5" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":5}`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	if err := client.DeleteRecord(t.Context(), ddns.RecordInfo{ID: "5", Name: "www.example.com", Zone: "example.com"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ZoneNotFound 验证 zone 不在账号下时返回错误。
func TestClient_ZoneNotFound(t *testing.T) {
	server := newTestServer(t, nil, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = w.Write([]byte(`[]`))
	})
	defer server.Close()

	client := NewClient("me@example.com", "test-key", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "www.missing.net", "AAAA"); err == nil {
		t.Fatal("expected zone not found error")
	}
	if err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "www.missing.net", Zone: "missing.net", Type: "AAAA", Value: "2001:db8::1"}); err == nil {
		t.Fatal("expected zone not found error on add")
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
	}))
	defer server.Close()

	client := NewClient("me@example.com", "bad-key", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err == nil {
		t.Fatal("expected error, got nil")
	}
}
