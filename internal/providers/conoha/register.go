package conoha

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "conoha",
		Short:      "ConoHa - 需 --username、--password、--tenant-id、--identity-api",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "username", Usage: "ConoHa API 用户名 (必填)"},
			{Name: "password", Usage: "ConoHa API 密码 (必填)"},
			{Name: "tenant-id", Usage: "ConoHa 租户 ID (必填)"},
			{Name: "identity-api", Usage: "ConoHa Identity API 地址 (必填，如 https://identity.tyo1.conoha.io/v2.0)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["username"], auth["password"], auth["tenant_id"], auth["identity_api"]), nil
		},
	})
}
