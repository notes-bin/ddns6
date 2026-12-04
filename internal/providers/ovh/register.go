package ovh

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "ovh",
		Short:      "OVH - 需 --application-key、--application-secret、--consumer-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "application-key", Usage: "OVH Application Key (必填)"},
			{Name: "application-secret", Usage: "OVH Application Secret (必填)"},
			{Name: "consumer-key", Usage: "OVH Consumer Key (必填，需授权 /domain/zone/* 的 GET/POST/PUT/DELETE)"},
			{Name: "endpoint", Usage: "OVH 端点：ovh-eu(默认)/ovh-us/ovh-ca/kimsufi-eu/kimsufi-ca/soyoustart-eu/soyoustart-ca 或 https URL", IsOptional: true},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			base, err := ResolveEndpoint(auth["endpoint"])
			if err != nil {
				return nil, err
			}
			return NewClient(auth["application_key"], auth["application_secret"], auth["consumer_key"], WithBaseURL(base)), nil
		},
	})
}
