package exoscale

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/notes-bin/ddns6/internal/ddns"
)

const (
	testAPIKey    = "EXO_TEST_KEY"
	testSecretKey = "EXO_TEST_SECRET"
	testDomainID  = "a1b2c3d4-e5f6-4a5b-8c9d-0123456789ab"
	testRecordID  = "b2c3d4e5-f6a7-5b6c-9d0e-123456789abc"
)

// assertSigned 校验 Authorization 含 EXO2-HMAC-SHA256 credential=。
func assertSigned(t *testing.T, r *http.Request) {
	t.Helper()
	auth := r.Header.Get("Authorization")
	if !strings.Contains(auth, "EXO2-HMAC-SHA256 credential=") {
		t.Fatalf("missing EXO2 signature header: %q", auth)
	}
	if !strings.Contains(auth, "credential="+testAPIKey) {
		t.Fatalf("credential mismatch: %q", auth)
	}
	if !strings.Contains(auth, "expires=") || !strings.Contains(auth, "signature=") {
		t.Fatalf("incomplete Authorization: %q", auth)
	}
}

// mockDomains 返回 GET /dns-domain 列表响应。
func mockDomains(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"dns-domains": []map[string]string{{
			"id":           testDomainID,
			"unicode-name": "example.com",
		}},
	})
}

// TestClient 表驱动验证签名、CRUD 与错误路径。
func TestClient(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		run     func(t *testing.T, c *Client)
	}{
		{
			name: "GetRecords",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assertSigned(t, r)
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v2/dns-domain":
					mockDomains(w)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/record"):
					_ = json.NewEncoder(w).Encode(map[string]any{
						"dns-domain-records": []map[string]any{{
							"id":      testRecordID,
							"name":    "www",
							"type":    "AAAA",
							"content": "2001:db8::1",
							"ttl":     600,
						}, {
							"id":      "other",
							"name":    "",
							"type":    "A",
							"content": "203.0.113.1",
							"ttl":     300,
						}},
					})
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				records, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(records) != 1 {
					t.Fatalf("len(records)=%d, want 1", len(records))
				}
				if records[0].ID != testRecordID || records[0].Value != "2001:db8::1" {
					t.Fatalf("unexpected record: %+v", records[0])
				}
				if records[0].Name != "www.example.com" {
					t.Fatalf("Name=%q, want www.example.com", records[0].Name)
				}
			},
		},
		{
			name: "AddRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assertSigned(t, r)
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v2/dns-domain":
					mockDomains(w)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/record"):
					body, _ := io.ReadAll(r.Body)
					var payload map[string]any
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("bad json: %v", err)
					}
					if payload["name"] != "www" || payload["type"] != "AAAA" || payload["content"] != "2001:db8::1" {
						t.Fatalf("unexpected payload: %v", payload)
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"state":"success"}`))
				default:
					http.NotFound(w, r)
				}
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
				assertSigned(t, r)
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v2/dns-domain":
					mockDomains(w)
				case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/record/"+testRecordID):
					body, _ := io.ReadAll(r.Body)
					var payload map[string]any
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("bad json: %v", err)
					}
					if payload["content"] != "2001:db8::2" {
						t.Fatalf("unexpected payload: %v", payload)
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"state":"success"}`))
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				err := c.ModifyRecord(t.Context(), ddns.RecordInfo{
					ID: testRecordID, Name: "www.example.com", Zone: "example.com",
					Type: "AAAA", Value: "2001:db8::2", TTL: 600,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "DeleteRecord",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assertSigned(t, r)
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v2/dns-domain":
					mockDomains(w)
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/record/"+testRecordID):
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"state":"success"}`))
				default:
					http.NotFound(w, r)
				}
			},
			run: func(t *testing.T, c *Client) {
				err := c.DeleteRecord(t.Context(), ddns.RecordInfo{
					ID: testRecordID, Name: "www.example.com", Zone: "example.com", Type: "AAAA",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			},
		},
		{
			name: "ApiError",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assertSigned(t, r)
				http.Error(w, "forbidden", http.StatusForbidden)
			},
			run: func(t *testing.T, c *Client) {
				_, err := c.GetRecords(t.Context(), "example.com", "AAAA")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				var he *httpStatusError
				if !errors.As(err, &he) || he.status != http.StatusForbidden {
					t.Fatalf("expected httpStatusError 403, got: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			t.Cleanup(server.Close)
			client := NewClient(testAPIKey, testSecretKey, WithBaseURL(server.URL+"/v2"))
			tt.run(t, client)
		})
	}
}

// TestSignRequest_Algorithm 用固定 expires 验证签名算法与 header 格式。
func TestSignRequest_Algorithm(t *testing.T) {
	t.Parallel()

	body := `{"name":"www","type":"AAAA","content":"2001:db8::1","ttl":600}`
	req, err := http.NewRequest(http.MethodPost, "https://api-ch-gva-2.exoscale.com/v2/dns-domain/"+testDomainID+"/record", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	expiration := time.Unix(1599140767, 0).UTC()
	if err := signRequest(req, testAPIKey, testSecretKey, expiration); err != nil {
		t.Fatalf("signRequest: %v", err)
	}

	auth := req.Header.Get("Authorization")
	wantPrefix := "EXO2-HMAC-SHA256 credential=" + testAPIKey + ",expires=1599140767,signature="
	if !strings.HasPrefix(auth, wantPrefix) {
		t.Fatalf("Authorization=%q, want prefix %q", auth, wantPrefix)
	}

	message := strings.Join([]string{
		"POST /v2/dns-domain/" + testDomainID + "/record",
		body,
		"",
		"",
		"1599140767",
	}, "\n")
	mac := hmac.New(sha256.New, []byte(testSecretKey))
	_, _ = mac.Write([]byte(message))
	wantSig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	gotSig := strings.TrimPrefix(auth, wantPrefix)
	if gotSig != wantSig {
		t.Fatalf("signature=%q, want %q", gotSig, wantSig)
	}
}

// TestSignRequest_QueryArgs 验证 signed-query-args 与排序拼接。
func TestSignRequest_QueryArgs(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequest(http.MethodGet, "https://example.com/v2/resource?p2=v2&p1=v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	expiration := time.Unix(1599140767, 0).UTC()
	if err := signRequest(req, testAPIKey, testSecretKey, expiration); err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	auth := req.Header.Get("Authorization")
	if !strings.Contains(auth, "signed-query-args=p1;p2") {
		t.Fatalf("missing signed-query-args: %q", auth)
	}

	message := strings.Join([]string{
		"GET /v2/resource",
		"",
		"v1v2",
		"",
		"1599140767",
	}, "\n")
	mac := hmac.New(sha256.New, []byte(testSecretKey))
	_, _ = mac.Write([]byte(message))
	wantSig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if !strings.Contains(auth, "signature="+wantSig) {
		t.Fatalf("Authorization=%q, want signature %s", auth, wantSig)
	}
}

// TestParseDNSDomains_NameFallback 兼容 name 字段与裸数组。
func TestParseDNSDomains_NameFallback(t *testing.T) {
	t.Parallel()

	domains, err := parseDNSDomains([]byte(`[{"id":"id1","name":"example.com"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(domains) != 1 || domains[0].zoneName() != "example.com" {
		t.Fatalf("unexpected: %+v", domains)
	}
}

// TestParseDNSRecords_Array 兼容裸数组响应。
func TestParseDNSRecords_Array(t *testing.T) {
	t.Parallel()

	records, err := parseDNSRecords([]byte(`[{"id":"r1","name":"@","type":"AAAA","content":"2001:db8::9","ttl":120}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Content != "2001:db8::9" {
		t.Fatalf("unexpected: %+v", records)
	}
}

// TestGetRecords_ApexName 验证 apex 的 "" / "@" 拼为根域名。
func TestGetRecords_ApexName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertSigned(t, r)
		switch {
		case r.URL.Path == "/v2/dns-domain":
			mockDomains(w)
		case strings.HasSuffix(r.URL.Path, "/record"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": testRecordID, "name": "@", "type": "AAAA", "content": "2001:db8::a", "ttl": 300,
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	c := NewClient(testAPIKey, testSecretKey, WithBaseURL(server.URL+"/v2"))
	records, err := c.GetRecords(t.Context(), "example.com", "AAAA")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Name != "example.com" {
		t.Fatalf("unexpected: %+v", records)
	}
}

// TestHTTPStatusError_Error 验证错误字符串。
func TestHTTPStatusError_Error(t *testing.T) {
	t.Parallel()
	err := &httpStatusError{status: http.StatusBadRequest, body: "bad"}
	got := err.Error()
	if !strings.Contains(got, "400") || !strings.Contains(got, "bad") {
		t.Fatalf("Error() = %q", got)
	}
}

// TestRecordAPIName 覆盖 apex 转换。
func TestRecordAPIName(t *testing.T) {
	t.Parallel()
	if got := recordAPIName("@"); got != "" {
		t.Fatalf("recordAPIName(@)=%q", got)
	}
	if got := recordAPIName("www"); got != "www" {
		t.Fatalf("recordAPIName(www)=%q", got)
	}
}
