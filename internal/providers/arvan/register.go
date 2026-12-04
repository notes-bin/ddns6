package arvan

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "arvan",
		Short:      "ArvanCloud - 需 --api-token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-token", Usage: "ArvanCloud API Token (必填，可带或不带 Apikey 前缀)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_token"]), nil
		},
	})
}
