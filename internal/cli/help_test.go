package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/providerreg"
)

func helpOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	initRootCmd()
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	rootCmd.SetErr(&buf)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
	withArgs(t, append([]string{"ddns6"}, args...)...)
	err := rootCmd.Execute()
	return buf.String(), err
}

// TestHelpCommand_ProviderShortcut 验证 help tencent 能显示运营商必填参数。
func TestHelpCommand_ProviderShortcut(t *testing.T) {
	out, err := helpOutput(t, "help", "tencent")
	if err != nil {
		t.Fatalf("help tencent 不应失败: %v", err)
	}
	requireContains(t, out, "secret-id", "secret-key", "ddns6 run tencent")
}

// TestHelpCommand_NestedPath 验证 help run tencent 路径可用。
func TestHelpCommand_NestedPath(t *testing.T) {
	out, err := helpOutput(t, "help", "run", "tencent")
	if err != nil {
		t.Fatalf("help run tencent 不应失败: %v", err)
	}
	requireContains(t, out, "secret-id", "Tencent Cloud SecretID")
}

// TestHelpCommand_CheckInitProvider 验证 check/init 位置参数也能落到运营商帮助。
func TestHelpCommand_CheckInitProvider(t *testing.T) {
	for _, parent := range []string{"check", "init"} {
		t.Run(parent, func(t *testing.T) {
			out, err := helpOutput(t, "help", parent, "tencent")
			if err != nil {
				t.Fatalf("help %s tencent 不应失败: %v", parent, err)
			}
			requireContains(t, out, "secret-id", "secret-key")
		})
	}
}

// TestHelpCommand_RecordsCleanProvider 验证 records/clean 下运营商帮助。
func TestHelpCommand_RecordsCleanProvider(t *testing.T) {
	out, err := helpOutput(t, "help", "records", "cloudflare")
	if err != nil {
		t.Fatalf("help records cloudflare: %v", err)
	}
	requireContains(t, out, "api-token", "cloudflare")

	out, err = helpOutput(t, "help", "clean", "dnsexit")
	if err != nil {
		t.Fatalf("help clean dnsexit: %v", err)
	}
	requireContains(t, out, "dnsexit")
}

// TestHelpCommand_AllProvidersShortcut 全量运营商快捷 help <name> 均能解析到 run 子命令。
func TestHelpCommand_AllProvidersShortcut(t *testing.T) {
	initRootCmd()
	for _, p := range providerreg.All() {
		t.Run(p.Name, func(t *testing.T) {
			got, err := findHelpTarget(rootCmd, []string{p.Name})
			if err != nil {
				t.Fatalf("findHelpTarget(%q): %v", p.Name, err)
			}
			if got.Name() != p.Name {
				t.Fatalf("got command %q, want %q", got.Name(), p.Name)
			}
			if got.Parent() == nil || got.Parent().Name() != "run" {
				parent := "<nil>"
				if got.Parent() != nil {
					parent = got.Parent().Name()
				}
				t.Fatalf("%s 快捷应落到 run/%s, parent=%s", p.Name, p.Name, parent)
			}
		})
	}
}

// TestHelpCommand_AllProvidersUnderRunRecordsClean 验证每家运营商在 run/records/clean 下可解析。
func TestHelpCommand_AllProvidersUnderRunRecordsClean(t *testing.T) {
	initRootCmd()
	for _, p := range providerreg.All() {
		for _, parent := range []string{"run", "records", "clean"} {
			t.Run(parent+"/"+p.Name, func(t *testing.T) {
				got, err := findHelpTarget(rootCmd, []string{parent, p.Name})
				if err != nil {
					t.Fatalf("findHelpTarget(%s %s): %v", parent, p.Name, err)
				}
				if got.Name() != p.Name {
					t.Fatalf("got %q, want %q", got.Name(), p.Name)
				}
			})
		}
		for _, parent := range []string{"check", "init"} {
			t.Run(parent+"/"+p.Name, func(t *testing.T) {
				got, err := findHelpTarget(rootCmd, []string{parent, p.Name})
				if err != nil {
					t.Fatalf("findHelpTarget(%s %s): %v", parent, p.Name, err)
				}
				if got.Name() != p.Name || got.Parent() == nil || got.Parent().Name() != "run" {
					t.Fatalf("%s %s 应落到 run/%s", parent, p.Name, p.Name)
				}
			})
		}
	}
}

// TestHelpCommand_AllTopLevel 顶级命令均可 help。
func TestHelpCommand_AllTopLevel(t *testing.T) {
	initRootCmd()
	for _, name := range []string{"run", "init", "list", "check", "records", "clean", "version", "completion"} {
		t.Run(name, func(t *testing.T) {
			got, err := findHelpTarget(rootCmd, []string{name})
			if err != nil {
				t.Fatalf("findHelpTarget(%q): %v", name, err)
			}
			if got.Name() != name {
				t.Fatalf("got %q, want %q", got.Name(), name)
			}
		})
	}
}

// TestHelpCommand_CompletionShellArg 验证 help completion bash 不报错。
func TestHelpCommand_CompletionShellArg(t *testing.T) {
	out, err := helpOutput(t, "help", "completion", "bash")
	if err != nil {
		t.Fatalf("help completion bash: %v", err)
	}
	requireContains(t, out, "补全")
}

// TestHelpCommand_UnknownTopic 验证未知主题返回明确错误。
func TestHelpCommand_UnknownTopic(t *testing.T) {
	_, err := helpOutput(t, "help", "not-a-command")
	requireErrContains(t, err, "unknown help topic")
}

// TestInitHelpArg 验证 ddns6 init help 显示帮助，不把 help 当成运营商。
func TestInitHelpArg(t *testing.T) {
	out, err := helpOutput(t, "init", "help")
	if err != nil {
		t.Fatalf("init help 不应失败: %v", err)
	}
	requireContains(t, out, "config.yaml")
	if strings.Contains(out, "generating DDNS6") {
		t.Fatal("init help 不应进入生成配置流程")
	}
	if strings.Contains(out, `unsupported provider "help"`) {
		t.Fatal("不应把 help 当成运营商")
	}
}

// TestHelpArgRequested_Commands 验证各命令对位置参数 help 的处理一致。
func TestHelpArgRequested_Commands(t *testing.T) {
	cases := []struct {
		args []string
		want string // 帮助文案应包含
	}{
		{[]string{"init", "help"}, "config.yaml"},
		{[]string{"check", "help"}, "连通"},
		{[]string{"run", "help"}, "DDNS"},
		{[]string{"records", "help"}, "记录"},
		{[]string{"clean", "help"}, "删除"},
		{[]string{"list", "help"}, "运营商"},
		{[]string{"version", "help"}, "版本"},
		{[]string{"completion", "help"}, "补全"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			out, err := helpOutput(t, tc.args...)
			if err != nil {
				t.Fatalf("%v 不应失败: %v", tc.args, err)
			}
			requireContains(t, out, tc.want)
			if strings.Contains(out, `unsupported provider "help"`) ||
				strings.Contains(out, `unknown provider "help"`) ||
				strings.Contains(out, "unsupported shell: help") ||
				strings.Contains(out, "Version:") && tc.args[0] == "version" && !strings.Contains(out, "显示") {
				// version help 应显示 Long，不应只打印版本号三行
				if tc.args[0] == "version" && strings.HasPrefix(strings.TrimSpace(out), "Version:") {
					t.Fatalf("version help 应显示帮助而非版本号:\n%s", out)
				}
				if strings.Contains(out, `unsupported provider "help"`) ||
					strings.Contains(out, `unknown provider "help"`) ||
					strings.Contains(out, "unsupported shell: help") {
					t.Fatalf("%v 误把 help 当业务参数:\n%s", tc.args, out)
				}
			}
		})
	}
}

// TestHelpSkipsLogFile 验证纯帮助不因不可写 --log-file 失败。
func TestHelpSkipsLogFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "missing-dir", "ddns6.log")
	out, err := helpOutput(t, "help", "tencent", "--log-file", bad)
	if err != nil {
		t.Fatalf("help 不应因坏 log-file 失败: %v\n%s", err, out)
	}
	requireContains(t, out, "secret-id")
}

// TestInitInvalidProvider_NoGeneratingLine 验证无效运营商时不打印 generating。
func TestInitInvalidProvider_NoGeneratingLine(t *testing.T) {
	out, err := helpOutput(t, "init", "notaprovider")
	requireErrContains(t, err, "unsupported provider")
	if strings.Contains(out, "generating DDNS6") {
		t.Fatalf("无效 provider 不应打印 generating:\n%s", out)
	}
}

// TestVersionRejectsUnknownArg 验证 version 拒绝非 help 多余参数。
func TestVersionRejectsUnknownArg(t *testing.T) {
	_, err := helpOutput(t, "version", "foo")
	if err == nil {
		t.Fatal("version foo 应失败")
	}
}

// TestFindHelpTarget 覆盖空参数、根路径与运营商快捷。
func TestFindHelpTarget(t *testing.T) {
	initRootCmd()

	got, err := findHelpTarget(rootCmd, nil)
	if err != nil || got != rootCmd {
		t.Fatalf("空参数应返回 root, got=%v err=%v", got, err)
	}

	got, err = findHelpTarget(rootCmd, []string{"run"})
	if err != nil || got.Name() != "run" {
		t.Fatalf("help run 应定位 run, got=%v err=%v", got, err)
	}

	got, err = findHelpTarget(rootCmd, []string{"cloudflare"})
	if err != nil || got.Name() != "cloudflare" {
		t.Fatalf("运营商快捷应定位 cloudflare, got=%v err=%v", got, err)
	}

	got, err = findHelpTarget(rootCmd, []string{"check", "alicloud"})
	if err != nil || got.Name() != "alicloud" || got.Parent() == nil || got.Parent().Name() != "run" {
		t.Fatalf("help check alicloud 应落到 run/alicloud, got=%v err=%v", got, err)
	}
}
