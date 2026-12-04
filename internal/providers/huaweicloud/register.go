package huaweicloud

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "huaweicloud",
		Short:      "Huawei Cloud DNS - 需 --access-key 和 --secret-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "access-key", Usage: "Huawei Cloud Access Key (必填，从 IAM 用户获取)"},
			{Name: "secret-key", Usage: "Huawei Cloud Secret Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["access_key"], auth["secret_key"]), nil
		},
	})
}
