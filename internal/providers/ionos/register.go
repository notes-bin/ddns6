package ionos

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "ionos",
		Short:      "IONOS DNS - 需 --prefix 和 --secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "prefix", Usage: "IONOS API Key Prefix (必填)"},
			{Name: "secret", Usage: "IONOS API Key Secret (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["prefix"], auth["secret"]), nil
		},
	})
}
