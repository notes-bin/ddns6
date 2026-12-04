package duckdns

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "duckdns",
		Short:      "DuckDNS (free DDNS) - 需 --token",
		Capability: providerreg.CapabilityUpdateOnly,
		Flags: []providerreg.Flag{
			{Name: "token", Usage: "DuckDNS API Token (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["token"]), nil
		},
	})
}
