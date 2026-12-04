package all_test

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/notes-bin/ddns6/internal/providerreg"
	_ "github.com/notes-bin/ddns6/internal/providers/all"
)

// TestDocsSyncedWithRegistry 断言文档中的运营商数量与能力与 providerreg 一致。
func TestDocsSyncedWithRegistry(t *testing.T) {
	root := repoRoot(t)
	all := providerreg.All()
	n := len(all)
	if n == 0 {
		t.Fatal("registry empty: did you forget to import providers/all?")
	}

	providersMD := readFile(t, filepath.Join(root, "docs", "providers.md"))
	if !strings.Contains(providersMD, "共 "+strconv.Itoa(n)+" 家运营商") {
		t.Fatalf("docs/providers.md 缺少「共 %d 家运营商」；请运行: go generate ./internal/providerreg/...", n)
	}
	for _, p := range all {
		needle := "| `" + p.Name + "` |"
		if !strings.Contains(providersMD, needle) {
			t.Errorf("docs/providers.md 缺少运营商行: %s", p.Name)
		}
		wantRC := "| 支持 |"
		if p.Capability == providerreg.CapabilityUpdateOnly {
			wantRC = "| 受限 |"
		}
		// 粗检：该行应含对应能力列
		for line := range strings.SplitSeq(providersMD, "\n") {
			if strings.Contains(line, needle) && !strings.Contains(line, wantRC) {
				t.Errorf("%s 行 records/clean 与 Capability 不一致: %s", p.Name, line)
			}
		}
	}

	readme := readFile(t, filepath.Join(root, "README.md"))
	reBold := regexp.MustCompile(`内置 \*\*(\d+)\*\* 家`)
	m := reBold.FindStringSubmatch(readme)
	if m == nil {
		t.Fatal("README.md 缺少「内置 **N** 家」")
	}
	got, _ := strconv.Atoi(m[1])
	if got != n {
		t.Fatalf("README 宣称 %d 家，registry 为 %d；请运行 go generate ./internal/providerreg/...", got, n)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
