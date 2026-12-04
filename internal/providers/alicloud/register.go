package alicloud

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "alicloud",
		Short:      "Alibaba Cloud DNS - 需 --access-key-id 和 --access-key-secret",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "access-key-id", Usage: "Alibaba Cloud Access Key ID (必填，从 RAM 用户获取)"},
			{Name: "access-key-secret", Usage: "Alibaba Cloud Access Key Secret (必填)"},
			{Name: "sign-version", Usage: "签名版本：v3（默认，ACS3-HMAC-SHA256）或 v1（HMAC-SHA1）", IsOptional: true},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			opts := []Option{}
			if sv := auth["sign_version"]; sv != "" {
				opts = append(opts, WithSignVersion(sv))
			}
			return NewClient(auth["access_key_id"], auth["access_key_secret"], opts...), nil
		},
	})
}
