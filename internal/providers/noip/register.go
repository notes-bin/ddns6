package noip

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "noip",
		Short:      "No-IP (classic DDNS) - 需 --username 和 --password",
		Capability: providerreg.CapabilityUpdateOnly,
		Flags: []providerreg.Flag{
			{Name: "username", Usage: "No-IP Username (必填)"},
			{Name: "password", Usage: "No-IP Password (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["username"], auth["password"]), nil
		},
	})
}
