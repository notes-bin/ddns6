package godaddy

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "godaddy",
		Short:      "GoDaddy DNS - 需 --api-key 和 --api-secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "GoDaddy API Key (必填，从 GoDaddy Developer Portal 获取)"},
			{Name: "api-secret", Usage: "GoDaddy API Secret (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"], auth["api_secret"]), nil
		},
	})
}
