package cloudns

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newTestServer 启动模拟 ClouDNS 的服务，并校验每个请求的认证表单参数。
// wantAuthKey 为期望出现的 auth-id / sub-auth-id 参数名。
func newTestServer(t *testing.T, wantAuthKey string, handle func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.PostForm.Get(wantAuthKey) != "test-id" {
			t.Errorf("expected %s=test-id, got form %v", wantAuthKey, r.PostForm)
		}
		if r.PostForm.Get("auth-password") != "p@ss word" {
			t.Errorf("unexpected auth-password: %q", r.PostForm.Get("auth-password"))
		}
		if wantAuthKey == "sub-auth-id" && r.PostForm.Has("auth-id") {
			t.Error("auth-id must not be sent when sub-auth-id is set")
		}
		handle(w, r)
	}))
}

// zoneOK 写入 get-zone-info 成功响应。
func zoneOK(w http.ResponseWriter) {
	_, _ = w.Write([]byte(`{"name":"example.com","type":"master","zone":"domain","status":"1"}`))
}

// TestClient_GetRecords 验证 zone 探测（从长到短）、记录解析与类型过滤。
func TestClient_GetRecords(t *testing.T) {
	var probed []string
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dns/get-zone-info.json":
			name := r.PostForm.Get("domain-name")
			probed = append(probed, name)
			if name != "example.com" {
				_, _ = w.Write([]byte(`{"status":"Failed","statusDescription":"Invalid domain name."}`))
				return
			}
			zoneOK(w)
		case "/dns/records.json":
			if r.PostForm.Get("domain-name") != "example.com" || r.PostForm.Get("type") != "AAAA" {
				t.Errorf("unexpected form: %v", r.PostForm)
			}
			_, _ = w.Write([]byte(`{
				"101":{"id":"101","type":"AAAA","host":"www","record":"2001:db8::1","ttl":"3600","status":1},
				"102":{"id":"102","type":"AAAA","host":"","record":"2001:db8::2","ttl":900,"status":1},
				"103":{"id":"103","type":"A","host":"www","record":"192.0.2.1","ttl":"3600","status":1}
			}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Join(probed, ",") != "www.example.com,example.com" {
		t.Errorf("unexpected probe order: %v", probed)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if records[0].ID != "101" || records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].TTL != 3600 {
		t.Errorf("unexpected record 0: %+v", records[0])
	}
	if records[1].Name != "example.com" || records[1].Zone != "example.com" || records[1].TTL != 900 {
		t.Errorf("unexpected apex record: %+v", records[1])
	}

	// 再次查询应命中 zone 缓存，不再探测
	probed = nil
	if _, err := client.GetRecords(t.Context(), "www.example.com", "AAAA"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(probed) != 0 {
		t.Errorf("expected zone cache hit, probed %v", probed)
	}
}

// TestClient_GetRecords_Empty 验证无记录（空数组）时返回空列表。
func TestClient_GetRecords_Empty(t *testing.T) {
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dns/get-zone-info.json" {
			zoneOK(w)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil || len(records) != 0 {
		t.Fatalf("expected empty result, got %+v, err %v", records, err)
	}
}

// TestClient_GetRecords_AuthFailure 验证认证失败立即返回硬错误，不含 zone not found。
func TestClient_GetRecords_AuthFailure(t *testing.T) {
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"Failed","statusDescription":"Invalid authentication."}`))
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "Invalid authentication") {
		t.Fatalf("expected auth error, got %v", err)
	}
	if strings.Contains(err.Error(), "zone not found") {
		t.Fatalf("auth failure must not be reported as zone not found, got %v", err)
	}
}

// TestClient_GetRecords_ZoneNotFound 验证所有候选 zone 均不存在时返回 zone not found。
func TestClient_GetRecords_ZoneNotFound(t *testing.T) {
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"Failed","statusDescription":"Missing domain-name."}`))
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	_, err := client.GetRecords(t.Context(), "www.example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "zone not found") {
		t.Fatalf("expected zone not found error, got %v", err)
	}
}

// TestClient_AddRecord 验证 AddRecord 参数：apex host 为空、TTL 向上取整到允许值。
func TestClient_AddRecord(t *testing.T) {
	tests := []struct {
		name     string
		record   ddns.RecordInfo
		wantHost string
		wantTTL  string
	}{
		{"sub", ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600}, "www", "900"},
		{"apex", ddns.RecordInfo{Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 60}, "", "60"},
		{"huge_ttl", ddns.RecordInfo{Name: "a.b.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 99999999}, "a.b", "2592000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.URL.Path != "/dns/add-record.json" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				f := r.PostForm
				if f.Get("domain-name") != "example.com" || f.Get("record-type") != "AAAA" ||
					f.Get("record") != "2001:db8::1" || f.Get("host") != tt.wantHost || f.Get("ttl") != tt.wantTTL {
					t.Errorf("unexpected form: %v", f)
				}
				_, _ = w.Write([]byte(`{"status":"Success","statusDescription":"The record was added successfully.","data":{"id":1}}`))
			})
			defer server.Close()

			client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
			if err := client.AddRecord(t.Context(), tt.record); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !called {
				t.Error("server was not called")
			}
		})
	}
}

// TestClient_ModifyRecord 验证 ModifyRecord 携带 record-id / host / record / ttl。
func TestClient_ModifyRecord(t *testing.T) {
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dns/mod-record.json" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		f := r.PostForm
		if f.Get("domain-name") != "example.com" || f.Get("record-id") != "101" ||
			f.Get("host") != "www" || f.Get("record") != "2001:db8::2" || f.Get("ttl") != "900" {
			t.Errorf("unexpected form: %v", f)
		}
		_, _ = w.Write([]byte(`{"status":"Success","statusDescription":"The record was modified successfully."}`))
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "101", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord 验证 DeleteRecord 参数，并使用 sub-auth-id 认证。
func TestClient_DeleteRecord(t *testing.T) {
	server := newTestServer(t, "sub-auth-id", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dns/delete-record.json" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.PostForm.Get("domain-name") != "example.com" || r.PostForm.Get("record-id") != "101" {
			t.Errorf("unexpected form: %v", r.PostForm)
		}
		_, _ = w.Write([]byte(`{"status":"Success","statusDescription":"The record was deleted successfully."}`))
	})
	defer server.Close()

	// 同时提供 auth-id 时 sub-auth-id 优先
	client := NewClient("main-id", "test-id", "p@ss word", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "101", Name: "www.example.com", Zone: "example.com", Type: "AAAA",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_WriteFailed 验证 HTTP 200 + status Failed 被识别为错误。
func TestClient_WriteFailed(t *testing.T) {
	server := newTestServer(t, "auth-id", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "Failed", "statusDescription": "Invalid record-id."})
	})
	defer server.Close()

	client := NewClient("test-id", "", "p@ss word", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{ID: "x", Name: "example.com", Zone: "example.com"})
	if err == nil || !strings.Contains(err.Error(), "Invalid record-id") {
		t.Fatalf("expected api error, got %v", err)
	}
}

// TestNormalizeTTL 验证 TTL 取整规则。
func TestNormalizeTTL(t *testing.T) {
	tests := map[int]int{0: 900, 1: 60, 60: 60, 61: 300, 600: 900, 3600: 3600, 3601: 21600, 3000000: 2592000}
	for in, want := range tests {
		if got := normalizeTTL(in); got != want {
			t.Errorf("normalizeTTL(%d) = %d, want %d", in, got, want)
		}
	}
}
