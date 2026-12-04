package providerkit

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCollectPages(t *testing.T) {
	got, err := CollectPages(t.Context(), func(ctx context.Context, page int) ([]int, bool, error) {
		switch page {
		case 1:
			return []int{1, 2}, true, nil
		case 2:
			return []int{3}, false, nil
		default:
			t.Fatalf("unexpected page %d", page)
			return nil, false, nil
		}
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != 1 || got[2] != 3 {
		t.Fatalf("got=%v", got)
	}
}

// TestCollectPages_ExceedsMaxPages 验证触顶 maxPages 且仍有下一页时返回错误。
func TestCollectPages_ExceedsMaxPages(t *testing.T) {
	_, err := CollectPages(t.Context(), func(ctx context.Context, page int) ([]int, bool, error) {
		return []int{page}, true, nil
	}, 2)
	if err == nil {
		t.Fatal("期望 pagination exceeded 错误")
	}
	if !strings.Contains(err.Error(), "maxPages=2") {
		t.Fatalf("错误应包含 maxPages=2, got %v", err)
	}
}

// TestCollectPages_ExactMaxPagesComplete 验证刚好在 maxPages 页结束（hasMore=false）时成功。
func TestCollectPages_ExactMaxPagesComplete(t *testing.T) {
	got, err := CollectPages(t.Context(), func(ctx context.Context, page int) ([]int, bool, error) {
		if page == 2 {
			return []int{2}, false, nil
		}
		return []int{page}, true, nil
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got=%v", got)
	}
}

// TestCollectPages_EmptyPageStops 验证空页提前结束，即使 hasMore=true。
func TestCollectPages_EmptyPageStops(t *testing.T) {
	got, err := CollectPages(t.Context(), func(ctx context.Context, page int) ([]int, bool, error) {
		if page == 1 {
			return []int{1}, true, nil
		}
		return nil, true, nil
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("got=%v", got)
	}
}

// TestCollectPages_WrapsFetchError 验证拉取失败时错误带页码并保留底层 cause。
func TestCollectPages_WrapsFetchError(t *testing.T) {
	base := errors.New("boom")
	_, err := CollectPages(t.Context(), func(ctx context.Context, page int) ([]int, bool, error) {
		if page == 2 {
			return nil, false, base
		}
		return []int{1}, true, nil
	}, 10)
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), "page 2") {
		t.Fatalf("错误应包含 page 2, got %v", err)
	}
	if !errors.Is(err, base) {
		t.Fatalf("应能 unwrap 到 base, got %v", err)
	}
}
