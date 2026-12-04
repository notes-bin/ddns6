package servercow

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "servercow",
		Short:      "Servercow - 需 --username --password",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "username", Usage: "Servercow API 用户名 (必填)"},
			{Name: "password", Usage: "Servercow API 密码 (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["username"], auth["password"]), nil
		},
	})
}
