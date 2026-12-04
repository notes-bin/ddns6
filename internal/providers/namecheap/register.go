package namecheap

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "namecheap",
		Short:      "Namecheap DNS - 需 --api-key、--username、--client-ip",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "Namecheap API Key (必填)"},
			{Name: "username", Usage: "Namecheap Username (必填)"},
			{Name: "client-ip", Usage: "Namecheap API 白名单 IP (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"], auth["username"], auth["client_ip"]), nil
		},
	})
}
