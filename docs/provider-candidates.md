# DNS 运营商候选盘点

本文对照 [acme.sh](https://github.com/acmesh-official/acme.sh) `dnsapi/`（参考鉴权与 endpoint，**不**搬运 TXT 脚本）与本仓库已接入名单，供分批扩展使用。

**入库标准（严格）**：官方 API 须能支撑 AAAA 的查/增/改/删（或明确 CapabilityUpdateOnly，如 duckdns）。仅 DNS-01 TXT 能力者标记为 `skip`，不进主线。

数据基准：acme.sh master ≈ 214 个 `dns_*.sh`；ddns6 已接入数以 `ddns6 list` / `providerreg` 为准（当前 **48**）。

## 状态说明

| 状态 | 含义 |
|------|------|
| `done` | 已接入 ddns6 |
| `evaluate` | API 看起来可能支持记录 CRUD，待读官方文档确认 AAAA |
| `skip` | 不适合或暂不纳入（仅 TXT、协议型、重复、文档不足等） |

## 已接入（与 acme.sh 脚本的大致对应）

| ddns6 | 常见 acme.sh 脚本 | 备注 |
|-------|-------------------|------|
| `tencent` | `dns_tencent` / `dns_dp` | DNSPod 体系 |
| `cloudflare` | `dns_cf` | |
| `alicloud` | `dns_ali` | |
| `godaddy` | `dns_gd` | |
| `huaweicloud` | `dns_huaweicloud` / `dns_hw` | |
| `duckdns` | `dns_duckdns` | CapabilityUpdateOnly |
| `noip` | `dns_noip` | CapabilityUpdateOnly |
| `he` | `dns_he` | CapabilityUpdateOnly |
| `dynv6` | `dns_dynv6` | |
| `porkbun` | `dns_porkbun` | |
| `digitalocean` | `dns_dgon` | |
| `baiducloud` | `dns_baidu` | |
| `dnspod` | `dns_dp` | 旧版 token |
| `desec` | `dns_desec` | |
| `linode` | `dns_linode_v4` | |
| `namesilo` | `dns_namesilo` | |
| `ionos` | `dns_ionos` | |
| `hetzner` | `dns_hetznercloud` | |
| `aws` | `dns_aws` | |
| `gcloud` | `dns_gcloud` | |
| `azure` | `dns_azure` | |
| `namecheap` | `dns_namecheap` | |
| `dpi` | `dns_dpi` | |
| `dnsexit` | `dns_dnsexit` | CapabilityUpdateOnly |
| `dnsimple` | `dns_dnsimple` | |
| `exoscale` | `dns_exoscale` | |
| `vercel` | `dns_vercel` | |
| `vultr` | `dns_vultr` | |
| `gandi` | `dns_gandi` / `dns_gandi_livedns` | |
| `scaleway` | `dns_scaleway` | |
| `bunny` | `dns_bunny` | |
| `netlify` | `dns_netlify` | |
| `infomaniak` | `dns_infomaniak` | |
| `ovh` | `dns_ovh` | Application Key 签名 |
| `cloudns` | `dns_cloudns` | |
| `ns1` | `dns_nsone` | |
| `namecom` | `dns_namecom` | |
| `luadns` | `dns_lua` | |
| `simply` | `dns_simply` | |
| `dreamhost` | `dns_dreamhost` | Modify=先增后删 |
| `servercow` | `dns_servercow` | |
| `arvan` | `dns_arvan` | |
| `conoha` | `dns_conoha` | Identity + DNS |
| `hostinger` | `dns_hostinger` | Bearer Token |
| `gcore` | `dns_gcore` | Authorization: apikey |
| `spaceship` | `dns_spaceship` | X-API-Key / X-API-Secret |
| `domeneshop` | `dns_domeneshop` | HTTP Basic |
| `dynu` | `dns_dynu` | API-Key（亦支持 OAuth） |

## 下一批短名单

上一轮短名单（hostinger / gcore / spaceship / domeneshop / dynu）**已全部接入**。

后续可从 acme.sh 剩余脚本中继续筛选（须官方 AAAA CRUD 文档），例如：

| 优先级 | 建议 CLI 名 | acme.sh 参考 | 状态 | 备注 |
|--------|-------------|--------------|------|------|
| medium | `hetznerdns` | （若与 Cloud DNS 分离） | skip | 已有 `hetzner` |
| medium | （待评估） | 长尾面板 | evaluate | 先确认 AAAA API |

## 明确暂缓 / skip 示例

| acme.sh | 原因 |
|---------|------|
| `dns_rfc2136` | 协议型动态更新，非单一厂商 API |
| 多数仅 `_acme-challenge` TXT 的小面板脚本 | 无 AAAA 列表/更新 |
| 与已接入重复的别名脚本 | 避免双入口 |

## 维护

- 新增 `done` 后：更新本表「已接入」行。
- 评估结论为不可用：改 `skip` 并写原因。
- 数量统计以代码注册表 / `go generate ./internal/providerreg/...` 为准。
