package aws

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "aws",
		Short:      "AWS Route 53 - 需 --access-key-id 和 --secret-access-key",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "access-key-id", Usage: "AWS Access Key ID (必填)"},
			{Name: "secret-access-key", Usage: "AWS Secret Access Key (必填)"},
			{Name: "session-token", Usage: "AWS Session Token（可选，IAM Role/STS）", IsOptional: true},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			opts := []Option{}
			if tok := auth["session_token"]; tok != "" {
				opts = append(opts, WithSessionToken(tok))
			}
			return NewClient(auth["access_key_id"], auth["secret_access_key"], opts...), nil
		},
	})
}
