package namesilo

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "namesilo",
		Short:      "NameSilo DNS - 需 --api-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "NameSilo API Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"]), nil
		},
	})
}
