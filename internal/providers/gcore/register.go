package gcore

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "gcore",
		Short:      "Gcore Managed DNS - 需 --api-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "Gcore API Key (必填，可带或不带 apikey 前缀)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"]), nil
		},
	})
}
