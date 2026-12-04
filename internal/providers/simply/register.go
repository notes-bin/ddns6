package simply

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "simply",
		Short:      "Simply.com - 需 --account --api-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "account", Usage: "Simply.com 账号名 (必填)"},
			{Name: "api-key", Usage: "Simply.com API Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["account"], auth["api_key"]), nil
		},
	})
}
