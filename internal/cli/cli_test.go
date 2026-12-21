package cli

import (
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/spf13/cobra"
)

// TestPrintVersion 验证版本输出包含 Version/Commit/BuildAt 三行。
func TestPrintVersion(t *testing.T) {
	out := captureStdout(t, printVersion)
	requireContains(t, out, "Version:", "Commit:", "BuildAt:")
}

// TestApplyEnvOverrides 验证环境变量可覆盖尚未被命令行设置的 flag。
func TestApplyEnvOverrides(t *testing.T) {
	initRootCmd()

	t.Setenv("DDNS6_DOMAIN", "env.example.com")
	t.Setenv("DDNS6_TTL", "300")
	t.Setenv("DDNS6_DEBUG", "true")
	t.Setenv("DDNS6_INTERVAL", "7m")
	t.Setenv("DDNS6_SUBDOMAIN", "api")
	t.Setenv("DDNS6_INTERFACE", "utun0")
	t.Setenv("DDNS6_LOG_FILE", "test.log")

	for _, name := range []string{"domain", "ttl", "debug", "interval", "subdomain", "interface", "log-file"} {
		if f := rootCmd.PersistentFlags().Lookup(name); f != nil {
			f.Changed = false
		}
	}

	applyEnvOverrides(rootCmd)

	checks := []struct {
		name string
		want any
	}{
		{"domain", "env.example.com"},
		{"ttl", 300},
		{"debug", true},
		{"interface", "utun0"},
		{"log-file", "test.log"},
	}
	for _, c := range checks {
		switch want := c.want.(type) {
		case string:
			if v, _ := rootCmd.PersistentFlags().GetString(c.name); v != want {
				t.Errorf("%s = %q, want %q", c.name, v, want)
			}
		case int:
			if v, _ := rootCmd.PersistentFlags().GetInt(c.name); v != want {
				t.Errorf("%s = %d, want %d", c.name, v, want)
			}
		case bool:
			if v, _ := rootCmd.PersistentFlags().GetBool(c.name); v != want {
				t.Errorf("%s = %v, want %v", c.name, v, want)
			}
		}
	}
	if v, err := rootCmd.PersistentFlags().GetDuration("interval"); err != nil || v.String() != "7m0s" {
		t.Errorf("interval = %v (%v), want 7m", v, err)
	}
}

// TestApplyEnvOverrides_BoolFalseAndBadInt 验证 DEBUG=0 生效，且非法 TTL 环境变量被忽略。
func TestApplyEnvOverrides_BoolFalseAndBadInt(t *testing.T) {
	initRootCmd()

	t.Setenv("DDNS6_DEBUG", "0")
	t.Setenv("DDNS6_TTL", "not-int")

	if f := rootCmd.PersistentFlags().Lookup("debug"); f != nil {
		rootCmd.PersistentFlags().Set("debug", "true")
		f.Changed = false
	}
	if f := rootCmd.PersistentFlags().Lookup("ttl"); f != nil {
		rootCmd.PersistentFlags().Set("ttl", "600")
		f.Changed = false
	}

	applyEnvOverrides(rootCmd)

	if v, _ := rootCmd.PersistentFlags().GetBool("debug"); v {
		t.Error("DDNS6_DEBUG=0 后 debug 应为 false")
	}
	if v, _ := rootCmd.PersistentFlags().GetInt("ttl"); v != 600 {
		t.Errorf("非法 TTL 环境变量应被忽略, got %d", v)
	}
}

// TestApplyEnvOverrides_BadInterval 验证非法 DDNS6_INTERVAL 被忽略，不把 interval 写成 0s。
func TestApplyEnvOverrides_BadInterval(t *testing.T) {
	initRootCmd()
	t.Setenv("DDNS6_INTERVAL", "not-a-duration")
	if f := rootCmd.PersistentFlags().Lookup("interval"); f != nil {
		rootCmd.PersistentFlags().Set("interval", "5m")
		f.Changed = false
	}
	applyEnvOverrides(rootCmd)
	got, err := rootCmd.PersistentFlags().GetDuration("interval")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "5m0s" && got.String() != "5m" {
		t.Errorf("非法 interval 环境变量应被忽略, got %s", got)
	}
}

// TestApplyEnvOverrides_InitLocalFlags 验证 init 本地 flag 也能吃到 DDNS6_*。
func TestApplyEnvOverrides_InitLocalFlags(t *testing.T) {
	initRootCmd()
	t.Setenv("DDNS6_DOMAIN", "from-env.example")
	t.Setenv("DDNS6_INTERVAL", "9m")
	if f := initCmd.Flags().Lookup("domain"); f != nil {
		f.Changed = false
		_ = initCmd.Flags().Set("domain", "")
		f.Changed = false
	}
	if f := initCmd.Flags().Lookup("interval"); f != nil {
		f.Changed = false
		_ = initCmd.Flags().Set("interval", "")
		f.Changed = false
	}
	applyEnvFlags(initCmd.Flags())
	if v, _ := initCmd.Flags().GetString("domain"); v != "from-env.example" {
		t.Errorf("init domain = %q, want from-env.example", v)
	}
	if v, _ := initCmd.Flags().GetString("interval"); v != "9m" {
		t.Errorf("init interval = %q, want 9m", v)
	}
}

// TestExecute_Version 验证 CLI 入口可执行 version 子命令。
func TestExecute_Version(t *testing.T) {
	withArgs(t, "ddns6", "version")
	out := captureStdout(t, func() {
		if err := Execute(); err != nil {
			t.Fatalf("Execute: %v", err)
		}
	})
	requireContains(t, out, "Version:")
}

// TestExecute_VersionFlag 验证 -V 打印版本后成功返回（不调用 os.Exit）。
func TestExecute_VersionFlag(t *testing.T) {
	withArgs(t, "ddns6", "-V")
	out := captureStdout(t, func() {
		if err := Execute(); err != nil {
			t.Fatalf("Execute(-V): %v", err)
		}
	})
	requireContains(t, out, "Version:")
}

// TestExecute_UnknownCommand 验证未知命令打印帮助并以非 nil error 返回（非 0 退出）。
func TestExecute_UnknownCommand(t *testing.T) {
	initRootCmd()
	withArgs(t, "ddns6", "not-a-real-command")

	oldErr, oldOut := os.Stderr, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr, os.Stdout = w, w
	err = Execute()
	w.Close()
	os.Stderr, os.Stdout = oldErr, oldOut
	if err == nil {
		t.Fatal("未知命令应返回 error")
	}
	requireErrContains(t, err, "command failed")
	var buf bytes.Buffer
	io.Copy(&buf, r)
	if buf.Len() == 0 {
		t.Error("未知命令应有错误/帮助输出")
	}
}

// TestExecute_UnknownFlag 验证非法 flag 打印帮助并以非 nil error 返回。
func TestExecute_UnknownFlag(t *testing.T) {
	initRootCmd()
	withArgs(t, "ddns6", "--not-a-real-flag")

	oldErr, oldOut := os.Stderr, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr, os.Stdout = w, w
	err = Execute()
	w.Close()
	os.Stderr, os.Stdout = oldErr, oldOut
	if err == nil {
		t.Fatal("非法 flag 应返回 error")
	}
	requireErrContains(t, err, "command failed")
	var buf bytes.Buffer
	io.Copy(&buf, r)
	if buf.Len() == 0 {
		t.Error("非法 flag 应有错误/帮助输出")
	}
}

// TestRegisteredCommands 验证 init 后 run/records/clean 已挂载运营商子命令。
func TestRegisteredCommands(t *testing.T) {
	initRootCmd()

	for _, tt := range []struct {
		parent, child string
	}{
		{"run", "tencent"},
		{"run", "duckdns"},
		{"records", "cloudflare"},
		{"records", "duckdns"},
		{"clean", "tencent"},
	} {
		parent := findCommand(rootCmd, tt.parent)
		if parent == nil {
			t.Fatalf("缺少 %s 命令", tt.parent)
		}
		if findCommand(parent, tt.child) == nil {
			t.Errorf("%s 应注册 %s", tt.parent, tt.child)
		}
	}

	duck := findCommand(findCommand(rootCmd, "records"), "duckdns")
	requireErrContains(t, duck.RunE(duck, nil), "does not support")
}

// findCommand 在 parent 的直接子命令中按名查找。
func findCommand(parent *cobra.Command, name string) *cobra.Command {
	for _, c := range parent.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}
