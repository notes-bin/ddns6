package namecom

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 启动模拟 Name.com 的服务，校验 Basic 认证并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "test-user" || pass != "test-token" {
			t.Errorf("unexpected basic auth: %q %q %v", user, pass, ok)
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
	return NewClient("test-user", "test-token", WithBaseURL(srv.URL+"/v4"))
}

// TestClient_GetRecords 验证域名探测、分页、类型过滤与 apex 名称。
func TestClient_GetRecords(t *testing.T) {
	var probed []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v4/domains/") && !strings.HasSuffix(r.URL.Path, "/records"):
			probed = append(probed, r.URL.Path)
			if r.URL.Path != "/v4/domains/example.com" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"domainName":"example.com"}`))
		case r.URL.Path == "/v4/domains/example.com/records":
			if r.URL.Query().Get("perPage") != "1000" {
				t.Errorf("unexpected perPage: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`{"records":[
					{"id":3,"domainName":"example.com","host":"","type":"AAAA","answer":"2001:db8::9","ttl":600}
				]}`))
				return
			}
			_, _ = w.Write([]byte(`{"records":[
				{"id":1,"domainName":"example.com","host":"www","type":"AAAA","answer":"2001:db8::1","ttl":300},
				{"id":2,"domainName":"example.com","host":"www","type":"A","answer":"192.0.2.1","ttl":300}
			],"nextPage":2,"lastPage":2}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	client := newClient(server)
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(probed) != 2 || probed[0] != "/v4/domains/www.example.com" {
		t.Errorf("unexpected probe order: %v", probed)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA records, got %+v", records)
	}
	if records[0].ID != "1" || records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].Zone != "example.com" {
		t.Errorf("unexpected record 0: %+v", records[0])
	}
	if records[1].ID != "3" || records[1].Name != "example.com" {
		t.Errorf("unexpected apex record: %+v", records[1])
	}

	// 第二次查询应命中 zone 缓存
	probed = nil
	if _, err := client.GetRecords(t.Context(), "www.example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(probed) != 0 {
		t.Errorf("expected zone cache hit, probed %v", probed)
	}
}

// TestClient_GetRecords_Errors 验证域名不存在与鉴权失败。
func TestClient_GetRecords_Errors(t *testing.T) {
	t.Run("domain_not_found", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.NotFound(w, r)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "www.example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "domain not found") {
			t.Fatalf("expected domain not found, got %v", err)
		}
	})
	t.Run("unauthorized", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "status 401") {
			t.Fatalf("expected 401 error, got %v", err)
		}
	})
}

// TestClient_AddRecord 验证 POST 请求体：apex host 为空、TTL 提升到最小值 300。
func TestClient_AddRecord(t *testing.T) {
	tests := []struct {
		name     string
		record   ddns.RecordInfo
		wantHost string
		wantTTL  int
	}{
		{"sub", ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600}, "www", 600},
		{"apex_min_ttl", ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 60}, "", 300},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				if r.Method != http.MethodPost || r.URL.Path != "/v4/domains/example.com/records" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var got recordBody
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("unmarshal body: %v", err)
				}
				want := recordBody{Host: tt.wantHost, Type: "AAAA", Answer: "2001:db8::1", TTL: tt.wantTTL}
				if got != want {
					t.Errorf("body = %+v, want %+v", got, want)
				}
				_, _ = w.Write([]byte(`{"id":10}`))
			})
			defer server.Close()
			if err := newClient(server).AddRecord(t.Context(), tt.record); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestClient_ModifyRecord 验证 PUT 路径含记录 ID 且请求体完整。
func TestClient_ModifyRecord(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method != http.MethodPut || r.URL.Path != "/v4/domains/example.com/records/42" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var got recordBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		if got != (recordBody{Host: "www", Type: "AAAA", Answer: "2001:db8::2", TTL: 600}) {
			t.Errorf("unexpected body: %+v", got)
		}
		_, _ = w.Write([]byte(`{"id":42}`))
	})
	defer server.Close()
	err := newClient(server).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "42", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DELETE 路径含记录 ID，且 API 错误被返回。
func TestClient_DeleteRecord(t *testing.T) {
	record := ddns.RecordInfo{ID: "42", Name: "www.example.com", Zone: "example.com", Type: "AAAA"}

	t.Run("ok", func(t *testing.T) {
		called := false
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			called = true
			if r.Method != http.MethodDelete || r.URL.Path != "/v4/domains/example.com/records/42" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			_, _ = w.Write([]byte(`{}`))
		})
		defer server.Close()
		if err := newClient(server).DeleteRecord(t.Context(), record); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !called {
			t.Error("server was not called")
		}
	})

	t.Run("api_error", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Error(w, `{"message":"Permission Denied"}`, http.StatusForbidden)
		})
		defer server.Close()
		err := newClient(server).DeleteRecord(t.Context(), record)
		if err == nil || !strings.Contains(err.Error(), "status 403") {
			t.Fatalf("expected 403 error, got %v", err)
		}
	})
}

// TestClient_WriteWithoutZoneHint 验证 Zone 为空时先探测域名再写入。
func TestClient_WriteWithoutZoneHint(t *testing.T) {
	var last string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		last = r.Method + " " + r.URL.Path
		if r.Method == http.MethodGet {
			if r.URL.Path != "/v4/domains/example.co.uk" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"domainName":"example.co.uk"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()
	err := newClient(server).AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.co.uk", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if last != "POST /v4/domains/example.co.uk/records" {
		t.Errorf("unexpected last request: %s", last)
	}
}
