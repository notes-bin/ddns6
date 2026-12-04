package namecom

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "namecom",
		Short:      "Name.com DNS (API v4) - 需 --username 和 --token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "username", Usage: "Name.com API 用户名 (必填)"},
			{Name: "token", Usage: "Name.com API Token (必填，需将本机 IP 加入 API 白名单)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["username"], auth["token"]), nil
		},
	})
}
