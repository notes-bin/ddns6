package providerreg

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// testRegSeq 为测试注册名提供进程内唯一后缀，避免 go test -count=2 因重复注册 panic。
var testRegSeq atomic.Uint64

// uniqueRegName 生成仅用于本测试进程的运营商名。
func uniqueRegName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, testRegSeq.Add(1))
}

func TestAuthKey(t *testing.T) {
	if got := AuthKey("secret-id"); got != "secret_id" {
		t.Fatalf("AuthKey = %q", got)
	}
}

// TestCount 验证 Count 与 All 长度一致。
func TestCount(t *testing.T) {
	if Count() != len(All()) {
		t.Fatalf("Count()=%d All()=%d", Count(), len(All()))
	}
}

func TestCapabilityString(t *testing.T) {
	if CapabilityUnknown.String() != "unknown" {
		t.Fatalf("Unknown.String=%q", CapabilityUnknown.String())
	}
	if CapabilityFull.String() != "full" {
		t.Fatalf("Full.String=%q", CapabilityFull.String())
	}
	if CapabilityUpdateOnly.String() != "update_only" {
		t.Fatalf("UpdateOnly.String=%q", CapabilityUpdateOnly.String())
	}
}

func TestRequireAuth(t *testing.T) {
	d := Descriptor{
		Name: "x",
		Flags: []Flag{
			{Name: "token", Usage: "t"},
			{Name: "extra", Usage: "e", IsOptional: true},
		},
	}
	if err := RequireAuth(d, map[string]string{}); err == nil {
		t.Fatal("应拒绝缺少 token")
	}
	if err := RequireAuth(d, map[string]string{"token": "ok"}); err != nil {
		t.Fatalf("仅缺 optional 时应通过: %v", err)
	}
}

func TestRegisterLookupIsUpdateOnly(t *testing.T) {
	name := uniqueRegName("test-only-provider-reg")
	Register(Descriptor{
		Name:       name,
		Short:      "test",
		Capability: CapabilityUpdateOnly,
		Flags:      []Flag{{Name: "token", Usage: "t"}},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return nil, nil
		},
	})
	d, ok := Lookup(name)
	if !ok || d.Capability != CapabilityUpdateOnly {
		t.Fatalf("Lookup: ok=%v cap=%v", ok, d.Capability)
	}
	if !IsUpdateOnly(name) {
		t.Fatal("IsUpdateOnly 应为 true")
	}
	if IsUpdateOnly("no-such-provider") {
		t.Fatal("未注册不应为 update-only")
	}
	found := false
	for _, x := range All() {
		if x.Name == name {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("All 应包含已注册项")
	}
}

func TestDuplicateRegisterPanics(t *testing.T) {
	name := uniqueRegName("dup-provider-reg-test")
	d := Descriptor{
		Name: name, Short: "d", Capability: CapabilityFull,
		New: func(auth map[string]string) (ddns.DNSProvider, error) { return nil, nil },
	}
	Register(d)
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate")
		}
	}()
	Register(d)
}

// TestRegisterInvalidCapabilityPanics 验证非法 Capability 在注册时 panic。
func TestRegisterInvalidCapabilityPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic on invalid Capability")
		}
		msg, _ := r.(string)
		if !strings.Contains(msg, "invalid Capability") {
			t.Fatalf("panic 信息应包含 invalid Capability, got %#v", r)
		}
	}()
	Register(Descriptor{
		Name:       "invalid-cap-provider-reg-test",
		Short:      "x",
		Capability: Capability(99),
		New:        func(auth map[string]string) (ddns.DNSProvider, error) { return nil, nil },
	})
}

// TestLookupAllCloneFlags 验证 Lookup/All 返回的 Flags 为副本，修改不影响注册表。
func TestLookupAllCloneFlags(t *testing.T) {
	name := uniqueRegName("clone-flags-provider-reg-test")
	Register(Descriptor{
		Name:       name,
		Short:      "clone",
		Capability: CapabilityFull,
		Flags:      []Flag{{Name: "token", Usage: "t"}},
		New:        func(auth map[string]string) (ddns.DNSProvider, error) { return nil, nil },
	})

	d, ok := Lookup(name)
	if !ok {
		t.Fatal("Lookup 应成功")
	}
	d.Flags[0].Name = "mutated"
	d2, _ := Lookup(name)
	if d2.Flags[0].Name != "token" {
		t.Fatalf("Lookup 应返回 Flags 副本, got %q", d2.Flags[0].Name)
	}

	all := All()
	for i := range all {
		if all[i].Name != name {
			continue
		}
		all[i].Flags[0].Name = "mutated-all"
		break
	}
	d3, _ := Lookup(name)
	if d3.Flags[0].Name != "token" {
		t.Fatalf("All 应返回 Flags 副本, got %q", d3.Flags[0].Name)
	}
}

// TestNewFromAuthWrapsNewError 验证 New 失败时错误带 provider 名。
func TestNewFromAuthWrapsNewError(t *testing.T) {
	name := uniqueRegName("new-err-provider-reg-test")
	base := errors.New("construct failed")
	Register(Descriptor{
		Name:       name,
		Short:      "err",
		Capability: CapabilityFull,
		Flags:      []Flag{{Name: "token", Usage: "t"}},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return nil, base
		},
	})
	_, err := NewFromAuth(name, map[string]string{"token": "ok"})
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), name) {
		t.Fatalf("错误应包含 provider 名, got %v", err)
	}
	if !errors.Is(err, base) {
		t.Fatalf("应能 unwrap 到 base, got %v", err)
	}
}
