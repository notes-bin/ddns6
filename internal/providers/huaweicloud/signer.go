// 本文件实现华为云 DNS API 使用的 SDK-HMAC-SHA256 请求签名。
//
// 算法为 AWS SigV4 变体；供同包 Client 在发请求前对 Header/Query 签名。
package huaweicloud

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/notes-bin/ddns6/internal/httputil"
)

const (
	basicDateTimeFormat = "20060102T150405Z"
	sdkAlgorithm        = "SDK-HMAC-SHA256"
	headerXDate         = "X-Sdk-Date"
	headerHost          = "host"
	headerAuthorization = "Authorization"
	headerContentSha256 = "X-Sdk-Content-Sha256"
)

// hmacsha256 计算 HMAC-SHA256。
func hmacsha256(key []byte, data string) ([]byte, error) {
	h := hmac.New(sha256.New, key)
	if _, err := h.Write([]byte(data)); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// canonicalRequest 构建 SDK-HMAC-SHA256 所需的规范化请求字符串。
//
// CanonicalRequest =
//
//	HTTPRequestMethod + '\n' +
//	CanonicalURI + '\n' +
//	CanonicalQueryString + '\n' +
//	CanonicalHeaders + '\n' +
//	SignedHeaders + '\n' +
//	HexEncode(Hash(RequestPayload))
func canonicalRequest(r *http.Request, signedHeaders []string) (string, error) {
	var hexencode string
	var err error
	if hex := r.Header.Get(headerContentSha256); hex != "" {
		hexencode = hex
	} else {
		data, err := requestPayload(r)
		if err != nil {
			return "", err
		}
		hexencode, err = hexEncodeSHA256Hash(data)
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%s\n%s\n%s\n%s\n%s\n%s",
		r.Method,
		canonicalURI(r),
		canonicalQueryString(r),
		canonicalHeaders(r, signedHeaders),
		strings.Join(signedHeaders, ";"),
		hexencode,
	), err
}

// canonicalURI 返回带尾斜杠的规范化 URI 路径（各段经 url.PathEscape）。
func canonicalURI(r *http.Request) string {
	var uri []string
	for v := range strings.SplitSeq(r.URL.Path, "/") {
		uri = append(uri, url.PathEscape(v))
	}
	urlpath := strings.Join(uri, "/")
	if len(urlpath) == 0 || urlpath[len(urlpath)-1] != '/' {
		urlpath += "/"
	}
	return urlpath
}

// canonicalQueryString 返回按键排序的规范化查询字符串，并回写 RawQuery。
func canonicalQueryString(r *http.Request) string {
	query := r.URL.Query()
	var a []string
	for _, key := range slices.Sorted(maps.Keys(query)) {
		k := url.QueryEscape(key)
		slices.Sort(query[key])
		for _, v := range query[key] {
			kv := fmt.Sprintf("%s=%s", k, url.QueryEscape(v))
			a = append(a, kv)
		}
	}
	queryStr := strings.Join(a, "&")
	r.URL.RawQuery = queryStr
	return queryStr
}

// canonicalHeaders 返回参与签名的规范化请求头块。
func canonicalHeaders(r *http.Request, signerHeaders []string) string {
	var a []string
	header := make(map[string][]string)
	for k, v := range r.Header {
		header[strings.ToLower(k)] = v
	}
	for _, key := range signerHeaders {
		value := header[key]
		if strings.EqualFold(key, headerHost) {
			value = []string{r.Host}
		}
		slices.Sort(value)
		for _, v := range value {
			a = append(a, key+":"+strings.TrimSpace(v))
		}
	}
	return fmt.Sprintf("%s\n", strings.Join(a, "\n"))
}

// signedHeaders 返回小写排序后的全部请求头名列表。
// Host 在 Go 中存于 Request.Host 而非 Header，须显式纳入签名。
func signedHeaders(r *http.Request) []string {
	var a []string
	for key := range r.Header {
		a = append(a, strings.ToLower(key))
	}
	if !slices.Contains(a, headerHost) {
		a = append(a, headerHost)
	}
	slices.Sort(a)
	return a
}

// requestPayload 读取请求体并恢复 Body，供签名哈希使用。
func requestPayload(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return []byte(""), nil
	}
	b, err := httputil.ReadBody(r.Body)
	if err != nil {
		return []byte(""), err
	}
	r.Body = io.NopCloser(bytes.NewBuffer(b))
	return b, nil
}

// stringToSign 构建 SDK-HMAC-SHA256 待签名字符串。
func stringToSign(canonicalRequest string, t time.Time) (string, error) {
	hash := sha256.New()
	_, err := hash.Write([]byte(canonicalRequest))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s\n%s\n%x",
		sdkAlgorithm, t.UTC().Format(basicDateTimeFormat), hash.Sum(nil)), nil
}

// signStringToSign 使用签名密钥对待签名字符串做 HMAC-SHA256。
func signStringToSign(stringToSign string, signingKey []byte) (string, error) {
	hm, err := hmacsha256(signingKey, stringToSign)
	return fmt.Sprintf("%x", hm), err
}

// hexEncodeSHA256Hash 计算 SHA-256 并返回十六进制字符串。
func hexEncodeSHA256Hash(body []byte) (string, error) {
	if body == nil {
		body = []byte("")
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// authHeaderValue 组装 Authorization 头值。
func authHeaderValue(signature, accessKey string, signedHeaders []string) string {
	return fmt.Sprintf("%s Access=%s, SignedHeaders=%s, Signature=%s",
		sdkAlgorithm, accessKey, strings.Join(signedHeaders, ";"), signature)
}

// Signer 华为云 SDK-HMAC-SHA256 签名器。
type Signer struct {
	Key    string
	Secret string
}

// Sign 为 HTTP 请求添加 SDK-HMAC-SHA256 认证头。
func (s *Signer) Sign(r *http.Request) error {
	var t time.Time
	var err error
	var dt string
	if dt = r.Header.Get(headerXDate); dt != "" {
		t, err = time.Parse(basicDateTimeFormat, dt)
	}
	if err != nil || dt == "" {
		t = time.Now()
		r.Header.Set(headerXDate, t.UTC().Format(basicDateTimeFormat))
	}
	if r.Host == "" && r.URL != nil {
		r.Host = r.URL.Host
	}
	signedHeaders := signedHeaders(r)
	canonicalReq, err := canonicalRequest(r, signedHeaders)
	if err != nil {
		return err
	}
	stringToSign, err := stringToSign(canonicalReq, t)
	if err != nil {
		return err
	}
	signature, err := signStringToSign(stringToSign, []byte(s.Secret))
	if err != nil {
		return err
	}
	authValue := authHeaderValue(signature, s.Key, signedHeaders)
	r.Header.Set(headerAuthorization, authValue)
	return nil
}
