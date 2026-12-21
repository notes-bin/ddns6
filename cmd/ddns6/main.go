// Package main 是 ddns6 命令行程序的进程入口。
//
// 本文件不含业务逻辑：调用 internal/cli.Execute 解析并执行子命令。
//
// Execute 失败时以状态码 1 退出；错误文案由 cli 统一打印到 stderr，避免与 slog 重复。
//
// # 优雅退出（SIGINT / SIGTERM）
//
// 入口不直接注册信号；取消与收束由下游分层完成：
//
//  1. cli.Execute：signal.NotifyContext 绑定根 context，cobra 子命令经 ExecuteContext 下传；
//     一次性命令（check / list / records / clean）收到信号后取消进行中的 API 请求。
//  2. ddns.RunServiceContext：继承命令 context，并再次 NotifyContext；主循环 select 到 ctx.Done() 后进入收束：
//     - 停止接收新的 Netlink / 轮询触发；
//     - 等待进行中的 sync（最多 5 秒），超时仅打 Warn 后继续退出；
//     - metrics 子 context 随父 ctx 取消，defer Wait 收束 Serve goroutine；
//     - 正常收束返回 nil，main 以 0 退出。
//
// 因此 Ctrl+C / systemd stop 不会在入口处 os.Exit，而是先取消 context，再让服务层收尾。
package main

import (
	"os"

	"github.com/notes-bin/ddns6/internal/cli"
)

// main 为进程入口：委托 cli.Execute，仅根据 error 决定退出码。
// 优雅退出见包注释；此处不做 signal 处理，避免与 cli / ddns 层重复注册。
func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
