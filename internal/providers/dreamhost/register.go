package dreamhost

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "dreamhost",
		Short:      "DreamHost - 需 --api-key（v1 Bearer，dns:read/dns:write）",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "api-key", Usage: "DreamHost API Key (必填，v1 新密钥，需 dns:read 与 dns:write；旧版 key 已失效)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["api_key"]), nil
		},
	})
}
