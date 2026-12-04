package azure

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "azure",
		Short:      "Azure DNS - 需 --subscription-id、--tenant-id、--client-id、--client-secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "subscription-id", Usage: "Azure Subscription ID (必填)"},
			{Name: "tenant-id", Usage: "Azure Tenant ID (必填)"},
			{Name: "client-id", Usage: "Azure App/Client ID (必填)"},
			{Name: "client-secret", Usage: "Azure Client Secret (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(
				auth["subscription_id"],
				auth["tenant_id"],
				auth["client_id"],
				auth["client_secret"],
			), nil
		},
	})
}
