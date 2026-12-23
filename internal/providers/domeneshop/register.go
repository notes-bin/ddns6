package domeneshop

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "domeneshop",
		Short:      "Domeneshop DNS - 需 --token 和 --secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "token", Usage: "Domeneshop API Token (必填，Basic 用户名)"},
			{Name: "secret", Usage: "Domeneshop API Secret (必填，Basic 密码)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["token"], auth["secret"]), nil
		},
	})
}
