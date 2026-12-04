package luadns

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "luadns",
		Short:      "LuaDNS - 需 --email 与 --api-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "email", Usage: "LuaDNS 账号邮箱 (必填)"},
			{Name: "api-key", Usage: "LuaDNS API Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["email"], auth["api_key"]), nil
		},
	})
}
