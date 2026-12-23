// Package config 负责 ~/.ddns6/config.yaml 的路径、加载、校验与模板生成。
//
// Load 供 run/check/records/clean 等命令在「配置文件模式」读取；Generate 供 ddns6 init 原子创建（已存在则拒绝覆盖）。
//
// 必填字段：provider、auth、domain、subdomains。
//
// 可选字段：interval（核对/轮询间隔，默认 5m）、interface（Linux Netlink 网卡）、ttl。
//
// metrics_addr 可选，且仅允许 loopback。
//
// 示例：
//
//	provider: tencent
//	auth:
//	  secret_id: "xxx"
//	  secret_key: "xxx"
//	domain: example.com
//	subdomains: [www, "@"]
//	interval: 10m
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultTTL 为 DNS 记录默认 TTL（秒）。
// 须与 internal/ddns.DefaultTTL 保持同值（配置层不依赖编排层，避免 import 倒置）。
const DefaultTTL = 600

// yamlScalar 将字符串编码为可安全嵌入模板的 YAML 标量（含引号）。
func yamlScalar(s string) string {
	out, err := yaml.Marshal(s)
	if err != nil {
		// 回退：转义双引号
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return strings.TrimSpace(string(out))
}

// Config 表示 ~/.ddns6/config.yaml 的完整配置结构。
type Config struct {
	Provider    string            `yaml:"provider"`               // 必填：DNS 运营商名称（如 tencent、cloudflare）
	Auth        map[string]string `yaml:"auth"`                   // 必填：运营商认证凭据（字段因运营商而异）
	Domain      string            `yaml:"domain"`                 // 必填：根域名（如 example.com）
	Subdomains  []string          `yaml:"subdomains"`             // 必填：子域名列表（如 ["www", "@"]）
	Interval    string            `yaml:"interval"`               // 可选：非 Linux 轮询间隔字符串（如 "10m"，默认 5m）
	Interface   string            `yaml:"interface,omitempty"`    // 可选：监听的网络接口（仅 Linux Netlink）
	TTL         int               `yaml:"ttl,omitempty"`          // 可选：DNS 记录 TTL 秒数（默认 600）
	MetricsAddr string            `yaml:"metrics_addr,omitempty"` // 可选：Prometheus /metrics 监听地址（仅 loopback）
}

// ConfigDir 返回配置目录路径 ~/.ddns6。
func ConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".ddns6"), nil
}

// ConfigPath 返回配置文件路径 ~/.ddns6/config.yaml。
func ConfigPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// Load 读取并解析 ~/.ddns6/config.yaml。
//
// 文件不存在或格式错误时返回错误；调用方可据此区分「未初始化」与「解析失败」。
// 非 Windows 上对权限 fail-closed：group/other 任一可读（非 0600）则拒绝加载，
// 避免明文凭据泄露；Generate 写入时使用 0600。
func Load() (*Config, error) {
	path, err := ConfigPath()
	if err != nil {
		return nil, err
	}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("config file not found at %s (use 'ddns6 init' to create one)", path)
		}
		return nil, fmt.Errorf("cannot open config file %s: %w", path, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cannot stat config file %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("config path %s is not a regular file", path)
	}

	// fail-closed：对已打开的同一 inode 查权限，避免 Stat 后再 Read 被替换
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("config file %s has world/group-readable permissions (%03o); run 'chmod 600 %s' and retry",
				path, fi.Mode().Perm(), path)
		}
		dir := filepath.Dir(path)
		di, err := os.Stat(dir)
		if err != nil {
			return nil, fmt.Errorf("cannot stat config directory %s: %w", dir, err)
		}
		if di.Mode().Perm()&0022 != 0 {
			return nil, fmt.Errorf("config directory %s is group/other-writable (%03o); run 'chmod 700 %s' and retry",
				dir, di.Mode().Perm(), dir)
		}
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("cannot read config file %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("cannot parse config file %s: %w", path, err)
	}

	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.Domain = strings.TrimSpace(cfg.Domain)
	if cfg.Provider == "" {
		return nil, fmt.Errorf("config field 'provider' is required")
	}
	if cfg.Domain == "" {
		return nil, fmt.Errorf("config field 'domain' is required")
	}
	if len(cfg.Subdomains) == 0 {
		cfg.Subdomains = []string{"@"} // 缺省同步根域名
	}
	if cfg.Auth == nil {
		cfg.Auth = make(map[string]string)
	}

	return &cfg, nil
}

// ParseInterval 解析轮询间隔字符串为 time.Duration。
//
// 空字符串返回默认 5 分钟；非法或非正数间隔仅返回 error（不附带假默认值）。
func (c *Config) ParseInterval() (time.Duration, error) {
	if c.Interval == "" {
		return 5 * time.Minute, nil
	}
	d, err := time.ParseDuration(c.Interval)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q: %w", c.Interval, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("invalid interval %q: must be positive", c.Interval)
	}
	return d, nil
}

// EffectiveTTL 返回生效 TTL；未设置或非正数时使用 DefaultTTL。
func (c *Config) EffectiveTTL() int {
	if c.TTL <= 0 {
		return DefaultTTL
	}
	return c.TTL
}

// InitParams 为 ddns6 init 的可选预填参数。
//
// 空值/零值表示不预填，相应字段在生成的配置中保持注释示例。
type InitParams struct {
	Provider    string            // DNS 运营商名称（如 tencent）
	Auth        map[string]string // 认证凭据（如 secret_id, secret_key）
	Domain      string
	Subdomains  []string
	TTL         int
	Interval    string
	Interface   string
	MetricsAddr string
}

// configTemplate 配置模板：有值字段写入配置，空值保留为注释示例。
const configTemplate = `# DDNS6 配置文件
# 编辑后执行 ddns6 run 即可启动服务
#
# 各字段说明见下方注释，更多信息请参考 ddns6 run --help

# 必填：DNS 运营商名称（完整列表见: ddns6 list）
provider: {{yamlScalar .Provider}}

# 必填：运营商认证凭据（不同运营商字段不同）
{{if .Auth}}auth:
{{- range $k, $v := .Auth}}
  {{$k}}: {{yamlScalar $v}}{{end}}
{{else}}auth: {}
  # tencent 示例：
  # secret_id: "your-secret-id"
  # secret_key: "your-secret-key"
  # cloudflare 示例：
  # api_token: "your-api-token"
  # 阿里云示例：
  # access_key_id: "your-access-key-id"
  # access_key_secret: "your-access-key-secret"
{{end}}
# 必填：根域名
domain: {{yamlScalar .Domain}}

# 必填：子域名列表（可多个，每个占一行）
# 使用 "@" 表示根域名
subdomains:{{if .Subdomains}}{{range .Subdomains}}
  - {{yamlScalar .}}{{end}}{{else}}
  - "@"{{end}}

# 可选：轮询间隔（格式：数字+单位 s/m/h，默认 5m）
# 非 Linux：定时轮询使用此间隔
# Linux：Netlink 地址变化与此间隔并行；即使 IP 未变也会定期核对远端记录
{{if .Interval}}interval: {{yamlScalar .Interval}}{{else}}# interval: 5m{{end}}

# 可选：监听的网络接口（仅 Linux Netlink 模式有效）
# 指定后只监听该接口的 IPv6 地址变化
# 不指定则监听所有接口
{{if .Interface}}interface: {{yamlScalar .Interface}}{{else}}# interface: ppp0{{end}}

# 可选：DNS 记录 TTL，单位秒，默认 600
{{if .TTL}}ttl: {{.TTL}}{{else}}# ttl: 600{{end}}

# 可选：Prometheus /metrics 监听地址（仅 loopback，如 127.0.0.1:9090；空则禁用）
{{if .MetricsAddr}}metrics_addr: {{yamlScalar .MetricsAddr}}{{else}}# metrics_addr: 127.0.0.1:9090{{end}}
`

// Generate 创建 ~/.ddns6/ 目录（0700）并写入 config.yaml（0600；已存在则拒绝覆盖）。
//
// params 中非零字段预填入配置；零值字段保留为注释默认值。
func Generate(params InitParams) error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	path, err := ConfigPath()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("cannot create config directory %s: %w", dir, err)
	}
	// 已存在目录时 MkdirAll 不改权限；与 Load 一样对 group/other 可写 fail-closed
	if runtime.GOOS != "windows" {
		di, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("cannot stat config directory %s: %w", dir, err)
		}
		if di.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("config directory %s is group/other-writable (%03o); run 'chmod 700 %s' and retry",
				dir, di.Mode().Perm(), dir)
		}
	}

	tmpl, err := template.New("config").Funcs(template.FuncMap{
		"yamlScalar": yamlScalar,
	}).Parse(configTemplate)
	if err != nil {
		return fmt.Errorf("internal error: failed to parse config template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, params); err != nil {
		return fmt.Errorf("cannot render config: %w", err)
	}

	// O_EXCL 原子创建，避免 Stat+WriteFile 竞态覆盖已有配置
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("config file already exists at %s", path)
		}
		return fmt.Errorf("cannot write config file %s: %w", path, err)
	}
	written := false
	defer func() {
		if !written {
			_ = f.Close()
			_ = os.Remove(path) // 写失败时清理孤儿文件，避免下次误报 already exists
		}
	}()
	if _, err := f.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("cannot write config file %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("cannot sync config file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("cannot close config file %s: %w", path, err)
	}
	written = true

	fmt.Printf("Configuration file created at: %s\n", path)
	switch {
	case params.Provider != "" && len(params.Auth) > 0:
		fmt.Println("Configuration is complete. Run: ddns6 run")
	case params.Provider != "":
		fmt.Println("Set your auth credentials in the config, then run: ddns6 run")
	case params.Domain != "":
		fmt.Println("Set your provider and auth in the config, then run: ddns6 run")
	default:
		fmt.Println("Edit it with your provider details, then run: ddns6 run")
	}
	return nil
}
