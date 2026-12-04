package cloudns

import (
	"errors"
	"strings"

	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "cloudns",
		Short:      "ClouDNS - 需 --auth-id 或 --sub-auth-id，以及 --auth-password",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "auth-id", Usage: "ClouDNS 主账号 auth-id (与 sub-auth-id 二选一)", IsOptional: true},
			{Name: "sub-auth-id", Usage: "ClouDNS 子账号 sub-auth-id (与 auth-id 二选一，同时提供时优先使用)", IsOptional: true},
			{Name: "auth-password", Usage: "ClouDNS API 密码 (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			authID := strings.TrimSpace(auth["auth_id"])
			subAuthID := strings.TrimSpace(auth["sub_auth_id"])
			if authID == "" && subAuthID == "" {
				return nil, errors.New("cloudns requires auth_id or sub_auth_id")
			}
			return NewClient(authID, subAuthID, auth["auth_password"]), nil
		},
	})
}
