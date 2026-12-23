package hostinger

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 校验 Bearer 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected auth: %s", r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		handle(w, r, body)
	}))
}

// newClient 创建指向测试服务的客户端。
func newClient(srv *httptest.Server) *Client {
	return NewClient("test-token", WithBaseURL(srv.URL))
}

// TestClient_GetRecords 验证 zone 探测、类型过滤、apex 与禁用记录跳过。
func TestClient_GetRecords(t *testing.T) {
	var probed []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		probed = append(probed, r.URL.Path)
		if r.URL.Path != "/zones/example.com" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[
			{"name":"www","type":"AAAA","ttl":600,"records":[{"content":"2001:db8::1","is_disabled":false}]},
			{"name":"www","type":"A","ttl":600,"records":[{"content":"192.0.2.1","is_disabled":false}]},
			{"name":"@","type":"AAAA","ttl":300,"records":[{"content":"2001:db8::9","is_disabled":false},{"content":"2001:db8::8","is_disabled":true}]}
		]`))
	})
	defer server.Close()

	client := newClient(server)
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(probed) < 2 || probed[0] != "/zones/www.example.com" {
		t.Errorf("unexpected probe order: %v", probed)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA records, got %+v", records)
	}
	if records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].ID != "www|AAAA|2001:db8::1" {
		t.Errorf("unexpected record 0: %+v", records[0])
	}
	if records[1].Name != "example.com" {
		t.Errorf("unexpected apex record: %+v", records[1])
	}

	if _, err := client.GetRecords(t.Context(), "www.example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_GetRecords_Errors 验证 zone 不存在与鉴权失败。
func TestClient_GetRecords_Errors(t *testing.T) {
	t.Run("not_found", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.NotFound(w, r)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "www.example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "zone not found") {
			t.Fatalf("expected zone not found, got %v", err)
		}
	})
	t.Run("unauthorized", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Error(w, `{"message":"Unauthenticated"}`, http.StatusUnauthorized)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "status 401") {
			t.Fatalf("expected 401, got %v", err)
		}
	})
}

// TestClient_AddRecord 验证 POST 请求体与 apex 名称。
func TestClient_AddRecord(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodPost || r.URL.Path != "/zones/example.com/records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var got addBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got != (addBody{Name: "@", Type: "AAAA", Content: "2001:db8::1", TTL: 600}) {
			t.Errorf("body = %+v", got)
		}
		_, _ = w.Write([]byte(`{"message":"Request accepted"}`))
	})
	defer server.Close()
	err := newClient(server).AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_ModifyRecord 验证 PATCH 使用 ID 中的旧值。
func TestClient_ModifyRecord(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodPatch || r.URL.Path != "/zones/example.com/records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var got patchBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		want := patchBody{Name: "www", Type: "AAAA", Content: "2001:db8::1", NewContent: "2001:db8::2", TTL: 600}
		if got != want {
			t.Errorf("body = %+v, want %+v", got, want)
		}
		_, _ = w.Write([]byte(`{"message":"Request accepted"}`))
	})
	defer server.Close()
	err := newClient(server).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www|AAAA|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DELETE 过滤器带 content。
func TestClient_DeleteRecord(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodDelete || r.URL.Path != "/zones/example.com" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var got deleteBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(got.Filters) != 1 || got.Filters[0].Content != "2001:db8::1" || got.Filters[0].Name != "www" {
			t.Errorf("unexpected filters: %+v", got)
		}
		_, _ = w.Write([]byte(`{"message":"Request accepted"}`))
	})
	defer server.Close()
	err := newClient(server).DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "www|AAAA|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_WriteWithoutZoneHint 验证 Zone 为空时先探测再写入。
func TestClient_WriteWithoutZoneHint(t *testing.T) {
	var last string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		last = r.Method + " " + r.URL.Path
		if r.Method == http.MethodGet {
			if r.URL.Path != "/zones/example.co.uk" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`{"message":"Request accepted"}`))
	})
	defer server.Close()
	err := newClient(server).AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.co.uk", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if last != "POST /zones/example.co.uk/records" {
		t.Errorf("unexpected last request: %s", last)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	c := NewClient("t", WithHTTPClient(http.DefaultClient), WithBaseURL("http://example.invalid/"))
	if c.httpClient != http.DefaultClient || c.baseURL != "http://example.invalid" {
		t.Fatalf("options not applied: %+v", c)
	}
}

// TestClient_ModifyRecord_MissingOld 验证缺少旧值时拒绝修改。
func TestClient_ModifyRecord_MissingOld(t *testing.T) {
	err := NewClient("t", WithBaseURL("http://127.0.0.1:1")).ModifyRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2",
	})
	if err == nil || !strings.Contains(err.Error(), "current record value") {
		t.Fatalf("expected missing value error, got %v", err)
	}
}

// TestHelpers 覆盖名称规范化辅助函数。
func TestHelpers(t *testing.T) {
	if relativeName("www.example.com", "example.com") != "www" {
		t.Fatal("relative fqdn")
	}
	if relativeName("@", "example.com") != "@" || fqdn("example.com", "@") != "example.com" {
		t.Fatal("apex")
	}
	if fqdn("example.com", "www") != "www.example.com" {
		t.Fatal("fqdn")
	}
	got := replaceValue([]zoneValue{{Content: "a"}, {Content: "b"}}, "b", "a")
	if len(got) != 1 || got[0].Content != "a" {
		t.Fatalf("replace dedup = %+v", got)
	}
	got = removeValue([]zoneValue{{Content: "a"}, {Content: "b"}}, "a")
	if len(got) != 1 || got[0].Content != "b" {
		t.Fatalf("remove = %+v", got)
	}
}

// TestClient_DeleteRecord_RequiresValue 验证空值删除会被拒绝，避免清空整个 RRset。
func TestClient_DeleteRecord_RequiresValue(t *testing.T) {
	err := NewClient("t", WithBaseURL("http://127.0.0.1:1")).DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err == nil || !strings.Contains(err.Error(), "record value is required") {
		t.Fatalf("expected missing value error, got %v", err)
	}
}

// TestClient_ModifyRecord_DisabledConflict 验证 409 时 PUT overwrite 并保留 disabled 值。
func TestClient_ModifyRecord_DisabledConflict(t *testing.T) {
	var put putZoneBody
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodPatch:
			http.Error(w, `{"message":"conflict"}`, http.StatusConflict)
		case r.Method == http.MethodGet && r.URL.Path == "/zones/example.com":
			_, _ = w.Write([]byte(`[{"name":"www","type":"AAAA","ttl":600,"records":[
				{"content":"2001:db8::1","is_disabled":false},
				{"content":"2001:db8::8","is_disabled":true}
			]}]`))
		case r.Method == http.MethodPut && r.URL.Path == "/zones/example.com":
			if err := json.Unmarshal(body, &put); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			_, _ = w.Write([]byte(`{"message":"Request accepted"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	err := newClient(server).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www|AAAA|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !put.Overwrite || len(put.Zone) != 1 || len(put.Zone[0].Records) != 2 {
		t.Fatalf("put = %+v", put)
	}
	if put.Zone[0].Records[0].Content != "2001:db8::2" || put.Zone[0].Records[1].Content != "2001:db8::8" || !put.Zone[0].Records[1].IsDisabled {
		t.Fatalf("records = %+v", put.Zone[0].Records)
	}
}
