package providerkit

import (
	"context"
	"fmt"
)

// PageFetch 拉取一页数据；hasMore 表示是否还有下一页。
type PageFetch[T any] func(ctx context.Context, page int) (items []T, hasMore bool, err error)

// CollectPages 从 page=1 起顺序拉取，直到 hasMore=false 或单页空列表。
//
// maxPages 防止异常 API 死循环；<=0 时默认 1000。
// 若已拉满 maxPages 仍有下一页，返回错误（避免静默截断）。
func CollectPages[T any](ctx context.Context, fetch PageFetch[T], maxPages int) ([]T, error) {
	if maxPages <= 0 {
		maxPages = 1000
	}
	var out []T
	for page := 1; page <= maxPages; page++ {
		items, hasMore, err := fetch(ctx, page)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page, err)
		}
		out = append(out, items...)
		if !hasMore || len(items) == 0 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("pagination exceeded maxPages=%d", maxPages)
}
