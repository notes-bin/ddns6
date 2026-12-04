package porkbun

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "porkbun",
		Short:      "Porkbun DNS API - 需 --api-key 和 --api-secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "Porkbun API Key (必填)"},
			{Name: "api-secret", Usage: "Porkbun Secret API Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"], auth["api_secret"]), nil
		},
	})
}
