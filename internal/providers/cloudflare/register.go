package cloudflare

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "cloudflare",
		Short:      "Cloudflare DNS - 需 --api-token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-token", Usage: "Cloudflare API Token (必填，需具有 DNS:Edit 权限)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(WithAPIToken(auth["api_token"])), nil
		},
	})
}
