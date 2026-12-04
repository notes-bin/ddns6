// Package main 是 ddns6 命令行程序的进程入口。
//
// 本文件不含业务逻辑：调用 internal/cli.Execute 解析并执行子命令。
//
// Execute 失败时以状态码 1 退出；错误文案由 cli 统一打印到 stderr，避免与 slog 重复。
package main

import (
	"os"

	"github.com/notes-bin/ddns6/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
