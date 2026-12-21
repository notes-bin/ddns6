package providerkit

import (
	"net/http"
	"testing"
)

// TestLinkRel 验证 Link 头中 next/prev 的解析。
func TestLinkRel(t *testing.T) {
	h := make(http.Header)
	h.Add("Link", `<https://api.example/page?cursor=>; rel="first", <https://api.example/page?cursor=abc>; rel="next"`)
	if got := LinkRel(h, "next"); got != "https://api.example/page?cursor=abc" {
		t.Fatalf("next = %q", got)
	}
	if got := LinkRel(h, "prev"); got != "" {
		t.Fatalf("prev = %q, want empty", got)
	}
	if got := LinkRel(nil, "next"); got != "" {
		t.Fatalf("nil header next = %q", got)
	}
}
