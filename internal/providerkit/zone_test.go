package providerkit

import (
	"context"
	"errors"
	"strings"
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

// TestResolveZone_FQDNCacheHit 验证 FQDN 解析到父 zone 后，再次查询只重探更长候选。
func TestResolveZone_FQDNCacheHit(t *testing.T) {
	var cache sync.Map
	lookups := 0
	lookup := func(ctx context.Context, candidate string) (bool, error) {
		lookups++
		return candidate == "example.com", nil
	}
	z, err := ResolveZone(t.Context(), &cache, "www.example.com", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if z != "example.com" {
		t.Fatalf("zone=%q", z)
	}
	first := lookups
	if first != 2 {
		t.Fatalf("首次应探测 www 与 example.com, lookups=%d", first)
	}

	lookups = 0
	z, err = ResolveZone(t.Context(), &cache, "www.example.com", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if z != "example.com" {
		t.Fatalf("cached zone=%q", z)
	}
	if lookups != 1 {
		t.Fatalf("缓存命中后只应重探更长候选 www.example.com, lookups=%d", lookups)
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

// TestResolveZone_LookupErrorWrapsCandidate 验证探测失败时错误带候选 zone 上下文。
func TestResolveZone_LookupErrorWrapsCandidate(t *testing.T) {
	base := errors.New("api down")
	_, err := ResolveZone(t.Context(), nil, "www.example.com", func(ctx context.Context, candidate string) (bool, error) {
		if candidate == "www.example.com" {
			return false, base
		}
		return false, nil
	})
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), "www.example.com") {
		t.Fatalf("错误应包含候选 zone, got %v", err)
	}
	if !errors.Is(err, base) {
		t.Fatalf("应能 unwrap 到 base, got %v", err)
	}
}
