package gcloud

import (
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

func init() {
	providerreg.Register(providerreg.Descriptor{
		Name:       "gcloud",
		Short:      "Google Cloud DNS - 需 --project 和 --access-token",
		Capability: providerreg.CapabilityFull,
		Flags: []providerreg.Flag{
			{Name: "project", Usage: "GCP 项目 ID (必填)"},
			{Name: "access-token", Usage: "OAuth2 Access Token (必填，可用 gcloud auth print-access-token 获取)"},
		},
		New: func(auth map[string]string) (ddns.DNSProvider, error) {
			return NewClient(auth["project"], auth["access_token"]), nil
		},
	})
}
