package ovh

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

const (
	testAK = "test-ak"
	testAS = "test-as"
	testCK = "test-ck"
	// testServerTime 为模拟的 OVH 服务器时间；与本地时间相差很大，用于验证使用服务器时间签名
	testServerTime = 1700000000
)

// ovhServer 模拟 OVH API：校验签名头并记录请求序列。
type ovhServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // "METHOD path?query"
	bodies   map[string]string
}

// newOVHServer 创建模拟服务；handle 处理通过签名校验的请求。
func newOVHServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body string)) *ovhServer {
	t.Helper()
	s := &ovhServer{bodies: map[string]string{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/time" {
			_, _ = w.Write([]byte("1700000000"))
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		body := string(raw)

		// 独立重算签名，验证头部与签名规则
		ts := r.Header.Get("X-Ovh-Timestamp")
		if ts != "1700000000" && !strings.HasPrefix(ts, "17000000") {
			t.Errorf("timestamp should follow server time, got %s", ts)
		}
		fullURL := "http://" + r.Host + r.URL.RequestURI()
		sum := sha1.Sum([]byte(testAS + "+" + testCK + "+" + r.Method + "+" + fullURL + "+" + body + "+" + ts))
		want := "$1$" + hex.EncodeToString(sum[:])
		if got := r.Header.Get("X-Ovh-Signature"); got != want {
			t.Errorf("signature mismatch for %s %s: got %s want %s", r.Method, fullURL, got, want)
		}
		if r.Header.Get("X-Ovh-Application") != testAK || r.Header.Get("X-Ovh-Consumer") != testCK {
			t.Errorf("missing application/consumer headers: %v", r.Header)
		}

		s.mu.Lock()
		key := r.Method + " " + r.URL.RequestURI()
		s.requests = append(s.requests, key)
		s.bodies[key] = body
		s.mu.Unlock()
		handle(w, r, body)
	}))
	return s
}

// newTestClient 创建指向模拟服务的客户端。
func newTestClient(s *ovhServer) *Client {
	return NewClient(testAK, testAS, testCK, WithBaseURL(s.URL))
}

// TestClient_GetRecords 验证 zone 探测、记录列表/详情解析、类型过滤与签名。
func TestClient_GetRecords(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		switch r.URL.Path {
		case "/domain/zone/example.com":
			_, _ = w.Write([]byte(`{"name":"example.com"}`))
		case "/domain/zone/example.com/record":
			if r.URL.Query().Get("fieldType") != "AAAA" {
				t.Errorf("unexpected query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[11,12]`))
		case "/domain/zone/example.com/record/11":
			_, _ = w.Write([]byte(`{"id":11,"fieldType":"AAAA","subDomain":"www","target":"2001:db8::1","ttl":600}`))
		case "/domain/zone/example.com/record/12":
			_, _ = w.Write([]byte(`{"id":12,"fieldType":"AAAA","subDomain":"","target":"2001:db8::2","ttl":0}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	records, err := newTestClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %+v", records)
	}
	if records[0].ID != "11" || records[0].Name != "www.example.com" || records[0].Value != "2001:db8::1" || records[0].Zone != "example.com" || records[0].TTL != 600 {
		t.Errorf("unexpected record[0]: %+v", records[0])
	}
	if records[1].Name != "example.com" {
		t.Errorf("apex name should be zone, got %q", records[1].Name)
	}
}

// TestClient_GetRecords_ZoneFallback 验证 zone 探测遇 404 与 NOT_GRANTED_CALL 时回退到更短后缀，5xx 则中止。
func TestClient_GetRecords_ZoneFallback(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		switch r.URL.Path {
		case "/domain/zone/a.b.example.com":
			w.WriteHeader(http.StatusNotFound)
		case "/domain/zone/b.example.com":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"class":"Client::Forbidden","message":"This call has not been granted","errorCode":"NOT_GRANTED_CALL"}`))
		case "/domain/zone/example.com":
			_, _ = w.Write([]byte(`{}`))
		case "/domain/zone/example.com/record":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	records, err := newTestClient(server).GetRecords(t.Context(), "a.b.example.com", "AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected no records, got %+v", records)
	}

	failing := newOVHServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer failing.Close()
	if _, err := newTestClient(failing).GetRecords(t.Context(), "www.example.com", "AAAA"); err == nil {
		t.Fatal("expected error on 5xx zone probe")
	}
}

// TestClient_AddRecord 验证 POST 创建体（apex 子域名为空）并在其后调用 refresh。
func TestClient_AddRecord(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path == "/domain/zone/example.com/record" {
			_, _ = w.Write([]byte(`{"id":99}`))
			return
		}
		w.WriteHeader(http.StatusOK) // refresh 返回空体
	})
	defer server.Close()

	err := newTestClient(server).AddRecord(t.Context(), ddns.RecordInfo{
		Name: "example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::1", TTL: 600,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(server.requests) != 2 ||
		server.requests[0] != "POST /domain/zone/example.com/record" ||
		server.requests[1] != "POST /domain/zone/example.com/refresh" {
		t.Fatalf("unexpected request sequence: %v", server.requests)
	}
	var got createRecordBody
	if err := json.Unmarshal([]byte(server.bodies[server.requests[0]]), &got); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if got != (createRecordBody{FieldType: "AAAA", SubDomain: "", Target: "2001:db8::1", TTL: 600}) {
		t.Errorf("unexpected body: %+v", got)
	}
}

// TestClient_AddRecord_SubDomain 验证子域名写入 subDomain 字段。
func TestClient_AddRecord_SubDomain(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()

	err := newTestClient(server).AddRecord(t.Context(), ddns.RecordInfo{
		Name: "home.nas.example.co.uk", Zone: "example.co.uk", Type: "AAAA", Value: "2001:db8::1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got createRecordBody
	if err := json.Unmarshal([]byte(server.bodies[server.requests[0]]), &got); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if got.SubDomain != "home.nas" || got.TTL != ddns.DefaultTTL {
		t.Errorf("unexpected body: %+v", got)
	}
	if server.requests[0] != "POST /domain/zone/example.co.uk/record" {
		t.Errorf("unexpected request: %s", server.requests[0])
	}
}

// TestClient_ModifyRecord 验证 PUT 修改并随后刷新 zone。
func TestClient_ModifyRecord(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = w.Write([]byte(`null`))
	})
	defer server.Close()

	err := newTestClient(server).ModifyRecord(t.Context(), ddns.RecordInfo{
		ID: "42", Name: "www.example.com", Zone: "example.com", Type: "AAAA", Value: "2001:db8::2", TTL: 300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(server.requests) != 2 ||
		server.requests[0] != "PUT /domain/zone/example.com/record/42" ||
		server.requests[1] != "POST /domain/zone/example.com/refresh" {
		t.Fatalf("unexpected request sequence: %v", server.requests)
	}
	var got modifyRecordBody
	if err := json.Unmarshal([]byte(server.bodies[server.requests[0]]), &got); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if got.Target != "2001:db8::2" || got.TTL != 300 {
		t.Errorf("unexpected body: %+v", got)
	}
}

// TestClient_DeleteRecord 验证 DELETE 并随后刷新 zone。
func TestClient_DeleteRecord(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.WriteHeader(http.StatusOK)
	})
	defer server.Close()

	err := newTestClient(server).DeleteRecord(t.Context(), ddns.RecordInfo{ID: "42", Name: "www.example.com", Zone: "example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(server.requests) != 2 ||
		server.requests[0] != "DELETE /domain/zone/example.com/record/42" ||
		server.requests[1] != "POST /domain/zone/example.com/refresh" {
		t.Fatalf("unexpected request sequence: %v", server.requests)
	}
}

// TestClient_RefreshError 验证 refresh 失败会返回错误。
func TestClient_RefreshError(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if strings.HasSuffix(r.URL.Path, "/refresh") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	defer server.Close()

	err := newTestClient(server).DeleteRecord(t.Context(), ddns.RecordInfo{ID: "1", Name: "example.com", Zone: "example.com"})
	if err == nil || !strings.Contains(err.Error(), "refresh") {
		t.Fatalf("expected refresh error, got %v", err)
	}
}

// TestClient_APIError 验证非 2xx 响应的错误透传。
func TestClient_APIError(t *testing.T) {
	server := newOVHServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"This credential is not valid","errorCode":"INVALID_CREDENTIAL"}`))
	})
	defer server.Close()

	_, err := newTestClient(server).GetRecords(t.Context(), "example.com", "AAAA")
	if err == nil || !strings.Contains(err.Error(), "INVALID_CREDENTIAL") {
		t.Fatalf("expected api error, got %v", err)
	}
}

// TestResolveEndpoint 验证端点名、别名、原始 URL 与非法输入。
func TestResolveEndpoint(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "https://eu.api.ovh.com/1.0", false},
		{"ovh-eu", "https://eu.api.ovh.com/1.0", false},
		{"OVH-US", "https://api.us.ovhcloud.com/1.0", false},
		{"ovhca", "https://ca.api.ovh.com/1.0", false},
		{"https://api.example.test/1.0/", "https://api.example.test/1.0", false},
		{"http://insecure.example.test/1.0", "", true},
		{"nope", "", true},
	}
	for _, tt := range tests {
		got, err := ResolveEndpoint(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("ResolveEndpoint(%q) = %q, %v; want %q (err=%v)", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}
