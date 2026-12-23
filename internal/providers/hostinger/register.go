package hostinger

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "hostinger",
		Short:      "Hostinger DNS - 需 --token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "token", Usage: "Hostinger API Token (必填，Bearer)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["token"]), nil
		},
	})
}
