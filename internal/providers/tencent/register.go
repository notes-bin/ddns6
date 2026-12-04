package tencent

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "tencent",
		Short:      "Tencent Cloud DNS (DNSPod API v3) - 需 --secret-id 和 --secret-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "secret-id", Usage: "Tencent Cloud SecretID (必填，从 https://console.cloud.tencent.com/cam 获取)"},
			{Name: "secret-key", Usage: "Tencent Cloud SecretKey (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["secret_id"], auth["secret_key"]), nil
		},
	})
}
