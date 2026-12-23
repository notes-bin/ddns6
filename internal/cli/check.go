package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/notes-bin/ddns6/internal/config"
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/metrics"
	"github.com/notes-bin/ddns6/internal/providerreg"
)

// checkCmd 校验配置/认证并探测 DNS API 连通性（通过查询 AAAA）。
var checkCmd = &cobra.Command{

	Use:   "check [provider]",
	Short: "验证配置和 API 连通性",
	Long: `验证 DDNS6 配置和 DNS 服务商 API 连通性。

不指定 provider 时，从 ~/.ddns6/config.yaml 读取配置。
指定 provider 则使用命令行参数直接验证。

检查项:
  1. 配置文件解析（如适用）
  2. Provider 名称是否有效
  3. 认证参数是否完整
  4. API 连通性测试（查询域名下的 AAAA 记录）

示例:
  # 验证配置文件
  ddns6 check

  # 验证命令行参数
  ddns6 check tencent --domain example.com --secret-id xxx --secret-key yyy

  # 调试模式（显示详细 API 响应）
  ddns6 check --debug tencent --domain example.com --secret-id xxx --secret-key yyy`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if helpArgRequested(args) {
			return cmd.Help()
		}

		if len(args) > 0 {
			provider := args[0]

			fmt.Printf("Checking provider: %s\n\n", provider)

			desc, ok := providerreg.Lookup(provider)
			if !ok {
				fmt.Printf("Unknown provider: %s\n", provider)
				fmt.Println("Available providers: run 'ddns6 list' to see the full list")
				return fmt.Errorf("unknown provider: %s", provider)
			}
			fmt.Printf("Provider '%s' is valid\n", provider)

			if desc.Capability == providerreg.CapabilityUpdateOnly {
				fmt.Printf("\nProvider '%s' does not support connectivity check via GetRecords\n", provider)
				fmt.Println("(update-only API; use 'ddns6 run' to verify updates, or the provider web panel)")
				return fmt.Errorf("%s does not support 'check' via api - %s only provides update endpoints", provider, provider)
			}

			fmt.Println("\n--- Auth Check ---")
			missingAuth := false
			for _, f := range desc.Flags {
				v := strings.TrimSpace(getString(cmd, f.Name))
				if v == "" {
					fmt.Printf("--%s is missing\n", f.Name)
					if !f.IsOptional {
						missingAuth = true
					}
				} else {
					fmt.Printf("--%s is set\n", f.Name)
				}
			}

			domain := strings.TrimSpace(getString(cmd, "domain"))
			if domain == "" {
				fmt.Println("--domain is missing")
				return fmt.Errorf("--domain is required")
			}
			fmt.Printf("--domain is set to %s\n", domain)

			if missingAuth {
				return fmt.Errorf("required auth flags are missing")
			}
			if err := validateCheckMetricsAddr(cmd, ""); err != nil {
				return err
			}

			fmt.Println("\n--- API Connectivity Test ---")
			domains, providerClient, err := runProviderFromCmd(cmd, desc)
			if err != nil {
				return fmt.Errorf("failed to create provider: %w", err)
			}

			ctx, cancel := context.WithTimeout(commandContext(cmd), 15*time.Second)
			defer cancel()

			records, err := ddns.CollectMatchingRecords(ctx, providerClient, domains, "AAAA", false)
			if err != nil {
				return fmt.Errorf("API test failed: %w", err)
			}

			fmt.Printf("API connection successful (found %d AAAA records)\n", len(records))
			return nil
		}

		cfg, err := config.Load()
		if err != nil {
			return fmt.Errorf("config load failed: %w", err)
		}
		fmt.Printf("Config loaded successfully\n\n")

		return checkFromConfig(commandContext(cmd), cmd, cfg)
	},
}

// checkFromConfig 校验配置字段后创建 Provider，并以查询 AAAA 探测 API。
// cmd 非空时，Changed 的 --domain/--subdomain/--ttl 覆盖配置（与 runWithConfig 一致）。
func checkFromConfig(ctx context.Context, cmd *cobra.Command, cfg *config.Config) error {
	fmt.Println("--- Config Validation ---")
	if cfg.Provider != "" {
		fmt.Printf("provider: %s\n", cfg.Provider)
	} else {
		fmt.Println("provider: empty")
		return fmt.Errorf("provider is empty")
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
	domainName = strings.TrimSpace(domainName)
	if domainName != "" {
		fmt.Printf("domain: %s\n", domainName)
	} else {
		fmt.Println("domain: empty")
		return fmt.Errorf("domain is empty")
	}
	if len(subdomains) > 0 {
		fmt.Printf("subdomains: %v\n", subdomains)
	} else {
		fmt.Println("subdomains: none (will default to @)")
	}
	if len(cfg.Auth) > 0 {
		fmt.Printf("auth: %d field(s) configured\n", len(cfg.Auth))
		for k := range cfg.Auth {
			fmt.Printf("- %s: ***\n", k)
		}
	} else {
		fmt.Println("auth: empty")
		return fmt.Errorf("auth is empty")
	}
	interval, err := cfg.ParseInterval()
	if err != nil {
		fmt.Printf("interval: invalid (%v)\n", err)
		return fmt.Errorf("invalid interval: %w", err)
	}
	fmt.Printf("interval: %s\n", interval)
	fmt.Printf("interface: %s\n", cfg.Interface)
	fmt.Printf("ttl: %d\n", ttl)
	if err := validateCheckMetricsAddr(cmd, cfg.MetricsAddr); err != nil {
		fmt.Printf("metrics_addr: invalid (%v)\n", err)
		return err
	}

	desc, ok := providerreg.Lookup(cfg.Provider)
	if !ok {
		fmt.Printf("Unknown provider '%s' in config\n", cfg.Provider)
		fmt.Println("Available providers: run 'ddns6 list' to see the full list")
		return fmt.Errorf("unknown provider: %s", cfg.Provider)
	}
	fmt.Printf("Provider '%s' is valid\n", cfg.Provider)

	if desc.Capability == providerreg.CapabilityUpdateOnly {
		fmt.Printf("\nProvider '%s' does not support connectivity check via GetRecords\n", cfg.Provider)
		fmt.Println("(update-only API; use 'ddns6 run' to verify updates, or the provider web panel)")
		return fmt.Errorf("%s does not support 'check' via api - %s only provides update endpoints", cfg.Provider, cfg.Provider)
	}

	fmt.Println("\n--- API Connectivity Test ---")
	providerClient, err := createProviderFromConfig(cfg)
	if err != nil {
		return fmt.Errorf("failed to create provider: %w", err)
	}

	domains := buildDomains(domainName, subdomains, ttl)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	records, err := ddns.CollectMatchingRecords(ctx, providerClient, domains, "AAAA", false)
	if err != nil {
		return fmt.Errorf("API test failed: %w", err)
	}

	fmt.Printf("API connection successful (found %d AAAA records)\n", len(records))
	return nil
}

// validateCheckMetricsAddr 在 check 阶段复用 run 的 loopback 校验；地址为空表示未启用。
func validateCheckMetricsAddr(cmd *cobra.Command, cfgAddr string) error {
	metricsAddr := strings.TrimSpace(cfgAddr)
	if cmd != nil && cmd.Flags().Changed("metrics-addr") {
		if v, err := cmd.Flags().GetString("metrics-addr"); err == nil {
			metricsAddr = strings.TrimSpace(v)
		}
	} else if metricsAddr == "" && cmd != nil {
		metricsAddr = strings.TrimSpace(getString(cmd, "metrics-addr"))
	}
	if metricsAddr == "" {
		return nil
	}
	if err := metrics.ValidateListenAddr(metricsAddr); err != nil {
		return fmt.Errorf("invalid metrics addr: %w", err)
	}
	return nil
}
