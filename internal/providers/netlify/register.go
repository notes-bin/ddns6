package netlify

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "netlify",
		Short:      "Netlify DNS - 需 --token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "token", Usage: "Netlify Personal Access Token (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["token"]), nil
		},
	})
}
