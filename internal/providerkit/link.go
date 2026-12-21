package providerkit

import (
	"net/http"
	"strings"
)

// LinkRel 从 RFC 5988 Link 头取出指定 rel 的目标 URL。
// 无匹配时返回空字符串。多个 Link 头与逗号分隔条目均会扫描。
func LinkRel(h http.Header, rel string) string {
	if h == nil || rel == "" {
		return ""
	}
	want := strings.ToLower(rel)
	for _, line := range h.Values("Link") {
		for part := range strings.SplitSeq(line, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			urlPart, params, ok := strings.Cut(part, ";")
			if !ok {
				continue
			}
			urlPart = strings.TrimSpace(urlPart)
			if !strings.HasPrefix(urlPart, "<") || !strings.HasSuffix(urlPart, ">") {
				continue
			}
			target := strings.TrimSpace(urlPart[1 : len(urlPart)-1])
			if target == "" {
				continue
			}
			for p := range strings.SplitSeq(params, ";") {
				p = strings.TrimSpace(p)
				key, val, found := strings.Cut(p, "=")
				if !found || !strings.EqualFold(strings.TrimSpace(key), "rel") {
					continue
				}
				val = strings.Trim(strings.TrimSpace(val), `"`)
				if strings.EqualFold(val, want) {
					return target
				}
			}
		}
	}
	return ""
}
