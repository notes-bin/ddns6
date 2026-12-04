// Command gendocs 根据 providerreg 生成 docs/providers.md 对照表，并同步 README 中的运营商数量。
//
// 用法（在仓库根目录）:
//
//	go run ./internal/providerreg/cmd/gendocs
//	go generate ./internal/providerreg/...
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/notes-bin/ddns6/internal/providerreg"
	_ "github.com/notes-bin/ddns6/internal/providers/all"
)

const (
	tableBegin = "<!-- BEGIN:PROVIDER_TABLE -->"
	tableEnd   = "<!-- END:PROVIDER_TABLE -->"
)

func main() {
	root, err := repoRoot()
	if err != nil {
		fail(err)
	}
	all := providerreg.All()
	if len(all) == 0 {
		fail(fmt.Errorf("no providers registered"))
	}

	table := renderTable(all)
	providersPath := filepath.Join(root, "docs", "providers.md")
	if err := patchMarkedSection(providersPath, tableBegin, tableEnd, table); err != nil {
		fail(err)
	}

	readmePath := filepath.Join(root, "README.md")
	if err := syncREADMECount(readmePath, len(all)); err != nil {
		fail(err)
	}

	fmt.Printf("gendocs: synced %d providers → docs/providers.md, README.md\n", len(all))
}

func renderTable(all []providerreg.Descriptor) string {
	var b strings.Builder
	fmt.Fprintf(&b, "共 %d 家运营商，与 `providerreg` / `ddns6 list` / `internal/providers/all` 一致。\n\n", len(all))
	b.WriteString("| CLI 名称 | 必填参数 | 配置文件字段 (`auth`) | records/clean | 说明 |\n")
	b.WriteString("|----------|---------|----------------------|---------------|------|\n")
	for _, p := range all {
		var flags, keys []string
		for _, f := range p.Flags {
			if f.IsOptional {
				continue
			}
			flags = append(flags, "`--"+f.Name+"`")
			keys = append(keys, "`"+providerreg.AuthKey(f.Name)+"`")
		}
		rc := "支持"
		if p.Capability == providerreg.CapabilityUpdateOnly {
			rc = "受限"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n",
			p.Name,
			strings.Join(flags, " "),
			strings.Join(keys, " "),
			rc,
			escapeCell(p.Short),
		)
	}
	return b.String()
}

func escapeCell(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}

func patchMarkedSection(path, begin, end, body string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	content := string(data)
	i := strings.Index(content, begin)
	j := strings.Index(content, end)
	if i < 0 || j < 0 || j < i {
		return fmt.Errorf("%s: missing markers %s ... %s", path, begin, end)
	}
	var out bytes.Buffer
	out.WriteString(content[:i+len(begin)])
	out.WriteByte('\n')
	out.WriteString(strings.TrimRight(body, "\n"))
	out.WriteByte('\n')
	out.WriteString(content[j:])
	return os.WriteFile(path, out.Bytes(), 0o644)
}

func syncREADMECount(path string, n int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	content := string(data)
	// 同步常见「N 家」表述（保留 ** 加粗形式）
	reBold := regexp.MustCompile(`内置 \*\*\d+\*\* 家`)
	content = reBold.ReplaceAllString(content, fmt.Sprintf("内置 **%d** 家", n))
	rePlain := regexp.MustCompile(`内置 \d+ 家 DNS 运营商`)
	content = rePlain.ReplaceAllString(content, fmt.Sprintf("内置 %d 家 DNS 运营商", n))
	reBullet := regexp.MustCompile(`- \d+ 家运营商；`)
	content = reBullet.ReplaceAllString(content, fmt.Sprintf("- %d 家运营商；", n))
	reDocLink := regexp.MustCompile(`\| \[DNS 运营商\]\(docs/providers\.md\) \| \d+ 家`)
	content = reDocLink.ReplaceAllString(content, fmt.Sprintf("| [DNS 运营商](docs/providers.md) | %d 家", n))
	return os.WriteFile(path, []byte(content), 0o644)
}

func repoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found from %s", wd)
		}
		dir = parent
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "gendocs: %v\n", err)
	os.Exit(1)
}
