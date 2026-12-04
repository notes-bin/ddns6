package dpi

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "dpi",
		Short:      "DNSPod.com 国际版 - 需 --login-token (ID,Key)",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "login-token", Usage: "DNSPod 国际版 Login Token，格式 ID,Key (必填)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["login_token"]), nil
		},
	})
}
