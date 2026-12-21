package huaweicloud

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// newHuaweiTestServer 创建 mock 服务器，校验 SDK-HMAC-SHA256 签名头。
func newHuaweiTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing Authorization header")
		}
		if r.Header.Get("X-Sdk-Date") == "" {
			t.Error("missing X-Sdk-Date header")
		}

		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/v2/zones") && !strings.Contains(r.URL.Path, "/recordsets") {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"zones": [{"id": "zone123", "name": "example.com."}]}`))
			return
		}
		if r.Method == "GET" {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"recordsets": [{"id": "123456", "name": "test.example.com.", "type": "AAAA", "records": ["2001:db8::1"], "ttl": 300}]}`))
		} else {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"id": "123456", "name": "test.example.com.", "type": "AAAA", "records": ["2001:db8::1"], "ttl": 300}`))
		}
	}))
}

// TestAddRecord 验证创建 recordset 成功路径。
func TestAddRecord(t *testing.T) {
	ts := newHuaweiTestServer(t)
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))

	err := client.AddRecord(t.Context(), ddns.RecordInfo{Name: "test.example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 300})
	if err != nil {
		t.Errorf("AddRecord failed: %v", err)
	}
}

// TestModifyRecord 验证更新 recordset 成功路径。
func TestModifyRecord(t *testing.T) {
	ts := newHuaweiTestServer(t)
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))

	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{Name: "test.example.com", ID: "123456", Type: "AAAA", Value: "2001:db8::2", TTL: 300})
	if err != nil {
		t.Errorf("ModifyRecord failed: %v", err)
	}
}

// TestDeleteRecord 验证删除 recordset 成功路径。
func TestDeleteRecord(t *testing.T) {
	ts := newHuaweiTestServer(t)
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))

	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{Name: "test.example.com", ID: "123456"})
	if err != nil {
		t.Errorf("DeleteRecord failed: %v", err)
	}
}

// TestGetRecords 验证分页查询 recordsets 解析。
func TestGetRecords(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing Authorization header")
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/v2/zones") && !strings.Contains(r.URL.Path, "/recordsets") {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"zones": [{"id": "zone123", "name": "example.com."}]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"recordsets": [{"id": "123456", "name": "test.example.com.", "type": "AAAA", "records": ["2001:db8::1"], "ttl": 300}]}`))
	}))
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))

	records, err := client.GetRecords(t.Context(), "test.example.com", "AAAA")
	if err != nil {
		t.Errorf("GetRecords failed: %v", err)
	}

	if len(records) != 1 {
		t.Errorf("Expected 1 record, got %d", len(records))
	}
	if records[0].Value != "2001:db8::1" {
		t.Errorf("Expected value '2001:db8::1', got '%s'", records[0].Value)
	}
	if records[0].ID != "123456|2001:db8::1" {
		t.Errorf("Expected composite ID, got %q", records[0].ID)
	}
}

// TestGetRecords_Pagination 验证跟随 next/marker 拉全，且最后一页不误报 exceeded。
func TestGetRecords_Pagination(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing Authorization header")
		}
		if !strings.Contains(r.Header.Get("Authorization"), "host") {
			t.Errorf("SignedHeaders should include host, got %s", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/v2/zones") && !strings.Contains(r.URL.Path, "/recordsets") {
			w.Write([]byte(`{"zones": [{"id": "zone123", "name": "example.com."}]}`))
			return
		}
		if r.URL.Query().Get("marker") == "" {
			w.Write([]byte(`{"recordsets":[{"id":"1","name":"a.example.com.","type":"AAAA","records":["2001:db8::1"],"ttl":300}],"links":{"next":"https://dns.example/v2.1/zones/zone123/recordsets?marker=page2"}}`))
			return
		}
		w.Write([]byte(`{"recordsets":[{"id":"2","name":"b.example.com.","type":"AAAA","records":["2001:db8::2"],"ttl":300}],"links":{}}`))
	}))
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))
	records, err := client.GetRecords(t.Context(), "test.example.com", "AAAA")
	if err != nil {
		t.Fatalf("GetRecords: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records across pages, got %d", len(records))
	}
}

// TestReplaceRecordValue 验证 RRset 改写保留兄弟值并避免重复。
func TestReplaceRecordValue(t *testing.T) {
	got := replaceRecordValue([]string{"2001:db8::1", "2001:db8::2"}, "2001:db8::1", "2001:db8::3")
	if len(got) != 2 || got[0] != "2001:db8::3" || got[1] != "2001:db8::2" {
		t.Fatalf("replace sibling: %v", got)
	}
	got = replaceRecordValue([]string{"2001:db8::1", "2001:db8::3"}, "2001:db8::1", "2001:db8::3")
	if len(got) != 1 || got[0] != "2001:db8::3" {
		t.Fatalf("skip duplicate new value: %v", got)
	}
	got = replaceRecordValue([]string{"2001:db8::2"}, "missing", "2001:db8::9")
	if len(got) != 2 || got[1] != "2001:db8::9" {
		t.Fatalf("append when old missing: %v", got)
	}
}

// TestRemoveRecordValue 验证删除只去掉目标值。
func TestRemoveRecordValue(t *testing.T) {
	got := removeRecordValue([]string{"2001:db8::1", "2001:db8::2", "2001:db8::1"}, "2001:db8::1")
	if len(got) != 1 || got[0] != "2001:db8::2" {
		t.Fatalf("got %v", got)
	}
}

// TestWithHTTPClient 验证自定义 HTTP 客户端生效。
func TestWithHTTPClient(t *testing.T) {
	hc := &http.Client{}
	client := NewClient("k", "s", WithHTTPClient(hc))
	if client.httpClient != hc {
		t.Fatal("WithHTTPClient 未生效")
	}
}

// TestGetRecordset 验证按 ID 读取 recordset 值列表。
func TestGetRecordset(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/recordsets/set-1") {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"set-1","records":["2001:db8::1","2001:db8::2"]}`))
	}))
	defer ts.Close()

	client := NewClient("test-key", "test-secret", WithBaseURL(ts.URL))
	got, err := client.getRecordset(t.Context(), "zone123", "set-1")
	if err != nil {
		t.Fatalf("getRecordset: %v", err)
	}
	if len(got) != 2 || got[0] != "2001:db8::1" {
		t.Fatalf("got %v", got)
	}

	tsErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer tsErr.Close()
	client = NewClient("test-key", "test-secret", WithBaseURL(tsErr.URL))
	if _, err := client.getRecordset(t.Context(), "zone123", "set-1"); err == nil {
		t.Fatal("expected getRecordset error")
	}
}
