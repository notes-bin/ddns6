package cli

// 运营商注册已下沉至 internal/providerreg + 各 providers/<name>/register.go。
// 本文件负责：空白导入 all、把 registry 挂到 Cobra、配置模式创建 Provider。
//
// 新增运营商步骤：
//  1. 在 internal/providers/<name>/ 实现 ddns.DNSProvider（包注释说明认证与 zone/apex）
//  2. 同包 register.go 中 providerreg.Register（声明 Capability：CapabilityFull 或 CapabilityUpdateOnly）
//  3. 在 internal/providers/all 追加空白 import
//  4. 运行 go generate ./internal/providerreg/... 同步 docs/providers.md 与 README 数量
//  5. 按需更新 docs/provider-candidates.md 与配置示例

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/notes-bin/ddns6/internal/config"
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/ipaddr"
	"github.com/notes-bin/ddns6/internal/providerreg"
	_ "github.com/notes-bin/ddns6/internal/providers/all" // 触发全部运营商自注册
)

// isUpdateOnlyProvider 判断运营商是否为 CapabilityUpdateOnly（由 registry Capability 派生）。
func isUpdateOnlyProvider(name string) bool {
	return providerreg.IsUpdateOnly(name)
}

// serviceRunner 启动 DDNS 服务；测试可替换，避免真实网络与长阻塞。
// 传入命令 context，使 ExecuteContext 的 SIGINT/SIGTERM 能取消启动期同步。
var serviceRunner = func(ctx context.Context, domains []*ddns.Domain, p ddns.DNSProvider, interval time.Duration, fetchers []ipaddr.IPv6Fetcher, iface, metricsAddr string) error {
	return ddns.RunServiceContext(ctx, domains, p, interval, fetchers, iface, metricsAddr)
}

// registerProviders 把 registry 中每家运营商注册为 run 的子命令。
func registerProviders() {
	for _, p := range providerreg.All() {
		cmd := &cobra.Command{
			Use:   p.Name,
			Short: p.Short,
			Long: fmt.Sprintf(`%s provider for DDNS6

使用方式:
  ddns6 run %s [flags]

参数:
%s
全局参数:
  --domain string       根域名（必填，如 example.com）
  --subdomain string    子域名，可多次指定（默认 "@"）
  --ttl int             DNS 记录 TTL，单位秒（默认 600）
  --interval duration   定时核对/轮询间隔（默认 5m；Linux 与 Netlink 并行）
  --interface string    监听的网络接口（仅 Linux Netlink 模式）
  --debug               开启调试日志

示例:
  ddns6 run %s --domain example.com --subdomain www %s
  ddns6 run %s --domain example.com --subdomain www --subdomain @ %s`,
				p.Name, p.Name,
				formatProviderFlags(p.Flags),
				p.Name, formatSampleFlags(p.Flags),
				p.Name, formatSampleFlags(p.Flags)),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := requireFlags(cmd, p.Flags); err != nil {
					return err
				}
				domains, task, err := runProviderFromCmd(cmd, p)
				if err != nil {
					return err
				}
				iface := getString(cmd, "interface")
				return serviceRunner(commandContext(cmd), domains, task, getDuration(cmd, "interval"), ddns.DefaultIPv6Fetchers(), iface, getString(cmd, "metrics-addr"))
			},
		}
		for _, f := range p.Flags {
			cmd.Flags().String(f.Name, "", f.Usage)
		}
		runCmd.AddCommand(cmd)
	}
}

// providerCmdHandler 是 records/clean 等 provider 子命令的业务回调。
type providerCmdHandler func(cmd *cobra.Command, domains []*ddns.Domain, p ddns.DNSProvider) error

// registerProviderSubCommands 复用 registry 的认证 flag，为 parent 挂载子命令。
func registerProviderSubCommands(parent *cobra.Command, commandName string, extraFlags func(cmd *cobra.Command), handler providerCmdHandler) {
	for _, p := range providerreg.All() {
		if p.Capability == providerreg.CapabilityUpdateOnly {
			registerRestrictedCommand(parent, commandName, p)
			continue
		}

		cmd := &cobra.Command{
			Use:   p.Name,
			Short: fmt.Sprintf("%s DNS records for %s", commandName, p.Name),
			Long: fmt.Sprintf(`%s DNS records using %s provider.

使用方式:
  ddns6 %s %s [flags]

参数:
%s
全局参数:
  --domain string       根域名（必填，如 example.com）
  --subdomain string    子域名，可多次指定（默认 "@"）
  --type string         DNS 记录类型（默认 "AAAA"）
  --debug               开启调试日志

示例:
  ddns6 %s %s --domain example.com --subdomain www %s`,
				commandName, p.Name,
				commandName, p.Name,
				formatProviderFlags(p.Flags),
				commandName, p.Name, formatSampleFlags(p.Flags),
			),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := requireFlags(cmd, p.Flags); err != nil {
					return err
				}
				domains, provider, err := runProviderFromCmd(cmd, p)
				if err != nil {
					return err
				}
				return handler(cmd, domains, provider)
			},
		}
		for _, f := range p.Flags {
			cmd.Flags().String(f.Name, "", f.Usage)
		}
		if extraFlags != nil {
			extraFlags(cmd)
		}
		parent.AddCommand(cmd)
	}
}

// registerRestrictedCommand 为 UpdateOnly 运营商挂 records/clean 占位命令。
func registerRestrictedCommand(parent *cobra.Command, commandName string, pd providerreg.Descriptor) {
	cmd := &cobra.Command{
		Use:   pd.Name,
		Short: fmt.Sprintf("%s - %s API 不记录/管理", pd.Name, pd.Short),
		RunE: func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("%s does not support '%s' via api - %s only provides update endpoints, use its web panel to manage records", pd.Name, commandName, pd.Name)
		},
	}
	parent.AddCommand(cmd)
}

// runProviderFromCmd 从命令行构造域名列表与 Provider。
func runProviderFromCmd(cmd *cobra.Command, pd providerreg.Descriptor) ([]*ddns.Domain, ddns.DNSProvider, error) {
	domains, err := createDomainConfigs(cmd)
	if err != nil {
		return nil, nil, err
	}
	auth := authFromFlags(cmd, pd.Flags)
	p, err := pd.New(auth)
	if err != nil {
		return nil, nil, err
	}
	return domains, p, nil
}

// authFromFlags 将 CLI flag 读入 snake_case auth map（值经 TrimSpace）。
func authFromFlags(cmd *cobra.Command, flags []providerreg.Flag) map[string]string {
	auth := make(map[string]string, len(flags))
	for _, f := range flags {
		v := strings.TrimSpace(getString(cmd, f.Name))
		if v != "" {
			auth[providerreg.AuthKey(f.Name)] = v
		}
	}
	return auth
}

// formatProviderFlags 把认证 flag 列表格式化为帮助里的「参数」段落。
// 必填在前、可选在后；可选项 usage 后缀标记「(可选)」。
func formatProviderFlags(flags []providerreg.Flag) string {
	var required, optional []providerreg.Flag
	for _, f := range flags {
		if f.IsOptional {
			optional = append(optional, f)
		} else {
			required = append(required, f)
		}
	}
	var b strings.Builder
	for _, f := range required {
		fmt.Fprintf(&b, "  --%-20s %s\n", f.Name, f.Usage)
	}
	for _, f := range optional {
		fmt.Fprintf(&b, "  --%-20s %s (可选)\n", f.Name, f.Usage)
	}
	return b.String()
}

// formatSampleFlags 生成帮助示例中的占位 flag 片段。
func formatSampleFlags(flags []providerreg.Flag) string {
	var b strings.Builder
	for _, f := range flags {
		fmt.Fprintf(&b, " --%s YOUR_%s", f.Name, f.Name)
	}
	return b.String()
}

// requireFlags 校验必填字符串 flag 均已提供非空值（与 RequireAuth 一样 TrimSpace）。
func requireFlags(cmd *cobra.Command, flags []providerreg.Flag) error {
	for _, f := range flags {
		if f.IsOptional {
			continue
		}
		v, err := cmd.Flags().GetString(f.Name)
		if err != nil {
			return fmt.Errorf("invalid --%s flag: %w", f.Name, err)
		}
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("--%s is required (use --help to see details)", f.Name)
		}
	}
	return nil
}

// --- 配置文件模式 ---

// helpArgRequested 判断位置参数是否为用户想看帮助（如 ddns6 init help / check help）。
func helpArgRequested(args []string) bool {
	return len(args) > 0 && args[0] == "help"
}

// argsAllowOptionalHelp 无业务参数的命令：允许 0 个参数，或单独一个 "help"。
func argsAllowOptionalHelp(cmd *cobra.Command, args []string) error {
	if helpArgRequested(args) {
		if len(args) != 1 {
			return fmt.Errorf("accepts at most one argument \"help\"")
		}
		return nil
	}
	return cobra.NoArgs(cmd, args)
}

// configModeExtraArgs 校验父命令（run/records/clean）在配置文件模式下的多余参数。
func configModeExtraArgs(args []string) (showHelp bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	if helpArgRequested(args) {
		return true, nil
	}
	return false, fmt.Errorf("unknown provider %q; run 'ddns6 list' to see available providers", args[0])
}

// runWithConfig 加载 ~/.ddns6/config.yaml，构造域名与 Provider，再交给 handler。
// records/clean 在创建 Provider 前拦截 CapabilityUpdateOnly（与 check 对齐）。
func runWithConfig(cmd *cobra.Command, commandName string, handler func(cmd *cobra.Command, cfg *config.Config, domains []*ddns.Domain, p ddns.DNSProvider) error) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("cannot load config: %w\n\nuse 'ddns6 init' to create a config file, or specify a provider: ddns6 %s <provider> --help", err, commandName)
	}

	if (commandName == "records" || commandName == "clean") && isUpdateOnlyProvider(cfg.Provider) {
		return fmt.Errorf("%s does not support '%s' via api - %s only provides update endpoints, use its web panel to manage records", cfg.Provider, commandName, cfg.Provider)
	}

	domainName := cfg.Domain
	subdomains := cfg.Subdomains
	ttl := cfg.EffectiveTTL()
	if cmd != nil {
		if cmd.Flags().Changed("domain") {
			if v, err := cmd.Flags().GetString("domain"); err == nil && strings.TrimSpace(v) != "" {
				domainName = v
			}
		}
		if cmd.Flags().Changed("subdomain") {
			if v, err := cmd.Flags().GetStringArray("subdomain"); err == nil && len(v) > 0 {
				subdomains = v
			}
		}
		if cmd.Flags().Changed("ttl") {
			if v, err := cmd.Flags().GetInt("ttl"); err == nil {
				ttl = v
			}
		}
	}
	domains := buildDomains(domainName, subdomains, ttl)
	if len(domains) == 0 || domains[0].Domain == "" {
		return fmt.Errorf("domain is empty after normalization")
	}
	p, err := createProviderFromConfig(cfg)
	if err != nil {
		return err
	}

	return handler(cmd, cfg, domains, p)
}

// runServiceFromConfigHandler 合并配置与命令行（命令行优先）后启动 DDNS 服务。
func runServiceFromConfigHandler(cmd *cobra.Command, cfg *config.Config, domains []*ddns.Domain, p ddns.DNSProvider) error {
	interval, err := cfg.ParseInterval()
	if err != nil {
		return err
	}
	if cmd != nil && cmd.Flags().Changed("interval") {
		if v, err := cmd.Flags().GetDuration("interval"); err == nil {
			interval = v
		}
	}

	iface := cfg.Interface
	if cmd != nil && cmd.Flags().Changed("interface") {
		if v, err := cmd.Flags().GetString("interface"); err == nil {
			iface = v
		}
	}

	metricsAddr := cfg.MetricsAddr
	if cmd != nil && cmd.Flags().Changed("metrics-addr") {
		if v, err := cmd.Flags().GetString("metrics-addr"); err == nil {
			metricsAddr = v
		}
	} else if metricsAddr == "" && cmd != nil {
		metricsAddr = getString(cmd, "metrics-addr")
	}

	return serviceRunner(commandContext(cmd), domains, p, interval, ddns.DefaultIPv6Fetchers(), iface, metricsAddr)
}

// createProviderFromConfig 按 cfg.Provider 在 registry 中查找并构造。
func createProviderFromConfig(cfg *config.Config) (ddns.DNSProvider, error) {
	return providerreg.NewFromAuth(cfg.Provider, cfg.Auth)
}

// --- flag / 域名辅助 ---

// commandContext 返回命令关联的 context；未经 ExecuteContext 设置时回退到 Background。
func commandContext(cmd *cobra.Command) context.Context {
	if cmd != nil {
		if ctx := cmd.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// getString 读取可选字符串 flag；未注册或出错时返回空串。
func getString(cmd *cobra.Command, name string) string {
	v, err := cmd.Flags().GetString(name)
	if err != nil {
		return ""
	}
	return v
}

// getDuration 读取可选 duration flag；未注册时回退为 5 分钟。
func getDuration(cmd *cobra.Command, name string) time.Duration {
	v, err := cmd.Flags().GetDuration(name)
	if err != nil {
		return 5 * time.Minute
	}
	return v
}

// createDomainConfigs 从 --domain / --subdomain / --ttl 构造 Domain 列表。
func createDomainConfigs(cmd *cobra.Command) ([]*ddns.Domain, error) {
	domainName, err := cmd.Flags().GetString("domain")
	if err != nil {
		return nil, fmt.Errorf("invalid --domain flag: %w", err)
	}
	if strings.TrimSpace(domainName) == "" {
		return nil, fmt.Errorf("--domain is required (e.g. --domain example.com)")
	}

	subdomains, err := cmd.Flags().GetStringArray("subdomain")
	if err != nil {
		return nil, fmt.Errorf("invalid --subdomain flag: %w", err)
	}
	if len(subdomains) == 0 {
		subdomains = []string{"@"}
	}

	ttl, err := cmd.Flags().GetInt("ttl")
	if err != nil {
		return nil, fmt.Errorf("invalid --ttl flag: %w", err)
	}

	domains := buildDomains(domainName, subdomains, ttl)
	if len(domains) == 0 || domains[0].Domain == "" {
		return nil, fmt.Errorf("--domain is required (e.g. --domain example.com)")
	}
	return domains, nil
}

// buildDomains 为每个子域名生成 Type=AAAA 的 Domain。
// 域名按 DNS 惯例规范为小写、去尾点，避免与 API 返回名大小写不一致导致漏匹配。
func buildDomains(domain string, subdomains []string, ttl int) []*ddns.Domain {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	seen := make(map[string]struct{}, len(subdomains))
	out := make([]*ddns.Domain, 0, len(subdomains))
	for _, sd := range subdomains {
		sd = strings.ToLower(strings.TrimSpace(sd))
		if sd == "" {
			sd = "@"
		}
		if _, ok := seen[sd]; ok {
			continue
		}
		seen[sd] = struct{}{}
		out = append(out, &ddns.Domain{Type: "AAAA", Domain: domain, SubDomain: sd, TTL: ttl})
	}
	return out
}
