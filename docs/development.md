# 开发指南

本文说明本地开发、构建与测试、CI/Release、目录结构，以及如何新增 DNS 运营商。架构见 [`docs/architecture.md`](architecture.md)，运营商见 [`docs/providers.md`](providers.md)，候选盘点见 [`docs/provider-candidates.md`](provider-candidates.md)，部署见 [`docs/deployment.md`](deployment.md)。

## 开发环境

| 依赖 | 版本 / 说明 |
|------|-------------|
| Go | **1.27.4+**（与 `go.mod`、CI 一致） |
| Git | 版本号注入（`git describe`） |
| Docker（可选） | 镜像与 Compose |
| Make | `Makefile` 常用目标 |
| golangci-lint / govulncheck（可选） | 与 CI 对齐；`go.mod` 已声明相关 tool |

```bash
go version   # 应显示 go1.27.4 或更高
```

## 常用命令

### Makefile

| 命令 | 说明 |
|------|------|
| `make build` | 编译当前平台到 `bin/ddns6`，注入 Version / Commit / buildAt |
| `make all` | 编译全部平台 |
| `make test` | `go test -v ./...` |
| `make fmt` | `go fmt ./...` |
| `make release` | 全平台编译并打包到 `dist/` |
| `make install` / `make run` / `make clean` / `make help` | 安装、运行、清理、帮助 |

### 与 CI 对齐的检查

```bash
go mod verify
go tool govulncheck ./...
golangci-lint run ./...
go vet ./...
go test ./internal/providers/all/ -run TestDocsSyncedWithRegistry -count=1
go test ./... -race -count=1 -coverprofile=coverage.out -covermode=atomic
go tool cover -func=coverage.out | tail -n 1   # 总覆盖率须 ≥ 80%
```

文档对照表与 README 数量由注册表生成：

```bash
go generate ./internal/providerreg/...
# 等价: go run ./internal/providerreg/cmd/gendocs
```

## CI 与 Release

| Workflow | 触发 | 行为 |
|----------|------|------|
| `test.yml` | push / PR → `main` | 模块校验、govulncheck、golangci-lint、**文档/注册表一致性**、`go test -race -cover`（≥80%） |
| `release.yml` | tag `v*` | 质量门禁后矩阵构建并上传 GitHub Release |

## 项目结构

```
ddns6/
├── cmd/ddns6/main.go
├── internal/
│   ├── cli/                 # Cobra；通过 providerreg + providers/all 挂载子命令
│   ├── config/
│   ├── ddns/                # 编排
│   ├── httputil/
│   ├── ipaddr/
│   ├── metrics/
│   ├── providerreg/         # 唯一注册表（Capability、Flag、New）
│   │   └── cmd/gendocs/     # 文档生成
│   ├── providerkit/         # zone/分页/HTTP 状态等薄辅助
│   └── providers/
│       ├── all/             # 空白 import 全部运营商（触发 init 注册）
│       └── <name>/          # 实现 + register.go
├── pkg/domainutil/
├── docs/
└── .github/workflows/
```

| 路径 | 职责 |
|------|------|
| `internal/providerreg` | `Register` / `All` / `Lookup`；与 Cobra 无关 |
| `internal/providers/all` | 汇总空白 import；新增运营商只改这里 + 新包 |
| `internal/providers/<name>/register.go` | `init` 自注册 Descriptor（含 Capability） |
| `internal/providerkit` | 新包优先使用的 zone/分页/状态分类辅助 |
| `internal/cli` | 遍历 registry 挂命令；配置模式 `NewFromAuth` |
| `pkg/domainutil` | `ZoneCandidates` / `SplitDomain` |

## 新增 DNS 运营商

### 入库标准

- 官方 API 能支撑 AAAA **查/增/改/删**，或明确 **CapabilityUpdateOnly**（如 duckdns）。
- acme.sh 仅作鉴权/endpoint 参考，不搬运 TXT 脚本。
- 仅 TXT / 无文档支撑 AAAA 的不进主线（见 `docs/provider-candidates.md`）。

### 步骤

1. **实现** `internal/providers/<name>/`：`DNSProvider` + httptest 单测；包注释写清认证、zone/apex、特殊语义。优先用 `httputil`、`domainutil`、`providerkit`。
2. **注册** `register.go`：`providerreg.Register`，声明 `CapabilityFull` 或 `CapabilityUpdateOnly`；`New(auth map[string]string)` 用 snake_case 键。
3. **汇总** 在 `internal/providers/all/all.go` 追加一行空白 import。
4. **文档** `go generate ./internal/providerreg/...`；按需补 `docs/providers.md` 配置示例与 `.env.example` 注释。
5. **候选表** 更新 `docs/provider-candidates.md`（`done` / 移出短名单）。
6. **验证**（见上「与 CI 对齐」）。

`GetRecords(ctx, root, type)` 须返回该 zone 下该类型的**全部**记录（含分页）。zone 探测最长后缀优先；**仅**在「不存在」时可试下一候选，401/403/5xx 须透传（可用 `providerkit.ClassifyZoneHTTP`）。

### 批量接入流程（Phase 4 清单）

每家 **一个 PR**，建议每批 3～5 家：

- [ ] 读官方 API（AAAA CRUD）+ 对照 acme.sh 仅看鉴权/URL
- [ ] 实现包 + 单测（zone / apex / 非 404 不降级 / Modify 语义）
- [ ] `register.go` + `all` import + Capability
- [ ] `go generate ./internal/providerreg/...`
- [ ] `go test ./... -race` 与 docs sync 测试通过
- [ ] 更新 `provider-candidates.md`
- [ ] PR 标题：`feat(<name>): 新增 <厂商> DNS 运营商`

`docker-compose.yml` 以 **config 挂载**（`ddns6-config`）为主路径；逐家 CLI 服务块仅为示例，新增运营商**不必**同步改 compose（避免 500+ 行手工维护）。

## 贡献约定

- 提交前 `make fmt`；并发路径注意 `-race`
- 行为 / flag / 配置变更时同步文档；对照表以 gendocs 为准
- 覆盖率保持 ≥ 80%
- 发布：维护者打 `v*` tag 触发 `release.yml`
