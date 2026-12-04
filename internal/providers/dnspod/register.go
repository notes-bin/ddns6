package dnspod

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "dnspod",
		Short:      "DNSPod (legacy API) - 需 --login-token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "login-token", Usage: "DNSPod Login Token (必填，格式: ID,Token)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["login_token"]), nil
		},
	})
}
