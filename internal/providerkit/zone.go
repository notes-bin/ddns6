package providerkit

import (
	"context"
	"fmt"
	"sync"

	"github.com/notes-bin/ddns6/pkg/domainutil"
)

// ZoneLookup 探测单个候选 zone 是否存在。
//
// 返回 found=true 表示该候选可用；若 API 明确「不存在」则 found=false 且 err=nil，
// 以便调用方尝试更短后缀。认证/5xx 等应返回 err（且 found=false）。
type ZoneLookup func(ctx context.Context, candidate string) (found bool, err error)

// ResolveZone 按最长后缀优先解析 zone，并写入 cache（key 为查询用的 FQDN/提示）。
//
// 缓存命中时仍会重探比缓存更长的候选，避免短 zone（example.com）挡住委派子域；
// 更长候选均不存在时沿用缓存的父 zone，不再重复探测父后缀。
func ResolveZone(ctx context.Context, cache *sync.Map, name string, lookup ZoneLookup) (string, error) {
	candidates := domainutil.ZoneCandidates(name)
	if len(candidates) == 0 {
		return "", fmt.Errorf("no zone candidates for %q", name)
	}
	name = candidates[0] // ZoneCandidates 已小写去尾点；完整名在首位

	cached := ""
	if cache != nil {
		if v, ok := cache.Load(name); ok {
			if z, ok := v.(string); ok && z != "" && isSuffixZone(name, z) {
				cached = z
				// 没有更长候选时，缓存已是最长匹配
				if !hasLongerCandidate(candidates, z) {
					return z, nil
				}
			}
		}
	}

	for _, c := range candidates {
		if cached != "" && c == cached {
			// 更长候选均不存在，沿用已缓存的父 zone
			return cached, nil
		}
		found, err := lookup(ctx, c)
		if err != nil {
			return "", fmt.Errorf("zone lookup %q: %w", c, err)
		}
		if found {
			if cache != nil {
				cache.Store(name, c)
			}
			return c, nil
		}
	}
	if cached != "" {
		return cached, nil
	}
	return "", fmt.Errorf("zone not found for %q", name)
}

func isSuffixZone(name, zone string) bool {
	if name == zone {
		return true
	}
	return len(name) > len(zone) && name[len(name)-len(zone)-1] == '.' && name[len(name)-len(zone):] == zone
}

func hasLongerCandidate(candidates []string, cached string) bool {
	for _, c := range candidates {
		if c == cached {
			return false
		}
		if len(c) > len(cached) {
			return true
		}
	}
	return false
}
