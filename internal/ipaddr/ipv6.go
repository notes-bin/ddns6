// Package ipaddr 负责发现本机可用于 DDNS 的公网 IPv6 地址。
//
// IPv6Addr 对传入的多个 IPv6Fetcher 随机打乱后并发竞速，返回首个成功且通过 IsPublicIPv6 校验的地址。
//
// 内置实现：HTTPIPv6Fetcher（请求返回纯文本 IP 的 URL）、DNSFetcher（向指定 DNS 建 UDP6 连接读取本地地址）。
//
// 示例：
//
//	ip, err := ipaddr.IPv6Addr(ctx,
//	    ipaddr.NewHTTPIPv6Fetcher("https://6.ipw.cn"),
//	    ipaddr.NewDNSFetcher("2001:4860:4860::8888"),
//	)
package ipaddr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"slices"
	"time"
)

// IPv6Fetcher 定义获取本机 IPv6 地址的接口；实现须尊重 ctx 取消与超时。
type IPv6Fetcher interface {
	Fetch(ctx context.Context) (net.IP, error)
}

// IsPublicIPv6 判断是否为可用于 DDNS 的公网 IPv6：
// 必须是 IPv6（非 IPv4）、全局单播，且非私有（ULA 等）。
func IsPublicIPv6(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.To16() == nil || ip.To4() != nil {
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// fetchTimeout 为单次 IPv6Addr 竞速的总超时。
const fetchTimeout = 5 * time.Second

// IPv6Addr 获取本机 IPv6 地址。
//
// 每次调用随机打乱 fetchers 后并发执行，返回第一个成功地址；
// 全部失败则返回错误。总超时 5 秒，并受父 context 约束。
// 取消或超时时立即返回，不再等待忽略 ctx 的 fetcher。
func IPv6Addr(ctx context.Context, fetchers ...IPv6Fetcher) (net.IP, error) {
	if len(fetchers) == 0 {
		return nil, fmt.Errorf("no fetcher provided")
	}

	// 随机顺序，避免长期偏倚某一上游
	shuffled := slices.Clone(fetchers)
	rand.Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})

	slog.Debug("attempting to fetch IPv6 address", "module", "ipaddr", "fetcher_count", len(fetchers))

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	resultCh := make(chan net.IP, len(shuffled))
	errCh := make(chan error, len(shuffled))

	for _, fn := range shuffled {
		go func() {
			slog.Debug("starting fetcher", "module", "ipaddr", "fetcher", fn)
			ip, err := fn.Fetch(ctx)
			if err != nil {
				// 取消多为竞速副作用；超时与其它错误才值得关注
				switch {
				case errors.Is(err, context.Canceled):
					slog.Debug("fetcher canceled", "module", "ipaddr", "fetcher", fn)
				case errors.Is(err, context.DeadlineExceeded):
					slog.Info("fetcher timed out", "module", "ipaddr", "fetcher", fn)
				default:
					slog.Warn("fetcher failed", "module", "ipaddr", "fetcher", fn, "err", err)
				}
				errCh <- err
				return
			}
			cloned := slices.Clone(ip)
			if !IsPublicIPv6(cloned) {
				errCh <- fmt.Errorf("fetcher returned non-public ipv6: %s", cloned)
				return
			}
			// 拷贝后再发送，避免与 dial/缓冲底层切片别名
			resultCh <- cloned
		}()
	}

	var lastErr error
	var canceledCount, timeoutCount, failedCount int
	remaining := len(shuffled)
	for remaining > 0 {
		select {
		case ip := <-resultCh:
			slog.Info("IPv6 address obtained successfully",
				"module", "ipaddr",
				"ipv6", ip.String(),
				"canceled", canceledCount, "timed_out", timeoutCount, "failed", failedCount)
			return ip, nil
		case err := <-errCh:
			lastErr = err
			remaining--
			switch {
			case errors.Is(err, context.Canceled):
				canceledCount++
			case errors.Is(err, context.DeadlineExceeded):
				timeoutCount++
			default:
				failedCount++
			}
		case <-ctx.Done():
			// 立即解除调用方阻塞；其余 fetcher 依赖缓冲 channel 与 cancel 收尾
			slog.Error("IPv6 fetch canceled or timed out",
				"module", "ipaddr",
				"total", len(fetchers),
				"canceled", canceledCount, "timed_out", timeoutCount, "failed", failedCount,
				"err", ctx.Err())
			return nil, ctx.Err()
		}
	}

	slog.Error("all IPv6 fetchers failed",
		"module", "ipaddr",
		"total", len(fetchers),
		"canceled", canceledCount, "timed_out", timeoutCount, "failed", failedCount,
		"err", lastErr)
	return nil, fmt.Errorf("all %d fetchers failed: %w", len(fetchers), lastErr)
}
