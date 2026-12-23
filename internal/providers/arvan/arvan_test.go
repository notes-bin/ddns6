package arvan

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// TestNormalizeAuthorization 验证 Apikey 前缀的补全规则。
func TestNormalizeAuthorization(t *testing.T) {
	tests := []struct{ in, want string }{
		{"1234-abcd", "Apikey 1234-abcd"},
		{"  1234-abcd \n", "Apikey 1234-abcd"},
		{`"1234-abcd"`, "Apikey 1234-abcd"},
		{"Apikey 1234-abcd", "Apikey 1234-abcd"},
		{"Bearer xyz", "Bearer xyz"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := normalizeAuthorization(tt.in); got != tt.want {
			t.Errorf("normalizeAuthorization(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestParseAAAAValue 验证数组规范形态与历史单对象兼容。
func TestParseAAAAValue(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "array", raw: `[{"ip":"2001:db8::1"}]`, want: "2001:db8::1"},
		{name: "object compat", raw: `{"ip":"2001:db8::2"}`, want: "2001:db8::2"},
		{name: "empty array", raw: `[]`, want: ""},
		{name: "null", raw: `null`, want: ""},
		{name: "invalid", raw: `"oops"`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAAAAValue(json.RawMessage(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// TestClient_GetRecords 验证分页、类型大小写归一、value 数组解析与认证头。
func TestClient_GetRecords(t *testing.T) {
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Apikey test-token" {
			t.Errorf("unexpected Authorization: %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path != "/example.com/dns-records" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("type") != "aaaa" {
			t.Errorf("unexpected type query: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("expected per_page=100, got %s", r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		switch page {
		case "1":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"a1","type":"aaaa","name":"www","value":[{"ip":"2001:db8::1"}],"ttl":600},
				{"id":"a2","type":"a","name":"www","value":[{"ip":"192.0.2.1"}],"ttl":600}
			],"meta":{"current_page":1,"last_page":2}}`))
		case "2":
			// 第二页混入历史 object 形态，确认读侧兼容
			_, _ = w.Write([]byte(`{"data":[
				{"id":"a3","type":"aaaa","name":"@","value":{"ip":"2001:db8::3"},"ttl":300}
			],"meta":{"current_page":2,"last_page":2}}`))
		default:
			t.Errorf("unexpected page %q", page)
		}
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	records, err := client.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pages) != 2 {
		t.Errorf("expected 2 pages fetched, got %v", pages)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 AAAA records, got %+v", records)
	}
	if r := records[0]; r.ID != "a1|2001:db8::1" || r.Name != "www.example.com" || r.Zone != "example.com" || r.Type != "AAAA" || r.Value != "2001:db8::1" || r.TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", r)
	}
	if records[1].ID != "a3|2001:db8::3" || records[1].Name != "example.com" || records[1].Value != "2001:db8::3" {
		t.Errorf("unexpected apex record: %+v", records[1])
	}
}

// TestClient_GetRecords_MultiIP 验证同一 AAAA 记录的多个 IP 展开为多条 RecordInfo。
func TestClient_GetRecords_MultiIP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"a1","type":"aaaa","name":"www","value":[{"ip":"2001:db8::1"},{"ip":"2001:db8::2"}],"ttl":600}
		],"meta":{"current_page":1,"last_page":1}}`))
	}))
	defer server.Close()

	records, err := NewClient("test-token", WithBaseURL(server.URL)).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if records[0].ID != "a1|2001:db8::1" || records[1].ID != "a1|2001:db8::2" {
		t.Fatalf("unexpected IDs: %+v", records)
	}
}

// TestClient_GetRecords_AllTypes 验证空 type 按记录类型解析 CNAME/TXT/MX value。
func TestClient_GetRecords_AllTypes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") != "" {
			t.Errorf("empty type should omit type query, got %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"c1","type":"cname","name":"blog","value":{"host":"target.example.com.","host_header":"source"},"ttl":600},
			{"id":"t1","type":"txt","name":"_acme","value":{"text":"token"},"ttl":120},
			{"id":"m1","type":"mx","name":"@","value":{"host":"mail.example.com","priority":10},"ttl":3600}
		],"meta":{"current_page":1,"last_page":1}}`))
	}))
	defer server.Close()

	records, err := NewClient("test-token", WithBaseURL(server.URL)).GetRecords(t.Context(), "example.com", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %+v", records)
	}
	if records[0].Type != "CNAME" || records[0].Value != "target.example.com" {
		t.Errorf("unexpected CNAME: %+v", records[0])
	}
	if records[1].Type != "TXT" || records[1].Value != "token" {
		t.Errorf("unexpected TXT: %+v", records[1])
	}
	if records[2].Type != "MX" || records[2].Value != "mail.example.com" {
		t.Errorf("unexpected MX: %+v", records[2])
	}
}

// TestClient_AddRecord 验证 POST 请求体（value 数组、小写 type、apex 为 @、TTL 取整）。
func TestClient_AddRecord(t *testing.T) {
	var gotBody recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/example.com/dns-records" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected Content-Type: %q", r.Header.Get("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"id":"new"}}`))
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 0,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "@" || gotBody.Type != "aaaa" || len(gotBody.Value) != 1 || gotBody.Value[0].IP != "2001:db8::1" || gotBody.TTL != 600 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_ModifyRecord 验证 PUT 路径与请求体。
func TestClient_ModifyRecord(t *testing.T) {
	var gotBody recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/example.com/dns-records/rec-1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Fatalf("unmarshal body: %v", err)
		}
		_, _ = w.Write([]byte(`{"data":{"id":"rec-1"}}`))
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "rec-1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 200,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody.Name != "www" || gotBody.Type != "aaaa" || len(gotBody.Value) != 1 || gotBody.Value[0].IP != "2001:db8::2" || gotBody.TTL != 300 {
		t.Errorf("unexpected body: %+v", gotBody)
	}
}

// TestClient_ModifyRecord_KeepsSiblingIP 验证复合 ID 只替换对应 IP，PUT 保留兄弟地址。
func TestClient_ModifyRecord_KeepsSiblingIP(t *testing.T) {
	var gotBody recordBody
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/example.com/dns-records/rec-1":
			_, _ = w.Write([]byte(`{"data":{"id":"rec-1","type":"aaaa","name":"www","value":[{"ip":"2001:db8::1"},{"ip":"2001:db8::9"}],"ttl":600}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/example.com/dns-records/rec-1":
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &gotBody); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			_, _ = w.Write([]byte(`{"data":{"id":"rec-1"}}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	err := NewClient("test-token", WithBaseURL(server.URL)).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "rec-1|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(gotBody.Value) != 2 || gotBody.Value[0].IP != "2001:db8::2" || gotBody.Value[1].IP != "2001:db8::9" {
		t.Fatalf("unexpected PUT value: %+v", gotBody.Value)
	}
}

// TestClient_ModifyRecord_EmptyID 验证缺少记录 ID 时直接报错。
func TestClient_ModifyRecord_EmptyID(t *testing.T) {
	client := NewClient("test-token", WithBaseURL("http://127.0.0.1:0"))
	err := client.ModifyRecord(t.Context(), ddns.RecordInfo{Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2"})
	if err == nil || !strings.Contains(err.Error(), "record id is required") {
		t.Fatalf("expected empty ID error, got %v", err)
	}
}

// TestClient_DeleteRecord 验证 DELETE 路径。
func TestClient_DeleteRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/example.com/dns-records/rec-1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClient("test-token", WithBaseURL(server.URL))
	err := client.DeleteRecord(t.Context(), ddns.RecordInfo{ID: "rec-1", Name: "www.example.com", Zone: "example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestClient_DeleteRecord_KeepsSiblingIP 验证复合 ID 删除其中一个 IP 时 PUT 剩余地址。
func TestClient_DeleteRecord_KeepsSiblingIP(t *testing.T) {
	var gotBody recordBody
	var deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/example.com/dns-records/rec-1":
			_, _ = w.Write([]byte(`{"data":{"id":"rec-1","type":"aaaa","name":"www","value":[{"ip":"2001:db8::1"},{"ip":"2001:db8::9"}],"ttl":600}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/example.com/dns-records/rec-1":
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &gotBody); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			_, _ = w.Write([]byte(`{"data":{"id":"rec-1"}}`))
		case r.Method == http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	err := NewClient("test-token", WithBaseURL(server.URL)).DeleteRecord(t.Context(), ddns.RecordInfo{
		ID: "rec-1|2001:db8::1", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deleted {
		t.Fatal("should PUT remaining IPs instead of DELETE")
	}
	if len(gotBody.Value) != 1 || gotBody.Value[0].IP != "2001:db8::9" {
		t.Fatalf("unexpected remaining value: %+v", gotBody.Value)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
	}))
	defer server.Close()

	client := NewClient("bad-token", WithBaseURL(server.URL))
	if _, err := client.GetRecords(t.Context(), "example.com", "AAAA"); err == nil {
		t.Fatal("expected error, got nil")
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

// TestParseRecordValue 验证按类型解析 Arvan value，含空值、非法 JSON 与未知类型。
func TestParseRecordValue(t *testing.T) {
	tests := []struct {
		name       string
		recordType string
		raw        string
		want       string
		wantErr    bool
	}{
		{name: "empty", recordType: "AAAA", raw: "", want: ""},
		{name: "null", recordType: "A", raw: "null", want: ""},
		{name: "aaaa", recordType: "AAAA", raw: `[{"ip":"2001:db8::1"}]`, want: "2001:db8::1"},
		{name: "cname host", recordType: "CNAME", raw: `{"host":"www.example.com."}`, want: "www.example.com"},
		{name: "cname invalid", recordType: "CNAME", raw: `"oops"`, wantErr: true},
		{name: "aname", recordType: "ANAME", raw: `{"location":"alias.example.com."}`, want: "alias.example.com"},
		{name: "aname invalid", recordType: "aname", raw: `[]`, wantErr: true},
		{name: "txt", recordType: "TXT", raw: `{"text":"v=spf1"}`, want: "v=spf1"},
		{name: "txt invalid", recordType: "spf", raw: `"oops"`, wantErr: true},
		{name: "srv", recordType: "SRV", raw: `{"target":"sip.example.com."}`, want: "sip.example.com"},
		{name: "srv invalid", recordType: "SRV", raw: `1`, wantErr: true},
		{name: "ptr", recordType: "PTR", raw: `{"domain":"host.example.com."}`, want: "host.example.com"},
		{name: "ptr invalid", recordType: "PTR", raw: `{}`, want: ""},
		{name: "caa", recordType: "CAA", raw: `{"tag":"issue","value":"letsencrypt.org"}`, want: "issue letsencrypt.org"},
		{name: "caa invalid", recordType: "CAA", raw: `"oops"`, wantErr: true},
		{name: "default ip", recordType: "UNKNOWN", raw: `{"ip":"2001:db8::9"}`, want: "2001:db8::9"},
		{name: "default string", recordType: "UNKNOWN", raw: `"plain"`, want: "plain"},
		{name: "unsupported", recordType: "UNKNOWN", raw: `{"nope":true}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRecordValue(tt.recordType, json.RawMessage(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
