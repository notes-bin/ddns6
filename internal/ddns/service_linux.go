//go:build linux

package ddns

// 本文件实现 Linux 平台的地址变化触发：Netlink RTM_NEWADDR + 防抖，并并行 interval 核对。

import (
	"context"
	"log/slog"
	"net"
	"time"

	"github.com/notes-bin/ddns6/internal/ipaddr"
	"github.com/vishvananda/netlink"
)

// debounceDuration 为 Netlink 事件的防抖等待时间。
//
// PPPoE 重拨后新地址可能尚未稳定（SLAAC/临时地址仍在生成）；
// 10 秒窗口足以覆盖绝大多数场景。
const debounceDuration = 10 * time.Second

// startTrigger 启动 Netlink 地址监听，并并行启动 interval 轮询核对。
//
// Netlink：公网 IPv6 变化经 debounce 后触发，保证及时更新 AAAA。
// 轮询：即使 IP 不变也定期触发，用于发现远端记录被删/改坏（与 Netlink 共用 triggerCh + 单飞）。
// iface 非空时 Netlink 只处理该接口。订阅失败时仅保留轮询（已在并行启动）。
func startTrigger(ctx context.Context, interval time.Duration, iface string) <-chan struct{} {
	triggerCh := make(chan struct{}, 1)
	interval = normalizeInterval(interval)

	// 远端漂移核对：与 Netlink 并行，失败回退时也不会缺轮询。
	go pollingLoop(ctx, triggerCh, interval)

	go func() {
		var targetIndex int
		if iface != "" {
			ifi, err := net.InterfaceByName(iface)
			if err != nil {
				slog.Error("failed to resolve interface name, continuing with interval polling only",
					"module", "ddns", "interface", iface, "err", err,
					"interval", interval)
				return
			}
			targetIndex = ifi.Index
			slog.Debug("filtering netlink events by interface",
				"module", "ddns", "interface", iface, "index", targetIndex)
		}

		subCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		updates := make(chan netlink.AddrUpdate, 128)
		if err := netlink.AddrSubscribe(updates, subCtx.Done()); err != nil {
			slog.Warn("netlink subscribe failed, continuing with interval polling only",
				"module", "ddns", "err", err, "interval", interval)
			return
		}

		slog.Info("netlink address listener started",
			"module", "ddns", "interface", iface, "debounce", debounceDuration,
			"verify_interval", interval)

		var debounceTimer *time.Timer
		var timerC <-chan time.Time

		for {
			select {
			case update, ok := <-updates:
				if !ok {
					slog.Warn("netlink update channel closed, continuing with interval polling only",
						"module", "ddns", "interval", interval)
					cancel()
					return
				}

				if !update.NewAddr || update.LinkAddress.IP == nil {
					continue
				}

				// 忽略 IPv4、link-local、ULA 等非公网地址
				if !ipaddr.IsPublicIPv6(update.LinkAddress.IP) {
					continue
				}

				if targetIndex > 0 && update.LinkIndex != targetIndex {
					continue
				}

				if debounceTimer == nil {
					debounceTimer = time.NewTimer(debounceDuration)
					timerC = debounceTimer.C
				} else {
					if !debounceTimer.Stop() {
						select {
						case <-debounceTimer.C:
						default:
						}
					}
					debounceTimer.Reset(debounceDuration)
				}

				slog.Debug("IPv6 address change detected, debounce timer reset",
					"module", "ddns",
					"interface_index", update.LinkIndex,
					"addr", update.LinkAddress.IP.String())

			case <-timerC:
				slog.Debug("debounce timer expired, triggering DNS sync",
					"module", "ddns")
				select {
				case triggerCh <- struct{}{}:
				default:
				}
				debounceTimer = nil
				timerC = nil

			case <-ctx.Done():
				slog.Debug("netlink trigger shutting down",
					"module", "ddns")
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
				return
			}
		}
	}()

	return triggerCh
}

// platformTriggerMode 返回当前平台的触发模式描述（日志用）。
func platformTriggerMode() string {
	return "netlink+debounce+interval"
}
