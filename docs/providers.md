# DNS 运营商

本文说明 ddns6 支持的 DNS 运营商、认证参数与配置文件字段。

运行 `ddns6 list` 可在本地查看内置名单（不读配置、不访问网络）。
对照表由 `go generate ./internal/providerreg/...` 从注册表生成；扩展候选见 [provider-candidates.md](provider-candidates.md)。

## 参数对应关系

命令行 flag 使用连字符（如 `--secret-id`），写入 `~/.ddns6/config.yaml` 的 `auth` 时改为下划线（如 `secret_id`）。

可选参数同样遵循此规则（如 `--sign-version` → `sign_version`）。`ddns6 init <provider>` 会按所选运营商生成对应的 `auth` 字段。

更细的 flag 说明见 `ddns6 run <provider> --help`。

## 对照表

下表由 `go generate ./internal/providerreg/...`（`gendocs`）从注册表生成，请勿手工改表体。

<!-- BEGIN:PROVIDER_TABLE -->
共 48 家运营商，与 `providerreg` / `ddns6 list` / `internal/providers/all` 一致。

| CLI 名称 | 必填参数 | 配置文件字段 (`auth`) | records/clean | 说明 |
|----------|---------|----------------------|---------------|------|
| `alicloud` | `--access-key-id` `--access-key-secret` | `access_key_id` `access_key_secret` | 支持 | Alibaba Cloud DNS - 需 --access-key-id 和 --access-key-secret |
| `arvan` | `--api-token` | `api_token` | 支持 | ArvanCloud - 需 --api-token |
| `aws` | `--access-key-id` `--secret-access-key` | `access_key_id` `secret_access_key` | 支持 | AWS Route 53 - 需 --access-key-id 和 --secret-access-key |
| `azure` | `--subscription-id` `--tenant-id` `--client-id` `--client-secret` | `subscription_id` `tenant_id` `client_id` `client_secret` | 支持 | Azure DNS - 需 --subscription-id、--tenant-id、--client-id、--client-secret |
| `baiducloud` | `--access-key` `--secret-key` | `access_key` `secret_key` | 支持 | Baidu Cloud DNS - 需 --access-key 和 --secret-key |
| `bunny` | `--api-key` | `api_key` | 支持 | Bunny.net DNS - 需 --api-key |
| `cloudflare` | `--api-token` | `api_token` | 支持 | Cloudflare DNS - 需 --api-token |
| `cloudns` | `--auth-password` | `auth_password` | 支持 | ClouDNS - 需 --auth-id 或 --sub-auth-id，以及 --auth-password |
| `conoha` | `--username` `--password` `--tenant-id` `--identity-api` | `username` `password` `tenant_id` `identity_api` | 支持 | ConoHa - 需 --username、--password、--tenant-id、--identity-api |
| `desec` | `--token` | `token` | 支持 | deSEC.io DNS - 需 --token |
| `digitalocean` | `--token` | `token` | 支持 | DigitalOcean DNS API - 需 --token |
| `dnsexit` | `--api-key` | `api_key` | 受限 | DNSExit - 需 --api-key |
| `dnsimple` | `--oauth-token` | `oauth_token` | 支持 | DNSimple - 需 --oauth-token |
| `dnspod` | `--login-token` | `login_token` | 支持 | DNSPod (legacy API) - 需 --login-token |
| `domeneshop` | `--token` `--secret` | `token` `secret` | 支持 | Domeneshop DNS - 需 --token 和 --secret |
| `dpi` | `--login-token` | `login_token` | 支持 | DNSPod.com 国际版 - 需 --login-token (ID,Key) |
| `dreamhost` | `--api-key` | `api_key` | 支持 | DreamHost - 需 --api-key（v1 Bearer，dns:read/dns:write） |
| `duckdns` | `--token` | `token` | 受限 | DuckDNS (free DDNS) - 需 --token |
| `dynu` | `--api-key` | `api_key` | 支持 | Dynu DNS - 需 --api-key |
| `dynv6` | `--token` | `token` | 支持 | Dynv6 (free IPv6 DDNS) - 需 --token |
| `exoscale` | `--api-key` `--secret-key` | `api_key` `secret_key` | 支持 | Exoscale - 需 --api-key 和 --secret-key |
| `gandi` | `--token` | `token` | 支持 | Gandi LiveDNS - 需 --token |
| `gcloud` | `--project` `--access-token` | `project` `access_token` | 支持 | Google Cloud DNS - 需 --project 和 --access-token |
| `gcore` | `--api-key` | `api_key` | 支持 | Gcore Managed DNS - 需 --api-key |
| `godaddy` | `--api-key` `--api-secret` | `api_key` `api_secret` | 支持 | GoDaddy DNS - 需 --api-key 和 --api-secret |
| `he` | `--password` | `password` | 受限 | Hurricane Electric DNS (free DNS hosting) - 需 --password |
| `hetzner` | `--token` | `token` | 支持 | Hetzner Cloud DNS - 需 --token |
| `hostinger` | `--token` | `token` | 支持 | Hostinger DNS - 需 --token |
| `huaweicloud` | `--access-key` `--secret-key` | `access_key` `secret_key` | 支持 | Huawei Cloud DNS - 需 --access-key 和 --secret-key |
| `infomaniak` | `--token` | `token` | 支持 | Infomaniak DNS - 需 --token |
| `ionos` | `--prefix` `--secret` | `prefix` `secret` | 支持 | IONOS DNS - 需 --prefix 和 --secret |
| `linode` | `--api-key` | `api_key` | 支持 | Linode (Akamai) DNS API v4 - 需 --api-key |
| `luadns` | `--email` `--api-key` | `email` `api_key` | 支持 | LuaDNS - 需 --email 与 --api-key |
| `namecheap` | `--api-key` `--username` `--client-ip` | `api_key` `username` `client_ip` | 支持 | Namecheap DNS - 需 --api-key、--username、--client-ip |
| `namecom` | `--username` `--token` | `username` `token` | 支持 | Name.com DNS (API v4) - 需 --username 和 --token |
| `namesilo` | `--api-key` | `api_key` | 支持 | NameSilo DNS - 需 --api-key |
| `netlify` | `--token` | `token` | 支持 | Netlify DNS - 需 --token |
| `noip` | `--username` `--password` | `username` `password` | 受限 | No-IP (classic DDNS) - 需 --username 和 --password |
| `ns1` | `--api-key` | `api_key` | 支持 | NS1 (nsone.net) DNS - 需 --api-key |
| `ovh` | `--application-key` `--application-secret` `--consumer-key` | `application_key` `application_secret` `consumer_key` | 支持 | OVH - 需 --application-key、--application-secret、--consumer-key |
| `porkbun` | `--api-key` `--api-secret` | `api_key` `api_secret` | 支持 | Porkbun DNS API - 需 --api-key 和 --api-secret |
| `scaleway` | `--token` | `token` | 支持 | Scaleway Domain DNS - 需 --token |
| `servercow` | `--username` `--password` | `username` `password` | 支持 | Servercow - 需 --username --password |
| `simply` | `--account` `--api-key` | `account` `api_key` | 支持 | Simply.com - 需 --account --api-key |
| `spaceship` | `--api-key` `--api-secret` | `api_key` `api_secret` | 支持 | Spaceship DNS - 需 --api-key 和 --api-secret |
| `tencent` | `--secret-id` `--secret-key` | `secret_id` `secret_key` | 支持 | Tencent Cloud DNS (DNSPod API v3) - 需 --secret-id 和 --secret-key |
| `vercel` | `--token` | `token` | 支持 | Vercel - 需 --token |
| `vultr` | `--api-key` | `api_key` | 支持 | Vultr - 需 --api-key |
<!-- END:PROVIDER_TABLE -->

## 受限运营商

`duckdns`、`he`、`noip`、`dnsexit` 的 API 无完整查询列表能力（仅更新或等价写操作）。对这些运营商执行 `records` 或 `clean` 会返回错误；`check` 亦不支持连通性探测。请在官网面板管理记录，或依赖 `run` 的冷启动强制推送。

## 配置示例

### 通例

默认配置文件路径：`~/.ddns6/config.yaml`。`provider` 填上表 CLI 名称；`auth` 填对应 snake_case 字段。

```yaml
provider: "tencent"          # 运营商 CLI 名称
auth:                        # 凭据（字段因运营商而异）
  secret_id: "xxx"
  secret_key: "xxx"
domain: "example.com"        # 根域名
subdomains:                  # 子域名列表
  - "www"
  - "@"                      # 根域名本身
# ttl: 600                   # 可选，默认 600
# interval: 5m               # 可选；非 Linux 轮询，或 Linux Netlink 回退时使用
# interface: ppp0            # 可选，Linux Netlink 监听网卡
# metrics_addr: 127.0.0.1:9090  # 可选，Prometheus（仅 loopback）
```

建议目录与文件权限：

```bash
chmod 700 ~/.ddns6
chmod 600 ~/.ddns6/config.yaml
```

Unix 上过宽权限会 **拒绝加载** 配置（见 [`docs/deployment.md`](deployment.md)）。也可用 `ddns6 init <provider>` 生成模板（写入即为 `0600`）。

### 腾讯云 DNSPod（tencent）

```yaml
provider: "tencent"
auth:
  secret_id: "YOUR_SECRET_ID"
  secret_key: "YOUR_SECRET_KEY"
domain: "example.com"
subdomains:
  - "www"
  - "@"
```

命令行等效：

```bash
ddns6 run tencent --domain example.com --subdomain www --subdomain @ \
  --secret-id YOUR_SECRET_ID --secret-key YOUR_SECRET_KEY
```

SecretID / SecretKey 可在 [腾讯云 CAM 控制台](https://console.cloud.tencent.com/cam) 创建。

### Cloudflare（cloudflare）

```yaml
provider: "cloudflare"
auth:
  api_token: "YOUR_API_TOKEN"
domain: "example.com"
subdomains:
  - "www"
```

命令行等效：

```bash
ddns6 run cloudflare --domain example.com --subdomain www \
  --api-token YOUR_API_TOKEN
```

API Token 须包含目标 Zone 的 **DNS:Edit** 权限（见下文「注意事项」）。

### 阿里云 DNS（alicloud）

默认签名为 **V3**（ACS3-HMAC-SHA256）。若需兼容旧版 V1（HMAC-SHA1），显式指定 `sign_version: v1`。

```yaml
provider: "alicloud"
auth:
  access_key_id: "YOUR_ACCESS_KEY_ID"
  access_key_secret: "YOUR_ACCESS_KEY_SECRET"
  # sign_version: "v1"   # 可选；省略则默认 v3
domain: "example.com"
subdomains:
  - "www"
```

命令行等效：

```bash
ddns6 run alicloud --domain example.com --subdomain www \
  --access-key-id YOUR_ACCESS_KEY_ID \
  --access-key-secret YOUR_ACCESS_KEY_SECRET
# 可选：--sign-version v1
```

Access Key 建议使用 RAM 子用户，并仅授予 DNS 相关最小权限。

### Gandi LiveDNS（gandi）

```yaml
provider: "gandi"
auth:
  token: "YOUR_GANDI_PAT"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run gandi --domain example.com --subdomain www --token YOUR_GANDI_PAT
```

使用 [Gandi](https://www.gandi.net/) Personal Access Token（Bearer）。记录按 rrset 管理，同名同类型多值会被 PUT 覆盖为单值（DDNS 场景通常仅一条 AAAA）。

### Scaleway（scaleway）

```yaml
provider: "scaleway"
auth:
  token: "YOUR_SCALEWAY_TOKEN"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run scaleway --domain example.com --subdomain www --token YOUR_SCALEWAY_TOKEN
```

Token 作为 `X-Auth-Token`。客户端会分页拉取 dns-zones 与 records，避免账户 zone/记录较多时漏查。

### Bunny.net（bunny）

```yaml
provider: "bunny"
auth:
  api_key: "YOUR_BUNNY_API_KEY"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run bunny --domain example.com --subdomain www --api-key YOUR_BUNNY_API_KEY
```

API Key 作为 `AccessKey` 头。Zone 按账户 Domain 最长匹配，避免父域缓存抢先命中子 zone。

### Netlify（netlify）

```yaml
provider: "netlify"
auth:
  token: "YOUR_NETLIFY_TOKEN"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run netlify --domain example.com --subdomain www --token YOUR_NETLIFY_TOKEN
```

API 无原地更新：修改时先新增再删除旧记录；若删旧失败会尝试回滚新建记录。

### Infomaniak（infomaniak）

```yaml
provider: "infomaniak"
auth:
  token: "YOUR_INFOMANIAK_TOKEN"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run infomaniak --domain example.com --subdomain www --token YOUR_INFOMANIAK_TOKEN
```

Token 需具备 domain/dns 读写范围。apex 记录的 `source` 为空字符串；`--domain` / `domain` 应填写真实 DNS zone。

### Hostinger（hostinger）

```yaml
provider: "hostinger"
auth:
  token: "YOUR_HOSTINGER_TOKEN"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run hostinger --domain example.com --subdomain www --token YOUR_HOSTINGER_TOKEN
```

Token 作为 `Authorization: Bearer`。记录按 RRset 管理；修改/删除须带当前值。同名存在禁用值时官方 PATCH/DELETE 返回 409，客户端会回退 PUT overwrite 并保留禁用标志。

### Gcore（gcore）

```yaml
provider: "gcore"
auth:
  api_key: "YOUR_GCORE_API_KEY"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run gcore --domain example.com --subdomain www --api-key YOUR_GCORE_API_KEY
```

API Key 作为 `Authorization: apikey …`；配置中可带或不带 `apikey` 前缀。记录按 RRset 读改写，保留同名其它值与 GeoDNS（pickers / meta）。禁用记录不会出现在 `GetRecords` 中。

### Spaceship（spaceship）

```yaml
provider: "spaceship"
auth:
  api_key: "YOUR_SPACESHIP_API_KEY"
  api_secret: "YOUR_SPACESHIP_API_SECRET"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run spaceship --domain example.com --subdomain www \
  --api-key YOUR_SPACESHIP_API_KEY --api-secret YOUR_SPACESHIP_API_SECRET
```

认证头为 `X-API-Key` 与 `X-API-Secret`。官方 PUT 不会替换不同 IP 的同名记录，修改时先写入新值再删除旧值。TTL 限制在 60..3600 秒。

### Domeneshop（domeneshop）

```yaml
provider: "domeneshop"
auth:
  token: "YOUR_DOMENESHOP_TOKEN"
  secret: "YOUR_DOMENESHOP_SECRET"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run domeneshop --domain example.com --subdomain www \
  --token YOUR_DOMENESHOP_TOKEN --secret YOUR_DOMENESHOP_SECRET
```

HTTP Basic：`token` 作用户名，`secret` 作密码。zone 通过账户域名列表按最长后缀匹配。TTL 须为 60 的倍数，范围 60..604800。

### Dynu（dynu）

```yaml
provider: "dynu"
auth:
  api_key: "YOUR_DYNU_API_KEY"
domain: "example.com"
subdomains:
  - "www"
```

```bash
ddns6 run dynu --domain example.com --subdomain www --api-key YOUR_DYNU_API_KEY
```

请求头 `API-Key`。zone 经 `GET /dns/getroot/{hostname}` 解析。更新须提交完整记录体；部分错误以 HTTP 200 加 `body.statusCode` 返回。

## 注意事项

**Cloudflare API Token 权限**  
创建 Token 时须勾选目标 Zone 的 **DNS:Edit**。权限不足时更新会失败。

**Namecheap API 白名单 IP**  
Namecheap API 要求调用来源 IP 预先加入白名单。`--client-ip` / `auth.client_ip` 须填写 Namecheap 账户中已登记的外网 IP；若出口 IP 变化，需先在面板更新白名单。

**AWS 临时凭据**  
使用 IAM Role 或 STS 时，除 `--access-key-id` 与 `--secret-access-key` 外，可传入可选的 `--session-token`（配置字段 `session_token`）。

**Google Cloud DNS access token**  
`gcloud` 运营商通过 REST API 调用，需 `--access-token`（配置字段 `access_token`）。可用 `gcloud auth print-access-token` 获取 OAuth2 Token；Token 有过期时间，长期运行需自行刷新或配合外部凭据轮换。

**Azure Service Principal**  
Azure DNS 须同时提供四个字段：`subscription_id`、`tenant_id`、`client_id`、`client_secret`。在 Azure AD 中注册应用并授予 DNS Zone Contributor（或等效）角色后使用。

**配置文件安全**  
凭据仅存于配置文件或环境变量，勿提交至版本库。Unix 加载配置时对过宽权限 fail-closed。Docker 优先挂载配置目录（Compose 默认 `ddns6-config`），避免密钥出现在容器 argv（详见 `docs/deployment.md`）。

**GetRecords 语义**  
编排层对同一根域名只查询一次；各运营商实现应返回该 zone 下指定类型的记录列表，由客户端按子域名匹配。Zone 探测应优先最长匹配，且勿在鉴权失败时伪装成「zone not found」。

**分页与多值**  
对仅提供列表分页的 API（如 Scaleway、Gcore、Spaceship），实现须翻页拉全；对 rrset/整组覆盖型 API（如 Gandi、Hostinger、Gcore），同名同类型多值须按目标值增删，避免误删兄弟记录。
