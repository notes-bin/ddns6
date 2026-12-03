package exoscale

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// defaultReqExpire 为请求签名默认有效期（与 egoscale 一致）。
const defaultReqExpire = 10 * time.Minute

// signRequest 使用 EXO2-HMAC-SHA256 为请求附加 Authorization 头。
//
// 签名消息（各段以 \n 连接）：
//  1. "METHOD EscapedPath"
//  2. body 字符串（无则空行）
//  3. 单值 query 参数值按参数名排序后拼接（无则空）
//  4. 签 headers：空
//  5. expiration Unix 时间戳
func signRequest(req *http.Request, apiKey, apiSecret string, expiration time.Time) error {
	headerParts := []string{"EXO2-HMAC-SHA256 credential=" + apiKey}

	// 1. METHOD + EscapedPath
	sigParts := []string{fmt.Sprintf("%s %s", req.Method, req.URL.EscapedPath())}

	// 2. body
	body := ""
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return fmt.Errorf("failed to read request body for signing: %w", err)
		}
		if err := req.Body.Close(); err != nil {
			return fmt.Errorf("failed to close request body: %w", err)
		}
		body = string(data)
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	sigParts = append(sigParts, body)

	// 3. 单值 query 参数（按名排序后拼接值）
	signedParams, paramsValues := extractRequestParameters(req)
	sigParts = append(sigParts, paramsValues)
	if len(signedParams) > 0 {
		headerParts = append(headerParts, "signed-query-args="+strings.Join(signedParams, ";"))
	}

	// 4. signed headers（当前无）
	sigParts = append(sigParts, "")

	// 5. expiration
	expires := fmt.Sprint(expiration.Unix())
	sigParts = append(sigParts, expires)
	headerParts = append(headerParts, "expires="+expires)

	mac := hmac.New(sha256.New, []byte(apiSecret))
	if _, err := mac.Write([]byte(strings.Join(sigParts, "\n"))); err != nil {
		return fmt.Errorf("failed to compute hmac: %w", err)
	}
	headerParts = append(headerParts, "signature="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))

	req.Header.Set("Authorization", strings.Join(headerParts, ","))
	return nil
}

// extractRequestParameters 提取恰好有一个值的 query 参数名（排序）及其值拼接。
func extractRequestParameters(req *http.Request) ([]string, string) {
	query := req.URL.Query()
	names := make([]string, 0, len(query))
	for param, values := range query {
		if len(values) == 1 {
			names = append(names, param)
		}
	}
	slices.Sort(names)

	var values strings.Builder
	for _, param := range names {
		values.WriteString(query.Get(param))
	}
	return names, values.String()
}
