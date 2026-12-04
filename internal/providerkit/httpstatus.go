// Package providerkit 提供 DNS 运营商实现的薄辅助。
//
// 涵盖 zone 探测约定（最长匹配、仅「不存在」可试下一候选）、
// HTTP 状态分类与简单分页收集，避免各包复制易错逻辑。
//
// 新运营商优先使用；旧包可渐进迁移，不强制改写。
package providerkit

import "net/http"

// ZoneProbeAction 描述 zone 候选探测时对某次 HTTP 响应的处理。
type ZoneProbeAction int

const (
	// ZoneUnknown 为零值哨兵，表示未分类的探测结果。
	ZoneUnknown ZoneProbeAction = iota
	// ZoneFound 当前候选即命中 zone。
	ZoneFound
	// ZoneTryNext 仅当「未找到」时可安全尝试更短后缀。
	ZoneTryNext
	// ZoneAbort 认证失败或服务端错误等，不得伪装成 not found。
	ZoneAbort
)

// ClassifyZoneHTTP 按状态码决定 zone 探测是否可继续下一候选。
//
// 约定：仅 404（及部分 API 用的 400「不存在」需调用方自行判断）默认 TryNext；
// 401/403 与 5xx 必须 Abort。2xx 为 Found。
func ClassifyZoneHTTP(status int) ZoneProbeAction {
	switch {
	case status >= 200 && status < 300:
		return ZoneFound
	case status == http.StatusNotFound:
		return ZoneTryNext
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ZoneAbort
	case status >= 500:
		return ZoneAbort
	default:
		// 其它 4xx：默认中止，避免把权限/校验错误当成「无此 zone」
		return ZoneAbort
	}
}
