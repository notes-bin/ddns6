package he

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "he",
		Short:      "Hurricane Electric DNS (free DNS hosting) - 需 --password",
		Capability: providerreg.CapabilityUpdateOnly,
		Flags: []providerreg.Flag{
			{Name: "password", Usage: "HE DNS DDNS Key (必填，从 dns.he.net 获取)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["password"]), nil
		},
	})
}
