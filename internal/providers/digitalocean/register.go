package digitalocean

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "digitalocean",
		Short:      "DigitalOcean DNS API - 需 --token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "token", Usage: "DigitalOcean API Token (必填，需具有 write 权限)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["token"]), nil
		},
	})
}
