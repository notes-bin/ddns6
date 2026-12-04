package providerreg

import (
	"testing"

	"github.com/notes-bin/ddns6/internal/ddns"
)

func TestAuthKey(t *testing.T) {
	if got := AuthKey("secret-id"); got != "secret_id" {
		t.Fatalf("AuthKey = %q", got)
	}
}

func TestCapabilityString(t *testing.T) {
	if Full.String() != "full" {
		t.Fatalf("Full.String=%q", Full.String())
	}
	if UpdateOnly.String() != "update_only" {
		t.Fatalf("UpdateOnly.String=%q", UpdateOnly.String())
	}
}

func TestRequireAuth(t *testing.T) {
	d := Descriptor{
		Name: "x",
		Flags: []Flag{
			{Name: "token", Usage: "t"},
			{Name: "extra", Usage: "e", Optional: true},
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
	const name = "test-only-provider-reg"
	Register(Descriptor{
		Name:       name,
		Short:      "test",
		Capability: UpdateOnly,
		Flags:      []Flag{{Name: "token", Usage: "t"}},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return nil, nil
		},
	})
	d, ok := Lookup(name)
	if !ok || d.Capability != UpdateOnly {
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
	const name = "dup-provider-reg-test"
	d := Descriptor{
		Name: name, Short: "d", Capability: Full,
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
