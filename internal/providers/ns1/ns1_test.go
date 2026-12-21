package ns1

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 启动模拟 NS1 的服务，校验 X-NSONE-Key 并将请求交给 handle。
func newTestServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-NSONE-Key"); got != "test-key" {
			t.Errorf("unexpected X-NSONE-Key: %q", got)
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
	return NewClient("test-key", WithBaseURL(srv.URL+"/v1"))
}

// TestClient_GetRecords 验证 zone 探测（404 后继续）、类型过滤与 answer 展开。
func TestClient_GetRecords(t *testing.T) {
	var probed []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		probed = append(probed, r.URL.Path)
		if r.URL.Path != "/v1/zones/example.com" {
			http.Error(w, `{"message":"zone not found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"zone":"example.com","records":[
			{"domain":"www.example.com","type":"AAAA","ttl":300,"short_answers":["2001:db8::1","2001:db8::2"]},
			{"domain":"example.com","type":"AAAA","ttl":600,"short_answers":["2001:db8::9"]},
			{"domain":"www.example.com","type":"A","ttl":300,"short_answers":["192.0.2.1"]}
		]}`))
	})
	defer server.Close()

	records, err := newClient(server).GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(probed) != 2 || probed[0] != "/v1/zones/www.example.com" {
		t.Errorf("unexpected probe order: %v", probed)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %+v", records)
	}
	if records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].Zone != "example.com" || records[0].TTL != 300 {
		t.Errorf("unexpected record: %+v", records[0])
	}
	if records[0].ValueFromID() != "2001:db8::1" {
		t.Errorf("ID should carry value, got %q", records[0].ID)
	}
	if records[2].Name != "example.com" {
		t.Errorf("unexpected apex record: %+v", records[2])
	}
}

// TestClient_GetRecords_Errors 验证 zone 不存在与鉴权失败的错误路径。
func TestClient_GetRecords_Errors(t *testing.T) {
	t.Run("zone not found", func(t *testing.T) {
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
			http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
		})
		defer server.Close()
		_, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
		if err == nil || !strings.Contains(err.Error(), "status 401") {
			t.Fatalf("expected 401 error, got %v", err)
		}
	})
}

// TestClient_AddRecord 验证 PUT 路径与请求体（apex / 子域名）。
func TestClient_AddRecord(t *testing.T) {
	tests := []struct {
		name     string
		record   ddns.RecordInfo
		wantPath string
		wantName string
	}{
		{"sub", ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 300}, "/v1/zones/example.com/www.example.com/AAAA", "www.example.com"},
		{"apex", ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 300}, "/v1/zones/example.com/example.com/AAAA", "example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				if r.Method != http.MethodPut || r.URL.Path != tt.wantPath {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var got struct {
					Zone    string `json:"zone"`
					Domain  string `json:"domain"`
					Type    string `json:"type"`
					TTL     int    `json:"ttl"`
					Answers []struct {
						Answer []string `json:"answer"`
					} `json:"answers"`
				}
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("unmarshal body: %v", err)
				}
				if got.Zone != "example.com" || got.Domain != tt.wantName || got.Type != "AAAA" || got.TTL != 300 ||
					len(got.Answers) != 1 || len(got.Answers[0].Answer) != 1 || got.Answers[0].Answer[0] != "2001:db8::1" {
					t.Errorf("unexpected body: %s", body)
				}
				_, _ = w.Write([]byte(`{}`))
			})
			defer server.Close()
			if err := newClient(server).AddRecord(t.Context(), tt.record); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestClient_ModifyRecord 验证 GET 后替换匹配 answer，并保留兄弟 answer。
func TestClient_ModifyRecord(t *testing.T) {
	const path = "/v1/zones/example.com/www.example.com/AAAA"
	var methods []string
	var postBody string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		methods = append(methods, r.Method)
		if r.URL.Path != path {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"ttl":300,"answers":[{"answer":["2001:db8::1"]},{"answer":["2001:db8::9"]}]}`))
			return
		}
		postBody = string(body)
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()
	err := newClient(server).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "www.example.com|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Join(methods, ",") != "GET,POST" {
		t.Errorf("unexpected methods: %v", methods)
	}
	if !strings.Contains(postBody, "2001:db8::2") || !strings.Contains(postBody, "2001:db8::9") || strings.Contains(postBody, "2001:db8::1") {
		t.Errorf("unexpected body (must replace target, keep sibling): %s", postBody)
	}
}

// TestClient_ModifyRecord_MultiAnswer 验证无匹配时的空集单值与追加保留行为。
func TestClient_ModifyRecord_MultiAnswer(t *testing.T) {
	const path = "/v1/zones/example.com/www.example.com/AAAA"
	record := ddns.RecordInfo{
		ID: "www.example.com|2001:db8::missing", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	}

	t.Run("empty answers posts single", func(t *testing.T) {
		var methods []string
		var postBody string
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
			methods = append(methods, r.Method)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"ttl":300,"answers":[]}`))
				return
			}
			postBody = string(body)
			_, _ = w.Write([]byte(`{}`))
		})
		defer server.Close()
		if err := newClient(server).ModifyRecord(t.Context(), record); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(methods, ",") != "GET,POST" {
			t.Errorf("unexpected methods: %v", methods)
		}
		var got struct {
			Answers []struct {
				Answer []string `json:"answer"`
			} `json:"answers"`
		}
		if err := json.Unmarshal([]byte(postBody), &got); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		if len(got.Answers) != 1 || len(got.Answers[0].Answer) != 1 || got.Answers[0].Answer[0] != "2001:db8::2" {
			t.Errorf("expected single new answer, got %s", postBody)
		}
	})

	t.Run("no match appends keeps others", func(t *testing.T) {
		var methods []string
		var postBody string
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
			methods = append(methods, r.Method)
			if r.URL.Path != path {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"ttl":300,"answers":[{"answer":["2001:db8::9"]}]}`))
				return
			}
			postBody = string(body)
			_, _ = w.Write([]byte(`{}`))
		})
		defer server.Close()
		if err := newClient(server).ModifyRecord(t.Context(), record); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(methods, ",") != "GET,POST" {
			t.Errorf("unexpected methods: %v", methods)
		}
		if !strings.Contains(postBody, "2001:db8::9") || !strings.Contains(postBody, "2001:db8::2") {
			t.Errorf("expected append while keeping sibling: %s", postBody)
		}
		var got struct {
			Answers []struct {
				Answer []string `json:"answer"`
			} `json:"answers"`
		}
		if err := json.Unmarshal([]byte(postBody), &got); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		if len(got.Answers) != 2 {
			t.Errorf("expected 2 answers, got %s", postBody)
		}
	})
}

// TestClient_DeleteRecord 验证单 answer 时删除整个 RRset，多 answer 时仅移除目标值。
func TestClient_DeleteRecord(t *testing.T) {
	const path = "/v1/zones/example.com/www.example.com/AAAA"
	record := ddns.RecordInfo{
		ID: "www.example.com|2001:DB8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	}

	t.Run("single answer deletes rrset", func(t *testing.T) {
		var methods []string
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			methods = append(methods, r.Method)
			if r.URL.Path != path {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"ttl":300,"answers":[{"answer":["2001:db8::1"]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		})
		defer server.Close()
		if err := newClient(server).DeleteRecord(t.Context(), record); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(methods, ",") != "GET,DELETE" {
			t.Errorf("unexpected methods: %v", methods)
		}
	})

	t.Run("multi answer keeps others", func(t *testing.T) {
		var methods []string
		var postBody string
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
			methods = append(methods, r.Method)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"ttl":300,"answers":[{"answer":["2001:db8::1"]},{"answer":["2001:db8::2"]}]}`))
				return
			}
			postBody = string(body)
			_, _ = w.Write([]byte(`{}`))
		})
		defer server.Close()
		if err := newClient(server).DeleteRecord(t.Context(), record); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(methods, ",") != "GET,POST" {
			t.Errorf("unexpected methods: %v", methods)
		}
		if !strings.Contains(postBody, "2001:db8::2") || strings.Contains(postBody, "2001:db8::1") {
			t.Errorf("unexpected remaining body: %s", postBody)
		}
	})

	t.Run("missing rrset is ok", func(t *testing.T) {
		server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.NotFound(w, r)
		})
		defer server.Close()
		if err := newClient(server).DeleteRecord(t.Context(), record); err != nil {
			t.Fatalf("expected nil for missing rrset, got %v", err)
		}
	})
}

// TestClient_DeleteRecord_EmptyValue 验证缺少 ID/值时拒绝删除，避免清空整个 RRset。
func TestClient_DeleteRecord_EmptyValue(t *testing.T) {
	client := NewClient("test-key")
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err == nil {
		t.Fatal("空 ID/值的 Delete 应失败")
	}
}

// TestClient_GetRecords_Pagination 验证 zone 记录跟随 Link rel=next。
func TestClient_GetRecords_Pagination(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Path != "/v1/zones/example.com" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("after") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/v1/zones/example.com?after=page2>; rel="next"`, "http://"+r.Host))
			_, _ = w.Write([]byte(`{"zone":"example.com","records":[
				{"domain":"www.example.com","type":"AAAA","ttl":300,"short_answers":["2001:db8::1"]}
			]}`))
			return
		}
		_, _ = w.Write([]byte(`{"zone":"example.com","records":[
			{"domain":"api.example.com","type":"AAAA","ttl":300,"short_answers":["2001:db8::2"]}
		]}`))
	})
	defer server.Close()

	records, err := newClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
}

// TestClient_WriteWithoutZoneHint 验证 Zone 为空时先探测 zone 再写入。
func TestClient_WriteWithoutZoneHint(t *testing.T) {
	var paths []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodGet {
			if r.URL.Path != "/v1/zones/example.co.uk" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"zone":"example.co.uk","records":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()
	err := newClient(server).AddRecord(t.Context(), ddns.RecordInfo{Name: "www.example.co.uk", Type: "AAAA", Value: "2001:db8::1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	last := paths[len(paths)-1]
	if last != "PUT /v1/zones/example.co.uk/www.example.co.uk/AAAA" {
		t.Errorf("unexpected requests: %v", paths)
	}
}
