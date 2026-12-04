package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/notes-bin/ddns6/internal/providerreg"
)

// listCmd 列出内置全部可用 DNS 运营商（不读配置、不访问网络）。
var listCmd = &cobra.Command{

	Use:   "list",
	Args:  argsAllowOptionalHelp,
	Short: "列出可用的 DNS 运营商",
	Long: `列出 ddns6 当前支持的全部 DNS 运营商。

输出包含 CLI 名称、是否支持 records/clean，以及简要说明。
数据来自内置注册表，无需配置文件或网络。

示例:
  ddns6 list
  ddns6 list help`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if helpArgRequested(args) {
			return cmd.Help()
		}
		fmt.Print(formatProviderList(providerreg.All()))
		return nil
	},
}

// formatProviderList 按注册顺序把运营商格式化为表格文本。
func formatProviderList(providers []providerreg.Descriptor) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tRECORDS/CLEAN\tDESCRIPTION")
	for _, p := range providers {
		rc := "yes"
		if p.Capability == providerreg.CapabilityUpdateOnly {
			rc = "no"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, rc, p.Short)
	}
	_ = w.Flush()
	fmt.Fprintf(&b, "\nTotal: %d providers\n", len(providers))
	return b.String()
}
