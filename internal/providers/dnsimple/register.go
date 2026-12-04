package dnsimple

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "dnsimple",
		Short:      "DNSimple - 需 --oauth-token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "oauth-token", Usage: "DNSimple OAuth Token (必填)"},
			{Name: "account-id", Usage: "DNSimple Account ID (可选，仅当 token 可访问多个账户时需要)", IsOptional: true},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			opts := []Option{}
			if aid := auth["account_id"]; aid != "" {
				opts = append(opts, WithAccountID(aid))
			}
			return NewClient(auth["oauth_token"], opts...), nil
		},
	})
}
