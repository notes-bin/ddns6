package exoscale

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "exoscale",
		Short:      "Exoscale - 需 --api-key 和 --secret-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "Exoscale API Key (必填)"},
			{Name: "secret-key", Usage: "Exoscale Secret Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"], auth["secret_key"]), nil
		},
	})
}
