package cli

// 本文件集中定义并注册全部 DNS 运营商工厂（与 len(providerFactories) / ddns6 list 一致），
// 供 run / records / clean / init / check 复用。
//
// 新增运营商步骤：
//  1. 在 internal/providers/<name>/ 实现 ddns.DNSProvider（包注释说明认证与 zone/apex 约定）
//  2. 在 providerFactories 追加一条（flags、run、fromConfig）
//  3. 若 API 仅支持更新、不支持查询/删除，设置 noListClean
//  4. 同步 docs/providers.md、README.md、docker-compose.yml、.env.example（数量与对照表）

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/notes-bin/ddns6/internal/config"
	"github.com/notes-bin/ddns6/internal/ddns"
	"github.com/notes-bin/ddns6/internal/providers/alicloud"
	"github.com/notes-bin/ddns6/internal/providers/aws"
	"github.com/notes-bin/ddns6/internal/providers/azure"
	"github.com/notes-bin/ddns6/internal/providers/baiducloud"
	"github.com/notes-bin/ddns6/internal/providers/bunny"
	"github.com/notes-bin/ddns6/internal/providers/cloudflare"
	"github.com/notes-bin/ddns6/internal/providers/desec"
	"github.com/notes-bin/ddns6/internal/providers/digitalocean"
	"github.com/notes-bin/ddns6/internal/providers/dnsexit"
	"github.com/notes-bin/ddns6/internal/providers/dnsimple"
	"github.com/notes-bin/ddns6/internal/providers/dnspod"
	"github.com/notes-bin/ddns6/internal/providers/dpi"
	"github.com/notes-bin/ddns6/internal/providers/duckdns"
	"github.com/notes-bin/ddns6/internal/providers/dynv6"
	"github.com/notes-bin/ddns6/internal/providers/exoscale"
	"github.com/notes-bin/ddns6/internal/providers/gandi"
	"github.com/notes-bin/ddns6/internal/providers/gcloud"
	"github.com/notes-bin/ddns6/internal/providers/godaddy"
	"github.com/notes-bin/ddns6/internal/providers/he"
	"github.com/notes-bin/ddns6/internal/providers/hetzner"
	"github.com/notes-bin/ddns6/internal/providers/huaweicloud"
	"github.com/notes-bin/ddns6/internal/providers/infomaniak"
	"github.com/notes-bin/ddns6/internal/providers/ionos"
	"github.com/notes-bin/ddns6/internal/providers/linode"
	"github.com/notes-bin/ddns6/internal/providers/namecheap"
	"github.com/notes-bin/ddns6/internal/providers/namesilo"
	"github.com/notes-bin/ddns6/internal/providers/netlify"
	"github.com/notes-bin/ddns6/internal/providers/noip"
	"github.com/notes-bin/ddns6/internal/providers/porkbun"
	"github.com/notes-bin/ddns6/internal/providers/scaleway"
	"github.com/notes-bin/ddns6/internal/providers/tencent"
	"github.com/notes-bin/ddns6/internal/providers/vercel"
	"github.com/notes-bin/ddns6/internal/providers/vultr"
)

// providerFlag 描述单个运营商认证/选项 flag 的名称与帮助文案。
type providerFlag struct {
	name     string
	usage    string
	optional bool // true 时 requireFlags 不强制非空（如 sign-version、session-token）
}

// providerFactory 定义一家 DNS 运营商的 CLI 与配置文件两条创建路径。
//
// run 从命令行 flag 构造域名列表与 Provider；fromConfig 从 config.Config 构造。
// noListClean 为 true 时，records/clean 仅挂占位命令（API 无查询/删除能力）。
type providerFactory struct {
	name        string
	short       string
	flags       []providerFlag
	noListClean bool // 无完整列表 API 时为 true（duckdns/he/noip/dnsexit）
	run         func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error)
	fromConfig  func(cfg *config.Config) (ddns.DNSProvider, error)
}

// runWithClient 先 createDomainConfigs，再构造 Provider。
func runWithClient(cmd *cobra.Command, newClient func() ddns.DNSProvider) ([]*ddns.Domain, ddns.DNSProvider, error) {
	domains, err := createDomainConfigs(cmd)
	if err != nil {
		return nil, nil, err
	}
	return domains, newClient(), nil
}

// isUpdateOnlyProvider 判断运营商 API 是否仅支持更新（无 records/clean）。
// 以 providerFactories.noListClean 为单一真相，避免与独立 map 双维护。
func isUpdateOnlyProvider(name string) bool {
	for _, p := range providerFactories {
		if p.name == name {
			return p.noListClean
		}
	}
	return false
}

// serviceRunner 启动 DDNS 服务；测试可替换，避免真实网络与长阻塞。
var serviceRunner = ddns.RunService

// providerFactories 是全部运营商的工厂表；数量以 len(providerFactories) / ddns6 list 为准。
var providerFactories = []providerFactory{
	{
		name: "tencent", short: "Tencent Cloud DNS (DNSPod API v3) - 需 --secret-id 和 --secret-key",
		flags: []providerFlag{
			{name: "secret-id", usage: "Tencent Cloud SecretID (必填，从 https://console.cloud.tencent.com/cam 获取)"},
			{name: "secret-key", usage: "Tencent Cloud SecretKey (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return tencent.NewClient(getString(cmd, "secret-id"), getString(cmd, "secret-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return tencent.NewClient(cfg.Auth["secret_id"], cfg.Auth["secret_key"]), nil
		},
	},
	{
		name: "cloudflare", short: "Cloudflare DNS - 需 --api-token",
		flags: []providerFlag{
			{name: "api-token", usage: "Cloudflare API Token (必填，需具有 DNS:Edit 权限)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return cloudflare.NewClient(cloudflare.WithAPIToken(getString(cmd, "api-token")))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return cloudflare.NewClient(cloudflare.WithAPIToken(cfg.Auth["api_token"])), nil
		},
	},
	{
		name: "alicloud", short: "Alibaba Cloud DNS - 需 --access-key-id 和 --access-key-secret",
		flags: []providerFlag{
			{name: "access-key-id", usage: "Alibaba Cloud Access Key ID (必填，从 RAM 用户获取)"},
			{name: "access-key-secret", usage: "Alibaba Cloud Access Key Secret (必填)"},
			{name: "sign-version", usage: "签名版本：v3（默认，ACS3-HMAC-SHA256）或 v1（HMAC-SHA1）", optional: true},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				opts := []alicloud.Option{}
				if sv := getString(cmd, "sign-version"); sv != "" {
					opts = append(opts, alicloud.WithSignVersion(sv))
				}
				return alicloud.NewClient(getString(cmd, "access-key-id"), getString(cmd, "access-key-secret"), opts...)
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			opts := []alicloud.Option{}
			if sv, ok := cfg.Auth["sign_version"]; ok && sv != "" {
				opts = append(opts, alicloud.WithSignVersion(sv))
			}
			return alicloud.NewClient(cfg.Auth["access_key_id"], cfg.Auth["access_key_secret"], opts...), nil
		},
	},
	{
		name: "godaddy", short: "GoDaddy DNS - 需 --api-key 和 --api-secret",
		flags: []providerFlag{
			{name: "api-key", usage: "GoDaddy API Key (必填，从 GoDaddy Developer Portal 获取)"},
			{name: "api-secret", usage: "GoDaddy API Secret (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return godaddy.NewClient(getString(cmd, "api-key"), getString(cmd, "api-secret"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return godaddy.NewClient(cfg.Auth["api_key"], cfg.Auth["api_secret"]), nil
		},
	},
	{
		name: "huaweicloud", short: "Huawei Cloud DNS - 需 --access-key 和 --secret-key",
		flags: []providerFlag{
			{name: "access-key", usage: "Huawei Cloud Access Key (必填，从 IAM 用户获取)"},
			{name: "secret-key", usage: "Huawei Cloud Secret Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return huaweicloud.NewClient(getString(cmd, "access-key"), getString(cmd, "secret-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return huaweicloud.NewClient(cfg.Auth["access_key"], cfg.Auth["secret_key"]), nil
		},
	},
	{
		name: "duckdns", short: "DuckDNS (free DDNS) - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "DuckDNS API Token (必填)"},
		},
		noListClean: true,
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return duckdns.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return duckdns.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "noip", short: "No-IP (classic DDNS) - 需 --username 和 --password",
		flags: []providerFlag{
			{name: "username", usage: "No-IP Username (必填)"},
			{name: "password", usage: "No-IP Password (必填)"},
		},
		noListClean: true,
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return noip.NewClient(getString(cmd, "username"), getString(cmd, "password"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return noip.NewClient(cfg.Auth["username"], cfg.Auth["password"]), nil
		},
	},
	{
		name: "he", short: "Hurricane Electric DNS (free DNS hosting) - 需 --password",
		flags: []providerFlag{
			{name: "password", usage: "HE DNS DDNS Key (必填，从 dns.he.net 获取)"},
		},
		noListClean: true,
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return he.NewClient(getString(cmd, "password"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return he.NewClient(cfg.Auth["password"]), nil
		},
	},
	{
		name: "dynv6", short: "Dynv6 (free IPv6 DDNS) - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Dynv6 API Token (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return dynv6.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return dynv6.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "porkbun", short: "Porkbun DNS API - 需 --api-key 和 --api-secret",
		flags: []providerFlag{
			{name: "api-key", usage: "Porkbun API Key (必填)"},
			{name: "api-secret", usage: "Porkbun Secret API Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return porkbun.NewClient(getString(cmd, "api-key"), getString(cmd, "api-secret"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return porkbun.NewClient(cfg.Auth["api_key"], cfg.Auth["api_secret"]), nil
		},
	},
	{
		name: "digitalocean", short: "DigitalOcean DNS API - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "DigitalOcean API Token (必填，需具有 write 权限)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return digitalocean.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return digitalocean.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "baiducloud", short: "Baidu Cloud DNS - 需 --access-key 和 --secret-key",
		flags: []providerFlag{
			{name: "access-key", usage: "Baidu Cloud Access Key (必填)"},
			{name: "secret-key", usage: "Baidu Cloud Secret Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return baiducloud.NewClient(getString(cmd, "access-key"), getString(cmd, "secret-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return baiducloud.NewClient(cfg.Auth["access_key"], cfg.Auth["secret_key"]), nil
		},
	},
	{
		name: "dnspod", short: "DNSPod (legacy API) - 需 --login-token",
		flags: []providerFlag{
			{name: "login-token", usage: "DNSPod Login Token (必填，格式: ID,Token)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return dnspod.NewClient(getString(cmd, "login-token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return dnspod.NewClient(cfg.Auth["login_token"]), nil
		},
	},
	{
		name: "desec", short: "deSEC.io DNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "deSEC API Token (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return desec.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return desec.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "linode", short: "Linode (Akamai) DNS API v4 - 需 --api-key",
		flags: []providerFlag{
			{name: "api-key", usage: "Linode Personal Access Token (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return linode.NewClient(getString(cmd, "api-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return linode.NewClient(cfg.Auth["api_key"]), nil
		},
	},
	{
		name: "namesilo", short: "NameSilo DNS - 需 --api-key",
		flags: []providerFlag{
			{name: "api-key", usage: "NameSilo API Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return namesilo.NewClient(getString(cmd, "api-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return namesilo.NewClient(cfg.Auth["api_key"]), nil
		},
	},
	{
		name: "ionos", short: "IONOS DNS - 需 --prefix 和 --secret",
		flags: []providerFlag{
			{name: "prefix", usage: "IONOS API Key Prefix (必填)"},
			{name: "secret", usage: "IONOS API Key Secret (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return ionos.NewClient(getString(cmd, "prefix"), getString(cmd, "secret"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return ionos.NewClient(cfg.Auth["prefix"], cfg.Auth["secret"]), nil
		},
	},
	{
		name: "hetzner", short: "Hetzner Cloud DNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Hetzner Cloud API Token (必填，需 DNS 权限)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return hetzner.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return hetzner.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "aws", short: "AWS Route 53 - 需 --access-key-id 和 --secret-access-key",
		flags: []providerFlag{
			{name: "access-key-id", usage: "AWS Access Key ID (必填)"},
			{name: "secret-access-key", usage: "AWS Secret Access Key (必填)"},
			{name: "session-token", usage: "AWS Session Token（可选，IAM Role/STS）", optional: true},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				opts := []aws.Option{}
				if tok := getString(cmd, "session-token"); tok != "" {
					opts = append(opts, aws.WithSessionToken(tok))
				}
				return aws.NewClient(getString(cmd, "access-key-id"), getString(cmd, "secret-access-key"), opts...)
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			opts := []aws.Option{}
			if tok := cfg.Auth["session_token"]; tok != "" {
				opts = append(opts, aws.WithSessionToken(tok))
			}
			return aws.NewClient(cfg.Auth["access_key_id"], cfg.Auth["secret_access_key"], opts...), nil
		},
	},
	{
		name: "gcloud", short: "Google Cloud DNS - 需 --project 和 --access-token",
		flags: []providerFlag{
			{name: "project", usage: "GCP 项目 ID (必填)"},
			{name: "access-token", usage: "OAuth2 Access Token (必填，可用 gcloud auth print-access-token 获取)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return gcloud.NewClient(getString(cmd, "project"), getString(cmd, "access-token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return gcloud.NewClient(cfg.Auth["project"], cfg.Auth["access_token"]), nil
		},
	},
	{
		name: "azure", short: "Azure DNS - 需 --subscription-id、--tenant-id、--client-id、--client-secret",
		flags: []providerFlag{
			{name: "subscription-id", usage: "Azure Subscription ID (必填)"},
			{name: "tenant-id", usage: "Azure Tenant ID (必填)"},
			{name: "client-id", usage: "Azure App/Client ID (必填)"},
			{name: "client-secret", usage: "Azure Client Secret (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return azure.NewClient(
					getString(cmd, "subscription-id"),
					getString(cmd, "tenant-id"),
					getString(cmd, "client-id"),
					getString(cmd, "client-secret"),
				)
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return azure.NewClient(
				cfg.Auth["subscription_id"],
				cfg.Auth["tenant_id"],
				cfg.Auth["client_id"],
				cfg.Auth["client_secret"],
			), nil
		},
	},
	{
		name: "namecheap", short: "Namecheap DNS - 需 --api-key、--username、--client-ip",
		flags: []providerFlag{
			{name: "api-key", usage: "Namecheap API Key (必填)"},
			{name: "username", usage: "Namecheap Username (必填)"},
			{name: "client-ip", usage: "Namecheap API 白名单 IP (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return namecheap.NewClient(
					getString(cmd, "api-key"),
					getString(cmd, "username"),
					getString(cmd, "client-ip"),
				)
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return namecheap.NewClient(cfg.Auth["api_key"], cfg.Auth["username"], cfg.Auth["client_ip"]), nil
		},
	},
	{
		name: "dpi", short: "DNSPod.com 国际版 - 需 --login-token (ID,Key)",
		flags: []providerFlag{
			{name: "login-token", usage: "DNSPod 国际版 Login Token，格式 ID,Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return dpi.NewClient(getString(cmd, "login-token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return dpi.NewClient(cfg.Auth["login_token"]), nil
		},
	},
	{
		name: "dnsexit", short: "DNSExit - 需 --api-key",
		flags: []providerFlag{
			{name: "api-key", usage: "DNSExit API Key (必填)"},
		},
		noListClean: true, // API 无查询列表，仅 add/update/delete
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return dnsexit.NewClient(getString(cmd, "api-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return dnsexit.NewClient(cfg.Auth["api_key"]), nil
		},
	},
	{
		name: "dnsimple", short: "DNSimple - 需 --oauth-token",
		flags: []providerFlag{
			{name: "oauth-token", usage: "DNSimple OAuth Token (必填)"},
			{name: "account-id", usage: "DNSimple Account ID (可选，仅当 token 可访问多个账户时需要)", optional: true},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				opts := []dnsimple.Option{}
				if aid := getString(cmd, "account-id"); aid != "" {
					opts = append(opts, dnsimple.WithAccountID(aid))
				}
				return dnsimple.NewClient(getString(cmd, "oauth-token"), opts...)
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			opts := []dnsimple.Option{}
			if aid, ok := cfg.Auth["account_id"]; ok && aid != "" {
				opts = append(opts, dnsimple.WithAccountID(aid))
			}
			return dnsimple.NewClient(cfg.Auth["oauth_token"], opts...), nil
		},
	},
	{
		name: "exoscale", short: "Exoscale - 需 --api-key 和 --secret-key",
		flags: []providerFlag{
			{name: "api-key", usage: "Exoscale API Key (必填)"},
			{name: "secret-key", usage: "Exoscale Secret Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return exoscale.NewClient(getString(cmd, "api-key"), getString(cmd, "secret-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return exoscale.NewClient(cfg.Auth["api_key"], cfg.Auth["secret_key"]), nil
		},
	},
	{
		name: "vercel", short: "Vercel - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Vercel API Token (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return vercel.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return vercel.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "vultr", short: "Vultr - 需 --api-key",
		flags: []providerFlag{
			{name: "api-key", usage: "Vultr API Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return vultr.NewClient(getString(cmd, "api-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return vultr.NewClient(cfg.Auth["api_key"]), nil
		},
	},
	{
		name: "gandi", short: "Gandi LiveDNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Gandi Personal Access Token (必填，Bearer)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return gandi.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return gandi.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "scaleway", short: "Scaleway Domain DNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Scaleway API Token (必填，X-Auth-Token)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return scaleway.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return scaleway.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "bunny", short: "Bunny.net DNS - 需 --api-key",
		flags: []providerFlag{
			{name: "api-key", usage: "Bunny.net API Access Key (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return bunny.NewClient(getString(cmd, "api-key"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return bunny.NewClient(cfg.Auth["api_key"]), nil
		},
	},
	{
		name: "netlify", short: "Netlify DNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Netlify Personal Access Token (必填)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return netlify.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return netlify.NewClient(cfg.Auth["token"]), nil
		},
	},
	{
		name: "infomaniak", short: "Infomaniak DNS - 需 --token",
		flags: []providerFlag{
			{name: "token", usage: "Infomaniak API Token (必填，需 domain:read / dns:read / dns:write)"},
		},
		run: func(cmd *cobra.Command) ([]*ddns.Domain, ddns.DNSProvider, error) {
			return runWithClient(cmd, func() ddns.DNSProvider {
				return infomaniak.NewClient(getString(cmd, "token"))
			})
		},
		fromConfig: func(cfg *config.Config) (ddns.DNSProvider, error) {
			return infomaniak.NewClient(cfg.Auth["token"]), nil
		},
	},
}

// registerProviders 把 providerFactories 中每家运营商注册为 run 的子命令。
func registerProviders() {

	for i := range providerFactories {
		p := &providerFactories[i]
		cmd := &cobra.Command{
			Use:   p.name,
			Short: p.short,
			Long: fmt.Sprintf(`%s provider for DDNS6

使用方式:
  ddns6 run %s [flags]

必填参数:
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
				p.name, p.name,
				formatProviderFlags(p.flags),
				p.name, formatSampleFlags(p.flags),
				p.name, formatSampleFlags(p.flags)),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := requireFlags(cmd, p.flags); err != nil {
					return err
				}
				domains, task, err := p.run(cmd)
				if err != nil {
					return err
				}
				iface := getString(cmd, "interface")
				return serviceRunner(domains, task, getDuration(cmd, "interval"), ddns.DefaultIPv6Fetchers(), iface, getString(cmd, "metrics-addr"))
			},
		}
		for _, f := range p.flags {
			cmd.Flags().String(f.name, "", f.usage)
		}
		runCmd.AddCommand(cmd)
	}
}

// providerCmdHandler 是 records/clean 等 provider 子命令的业务回调。
type providerCmdHandler func(cmd *cobra.Command, domains []*ddns.Domain, p ddns.DNSProvider) error

// registerProviderSubCommands 复用工厂表的认证 flag 与 run，为 parent 挂载子命令。
//
// commandName 写入帮助与受限 API 错误文案；extraFlags 可为 nil；handler 执行实际业务。
func registerProviderSubCommands(parent *cobra.Command, commandName string, extraFlags func(cmd *cobra.Command), handler providerCmdHandler) {
	for i := range providerFactories {
		pd := &providerFactories[i]

		if pd.noListClean {
			registerRestrictedCommand(parent, commandName, pd)
			continue
		}

		cmd := &cobra.Command{
			Use:   pd.name,
			Short: fmt.Sprintf("%s DNS records for %s", commandName, pd.name),
			Long: fmt.Sprintf(`%s DNS records using %s provider.

使用方式:
  ddns6 %s %s [flags]

必填参数:
%s
全局参数:
  --domain string       根域名（必填，如 example.com）
  --subdomain string    子域名，可多次指定（默认 "@"）
  --type string         DNS 记录类型（默认 "AAAA"）
  --debug               开启调试日志

示例:
  ddns6 %s %s --domain example.com --subdomain www %s`,
				commandName, pd.name,
				commandName, pd.name,
				formatProviderFlags(pd.flags),
				commandName, pd.name, formatSampleFlags(pd.flags),
			),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := requireFlags(cmd, pd.flags); err != nil {
					return err
				}
				domains, provider, err := pd.run(cmd)
				if err != nil {
					return err
				}
				return handler(cmd, domains, provider)
			},
		}
		for _, f := range pd.flags {
			cmd.Flags().String(f.name, "", f.usage)
		}
		if extraFlags != nil {
			extraFlags(cmd)
		}
		parent.AddCommand(cmd)
	}
}

// registerRestrictedCommand 为仅支持更新的运营商挂 records/clean 占位命令，运行时返回明确错误。
func registerRestrictedCommand(parent *cobra.Command, commandName string, pd *providerFactory) {

	cmd := &cobra.Command{
		Use:   pd.name,
		Short: fmt.Sprintf("%s - %s API 不记录/管理", pd.name, pd.short),
		RunE: func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("%s does not support '%s' via api - %s only provides update endpoints, use its web panel to manage records", pd.name, commandName, pd.name)
		},
	}
	parent.AddCommand(cmd)
}

// formatProviderFlags 把认证 flag 列表格式化为帮助里的「必填参数」段落。
func formatProviderFlags(flags []providerFlag) string {

	var b strings.Builder
	for _, f := range flags {
		fmt.Fprintf(&b, "  --%-20s %s\n", f.name, f.usage)
	}
	return b.String()
}

// formatSampleFlags 生成帮助示例中的占位 flag 片段（形如 --name YOUR_name）。
func formatSampleFlags(flags []providerFlag) string {

	var b strings.Builder
	for _, f := range flags {
		fmt.Fprintf(&b, " --%s YOUR_%s", f.name, f.name)
	}
	return b.String()
}

// requireFlags 校验必填字符串 flag 均已提供非空值；带 optional 标记的跳过。
func requireFlags(cmd *cobra.Command, flags []providerFlag) error {

	for _, f := range flags {
		if f.optional {
			continue
		}
		v, err := cmd.Flags().GetString(f.name)
		if err != nil {
			return fmt.Errorf("invalid --%s flag: %w", f.name, err)
		}
		if v == "" {
			return fmt.Errorf("--%s is required (use --help to see details)", f.name)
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
//
// 空 args 表示走配置文件；args[0]=="help" 表示应显示帮助（返回 showHelp=true）；
// 其它非空 args 视为拼写错误的 provider，返回明确错误，避免静默回退到配置。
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
// commandName 出现在加载失败提示中（如 "run" / "records" / "clean"）。
func runWithConfig(cmd *cobra.Command, commandName string, handler func(cmd *cobra.Command, cfg *config.Config, domains []*ddns.Domain, p ddns.DNSProvider) error) error {

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("cannot load config: %w\n\nuse 'ddns6 init' to create a config file, or specify a provider: ddns6 %s <provider> --help", err, commandName)
	}

	domains := buildDomains(cfg.Domain, cfg.Subdomains, cfg.EffectiveTTL())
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
		// 未在配置中设置时，仍可读 flag/env 默认绑定值
		metricsAddr = getString(cmd, "metrics-addr")
	}

	return serviceRunner(domains, p, interval, ddns.DefaultIPv6Fetchers(), iface, metricsAddr)
}

// createProviderFromConfig 按 cfg.Provider 在工厂表中查找并调用 fromConfig。
func createProviderFromConfig(cfg *config.Config) (ddns.DNSProvider, error) {

	for _, p := range providerFactories {
		if p.name == cfg.Provider {
			if err := requireConfigAuth(cfg, p); err != nil {
				return nil, err
			}
			return p.fromConfig(cfg)
		}
	}
	return nil, fmt.Errorf("unsupported provider: %s", cfg.Provider)
}

// requireConfigAuth 校验配置模式必填认证字段非空（规则与 CLI requireFlags 对齐）。
func requireConfigAuth(cfg *config.Config, p providerFactory) error {

	for _, f := range p.flags {
		if f.optional {
			continue
		}
		key := strings.ReplaceAll(f.name, "-", "_")
		if strings.TrimSpace(cfg.Auth[key]) == "" {
			return fmt.Errorf("config auth.%s is required for provider %s", key, p.name)
		}
	}
	return nil
}

// --- flag / 域名辅助 ---

// commandContext 返回命令关联的 context；未经 ExecuteContext 设置时回退到 Background。
//
// cobra.Command.Context() 在未 SetContext/ExecuteContext 时返回 nil，
// 直接传给 WithTimeout 会 panic，故在此统一兜底。
func commandContext(cmd *cobra.Command) context.Context {

	if cmd != nil {
		if ctx := cmd.Context(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// getString 读取可选字符串 flag；未注册或出错时返回空串（必填项应先走 requireFlags）。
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

// createDomainConfigs 从 --domain / --subdomain / --ttl 构造 Domain 列表；缺省子域名为 "@"。
func createDomainConfigs(cmd *cobra.Command) ([]*ddns.Domain, error) {

	domainName, err := cmd.Flags().GetString("domain")
	if err != nil {
		return nil, fmt.Errorf("invalid --domain flag: %w", err)
	}
	if domainName == "" {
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

	return buildDomains(domainName, subdomains, ttl), nil
}

// buildDomains 为每个子域名生成 Type=AAAA 的 Domain；空串规范为 "@"，按规范化名去重并保留首次顺序。
func buildDomains(domain string, subdomains []string, ttl int) []*ddns.Domain {
	seen := make(map[string]struct{}, len(subdomains))
	out := make([]*ddns.Domain, 0, len(subdomains))
	for _, sd := range subdomains {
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
