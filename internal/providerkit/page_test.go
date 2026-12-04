package providerkit

import (
	"context"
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
