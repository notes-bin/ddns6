// Package providerreg 是 DNS 运营商的唯一注册表，与 Cobra / CLI 解耦。
//
// 各 internal/providers/<name> 在 init 中调用 Register，声明 Name、Flags、Capability 与 New。
// Capability 为 CapabilityFull 或 CapabilityUpdateOnly，供 records/clean/check 与 list 派生行为。
//
// internal/providers/all 通过空白 import 触发全部自注册；
// CLI 与 gendocs 只依赖本包与 all，不再维护巨型工厂表。
//
// 文档对照表：go generate ./internal/providerreg/...（cmd/gendocs）。
package providerreg

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/notes-bin/ddns6/internal/ddns"
)

// Capability 描述运营商对 records/clean/check 的支持程度。
type Capability int

const (
	// CapabilityUnknown 为零值哨兵，表示未设置能力（Register 会拒绝）。
	CapabilityUnknown Capability = iota
	// CapabilityFull 支持 Get/Add/Modify/Delete，可用于 run、records、clean、check。
	CapabilityFull
	// CapabilityUpdateOnly 仅支持更新类写操作；records/clean 占位报错，check 不走 GetRecords。
	CapabilityUpdateOnly
)

// String 返回能力的稳定英文标识（文档与 list 使用）。
func (c Capability) String() string {
	switch c {
	case CapabilityFull:
		return "full"
	case CapabilityUpdateOnly:
		return "update_only"
	default:
		return "unknown"
	}
}

// Flag 描述单个认证/选项 flag（CLI 为 kebab-case，配置 auth 为 snake_case）。
type Flag struct {
	Name       string // 如 secret-id
	Usage      string
	IsOptional bool // true 时 RequireAuth / CLI requireFlags 不强制非空
}

// Descriptor 描述一家已注册的 DNS 运营商。
type Descriptor struct {
	Name       string
	Short      string
	Flags      []Flag
	Capability Capability
	// New 用 snake_case auth map 构造 Provider（配置文件与 CLI 统一入口）。
	New func(auth map[string]string) (ddns.DNSProvider, error)
}

var (
	mu     sync.RWMutex
	byName = map[string]Descriptor{}
	order  []string // 注册顺序，供 list / 子命令挂载保持稳定
)

// Register 注册一家运营商；同名重复注册会 panic，便于启动期发现冲突。
func Register(d Descriptor) {
	if d.Name == "" {
		panic("providerreg: Register with empty Name")
	}
	if d.New == nil {
		panic(fmt.Sprintf("providerreg: %s New is nil", d.Name))
	}
	if d.Capability != CapabilityFull && d.Capability != CapabilityUpdateOnly {
		panic(fmt.Sprintf("providerreg: %s invalid Capability %d (want CapabilityFull or CapabilityUpdateOnly)", d.Name, d.Capability))
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := byName[d.Name]; ok {
		panic(fmt.Sprintf("providerreg: duplicate registration %q", d.Name))
	}
	byName[d.Name] = d
	order = append(order, d.Name)
}

// Lookup 按名称查找；未找到返回 false。
// 返回的 Flags 为副本，调用方修改不影响注册表。
func Lookup(name string) (Descriptor, bool) {
	mu.RLock()
	defer mu.RUnlock()
	d, ok := byName[name]
	if !ok {
		return Descriptor{}, false
	}
	d.Flags = slices.Clone(d.Flags)
	return d, true
}

// All 按注册顺序返回全部 Descriptor 副本。
// 各条目的 Flags 均为独立副本，调用方修改不影响注册表。
func All() []Descriptor {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Descriptor, 0, len(order))
	for _, name := range order {
		d := byName[name]
		d.Flags = slices.Clone(d.Flags)
		out = append(out, d)
	}
	return out
}

// Count 返回已注册运营商数量。
func Count() int {
	mu.RLock()
	defer mu.RUnlock()
	return len(order)
}

// IsUpdateOnly 判断是否为仅更新能力。
func IsUpdateOnly(name string) bool {
	d, ok := Lookup(name)
	return ok && d.Capability == CapabilityUpdateOnly
}

// AuthKey 将 CLI flag 名转为配置 auth 键（secret-id → secret_id）。
func AuthKey(flagName string) string {
	return strings.ReplaceAll(flagName, "-", "_")
}

// RequireAuth 校验必填认证字段非空（与 CLI requireFlags 规则对齐）。
func RequireAuth(d Descriptor, auth map[string]string) error {
	for _, f := range d.Flags {
		if f.IsOptional {
			continue
		}
		key := AuthKey(f.Name)
		if strings.TrimSpace(auth[key]) == "" {
			return fmt.Errorf("config auth.%s is required for provider %s", key, d.Name)
		}
	}
	return nil
}

// NewFromAuth 查找 provider 并校验认证后构造客户端。
func NewFromAuth(name string, auth map[string]string) (ddns.DNSProvider, error) {
	d, ok := Lookup(name)
	if !ok {
		return nil, fmt.Errorf("unsupported provider: %s", name)
	}
	if err := RequireAuth(d, auth); err != nil {
		return nil, err
	}
	p, err := d.New(auth)
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", name, err)
	}
	return p, nil
}
