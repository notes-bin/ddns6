package providerkit

import (
	"context"
	"sync"
	"testing"
)

func TestResolveZone_LongestMatchDespiteParentCache(t *testing.T) {
	var cache sync.Map
	cache.Store("delegated.example.com", "example.com") // 错误的短缓存

	lookups := []string{}
	z, err := ResolveZone(t.Context(), &cache, "delegated.example.com", func(ctx context.Context, candidate string) (bool, error) {
		lookups = append(lookups, candidate)
		return candidate == "delegated.example.com", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if z != "delegated.example.com" {
		t.Fatalf("zone=%q", z)
	}
	if len(lookups) == 0 || lookups[0] != "delegated.example.com" {
		t.Fatalf("应先探测最长候选, got %v", lookups)
	}
}

func TestResolveZone_CacheHit(t *testing.T) {
	var cache sync.Map
	// 查询名与 zone 相同：候选仅自身，无更长项，可直接命中缓存
	cache.Store("example.com", "example.com")
	calls := 0
	z, err := ResolveZone(t.Context(), &cache, "example.com", func(ctx context.Context, candidate string) (bool, error) {
		calls++
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if z != "example.com" {
		t.Fatalf("zone=%q", z)
	}
	if calls != 0 {
		t.Fatalf("缓存命中且无更长候选时不应探测, calls=%d", calls)
	}
}

func TestResolveZone_NotFound(t *testing.T) {
	_, err := ResolveZone(t.Context(), nil, "example.com", func(ctx context.Context, candidate string) (bool, error) {
		return false, nil
	})
	if err == nil {
		t.Fatal("期望 not found")
	}
}
