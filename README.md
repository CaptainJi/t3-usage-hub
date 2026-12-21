# T3 Usage Hub

给 [T3 Code](https://github.com/pingdotgg/t3code) 用的轻量用量监控服务：从 **New API / One API 兼容中转站** 读取 API Key 额度，从 **MiniMax M Plan** 官方接口读取 5 小时 / 每周用量，再转换成 T3 Code「添加 HTTP 配额来源」可以直接读取的 JSON。

- 单个 Go 静态二进制，`scratch` 镜像约 **7 MB**，两路数据源空闲时常驻内存约 **3 MB**
- 同时支持两类上游：`newapi`（中转站密钥额度）与 `minimax`（M Plan 订阅配额）
- 自带中文状态页、Prometheus `/metrics`、`/healthz`、`/readyz`
- 可选 Bearer 令牌、非 root、只读根文件系统、无 shell、Compose 资源上限
- GitHub Actions：测试、构建，并在打 tag 时发布 `linux/amd64` + `linux/arm64` 镜像到 GHCR

> 目标 T3 Code 版本：0.1.17（接口约定来自上游 `pingdotgg/t3code` 的 `packages/contracts/src/providerUsageLimits.ts` 与 `apps/server/src/usage/UsageLimitSources.ts`）。

## 工作原理

```text
T3 Code（HTTP 配额来源）
   │  GET /v1/quota   Authorization: Bearer <T3_USAGE_HUB_TOKEN>
   ▼
t3-usage-hub ──► 中转站  GET {base_url}/api/usage/token
   │          └──► MiniMax GET {region}/backend/account/token_plan/remains_percent
   ▼
{"version":1,"accounts":[{...}]}   同时提供状态页 / 指标 / 健康检查
```

T3 Code 对 HTTP 配额来源的要求（服务已严格按此输出）：

- `GET` 请求，`Accept: application/json`，可选 `Authorization: Bearer <令牌>`
- 2xx 响应，响应体不超过 1 MiB，**不跟随重定向**，10 秒超时
- 响应结构：

```json
{
  "version": 1,
  "accounts": [
    {
      "id": "minimax-cn",
      "label": "MiniMax M Plan",
      "windows": [
        {
          "id": "session",
          "kind": "session",
          "label": "5 小时窗口",
          "usedPercent": 8,
          "resetsAt": "2026-12-21T12:00:00Z"
        }
      ]
    }
  ]
}
```

`kind` 只能是 `session`、`weekly`、`monthly`、`other`；`usedPercent` 取值 0–100；`resetsAt` 为可选 ISO-8601 时间；`providerInstanceId` 为可选的高级字段。

## 快速开始（Ubuntu + Docker）

前置条件：Ubuntu 上已安装 Docker Engine 与 Docker Compose v2（`docker compose version` 可用）。

```bash
git clone https://github.com/CaptainJi/t3-usage-hub.git
cd t3-usage-hub

cp .env.example .env
mkdir -p config
cp config.example.yaml config/config.yaml
chmod 644 config/config.yaml   # 容器以非 root 用户 65532 读取该文件

# 1) 生成访问令牌，写入 .env 的 T3_USAGE_HUB_TOKEN
openssl rand -hex 24

# 2) 编辑 .env，填入真实的中转站 Key、MiniMax M Plan 订阅 Key 和上面的令牌
#    RELAY_BASE_URL / RELAY_API_KEY / MINIMAX_API_KEY / T3_USAGE_HUB_TOKEN

# 3) 构建并启动
docker compose up -d --build
```

检查运行状态：

```bash
docker compose ps
curl -sS http://127.0.0.1:8318/healthz
docker compose logs --tail=50
```

- 状态页：`http://<Ubuntu 地址>:8318/`，首次打开会要求输入 `T3_USAGE_HUB_TOKEN`（只保存在当前标签页的 sessionStorage）。
- 配额接口：`GET http://<Ubuntu 地址>:8318/v1/quota`，需要 `Authorization: Bearer <T3_USAGE_HUB_TOKEN>`。

### 在 T3 Code 中添加

1. 打开 T3 Code 的 **设置 → 用量 → 配额来源**，点击 **添加 HTTP 配额来源**。
2. 端点 URL 填 `http://<可从 T3 服务访问的地址>:8318/v1/quota`：
   - T3 服务与容器在同一台 Ubuntu：`http://127.0.0.1:8318/v1/quota`
   - 从其他设备或环境访问（局域网 / Tailscale）：使用 Ubuntu 的局域网 IP 或 Tailscale IP，例如 `http://100.x.y.z:8318/v1/quota`
   - 跨公网使用时建议放在 Tailscale、Caddy 或 Nginx 的 HTTPS 后面（T3 要求 URL 是 `http(s)` 且不要带用户名密码）
3. **Bearer 令牌**填 `.env` 里的 `T3_USAGE_HUB_TOKEN`（如果服务端配置了令牌就必须填）。
4. 标签可填 `Ubuntu Usage Hub` 或任意名称，保存后即可在用量页看到每个 Key / 套餐的配额卡片。

> 发起请求的是 **T3 服务所在的环境**，不是显示界面的浏览器。如果 T3 服务跑在 Docker 容器里，`127.0.0.1` 指的是那个容器自己；请改用宿主机局域网 IP / Tailscale IP，或让两个容器加入同一个 Docker 网络。若只允许本机访问，可在 `.env` 设置 `T3_USAGE_HUB_BIND=127.0.0.1`。

### 还没有上游 Key 时

可以先把 `config/config.yaml` 中的 `sources` 保留为 `enabled: false`（或 `sources: []`）。服务仍会正常启动，状态页可以打开，但 `/v1/quota` 会返回 503，直到你填入 Key、把对应来源设为 `enabled: true`（或删掉这一行）并重启容器。

```bash
docker compose up -d --force-recreate
```

## 配置说明

配置文件位于 `config/config.yaml`（已被 `.gitignore` 忽略），完整示例见 [config.example.yaml](config.example.yaml)。

### 环境变量替换

配置中的字符串支持两种写法：

- `${NAME}`：必须存在且非空，否则启动失败（防止漏配令牌导致接口裸奔）
- `${NAME:-默认值}`：未设置或为空时使用默认值

替换只发生在 YAML 字符串标量上：注释里的 `${...}` 不会生效，替换后的值也不会被重新当作 YAML 解析。建议始终写成带引号的形式，例如 `api_key: "${RELAY_API_KEY}"`。密钥请只放在 `.env` 或直接放在被忽略的 `config/config.yaml` 中。

### server

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `listen` | `0.0.0.0:8318` | 容器内监听地址，一般不需要改；对外绑定地址用 `.env` 的 `T3_USAGE_HUB_BIND` 控制 |
| `token` | 空 | `/v1/quota` 与 `/api/status` 的 Bearer 令牌；省略或留空表示不鉴权（会打警告日志） |
| `refresh_interval` | `60s` | 后台刷新上游的间隔，`10s`–`1h` |
| `request_timeout` | `8s` | 单个上游请求超时，`1s`–`30s` |
| `max_stale` | `15m` | 刷新失败后最多继续提供多久的最近成功读数；`0s` 表示永不过期；上限 `168h` |
| `log_level` | `info` | `debug` / `info` / `warn` / `error` |

### sources（通用字段）

最多 64 个启用的来源；每个启用来源对应 T3 Code 里的一张账户卡片，并并发刷新。

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `name` | 是 | 来源唯一标识，同时作为 T3 的账户 `id` 和指标标签；小写字母/数字开头，只含 `a-z0-9._-`，最长 64 字符 |
| `type` | 是 | `newapi` 或 `minimax` |
| `enabled` | 否 | 默认 `true`；`false` 时该来源被忽略，也不会校验它的 API Key / URL 等字段（但配置里的 `${NAME}` 环境引用仍会展开），适合先保留草稿 |
| `label` | 否 | 账户显示名；`newapi` 默认用中转站返回的令牌名，`minimax` 默认 `MiniMax M Plan` |
| `api_key` | 启用时必填 | 上游密钥，建议用 `${...}` 从 `.env` 注入 |
| `provider_instance_id` | 否 | 原样透传给 T3 的可选字段；需以字母开头，只含字母、数字、`_`、`-`，最长 64 字符。一般留空即可 |

### type: newapi（New API / One API 兼容中转站）

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `base_url` | 必填 | 中转站根地址，如 `https://relay.example.com`。如果填了带 `/v1` 的 API 地址，会自动去掉末尾的 `/v1` 再请求 `/api/usage/token` |
| `window_kind` | `other` | 窗口类型：`session` / `weekly` / `monthly` / `other` |
| `window_label` | `Key quota` | 窗口显示名 |

数据语义与 New API 官方「令牌用量查询」一致：

- 请求 `GET {base_url}/api/usage/token`，头为 `Authorization: Bearer <api_key>`；若返回 404/405 会自动再尝试一次末尾带斜杠的 `/api/usage/token/`（兼容旧版 One API）
- 读取 `code` / `success` / `message` / `data.total_granted` / `data.total_used` / `data.total_available` / `data.unlimited_quota` / `data.name`
- `usedPercent = total_used / total_granted × 100`，四舍五入到两位小数并限制在 0–100
- `unlimited_quota: true` 时 T3 没有「无限」百分比，服务输出 `usedPercent: 0`、标签为 `Unlimited quota` 的窗口，不会编造上限
- 不把令牌的 `expires_at` 当作配额重置时间，因此该窗口不带 `resetsAt`
- 上游必须实现 `/api/usage/token`；不支持的接口会显示在状态页的「错误」列中

> 提示：某些自建或第三方中转站只实现了聊天接口，没有实现令牌用量接口，无法作为 `newapi` 来源使用。

### type: minimax（MiniMax M Plan）

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `region` | `cn` | `cn` 使用 `https://api.minimax.cn`；`global` 使用 `https://api.minimax.io`。国内站与国际站的 Key 不互通 |
| `base_url` | 按 `region` 推导 | 可选，自定义 API 源（如本地代理）；填了则优先于 `region`，末尾斜杠会被去掉 |
| `session_label` | `5-hour window` | 5 小时窗口显示名 |
| `weekly_label` | `Weekly window` | 每周窗口显示名 |

数据语义与 MiniMax 官方 M Plan 用量接口一致：

- 请求 `GET {base_url}/backend/account/token_plan/remains_percent`，头为 `Authorization: Bearer <api_key>`
- 必须使用 **M Plan 订阅 Key**；普通的按量计费 API Key 不适用
- 在 `model_remains` 中优先选择 `model_name == "general"` 的条目
- 5 小时窗口读取 `current_interval_used_percent`、`current_interval_status`、`end_time`；每周窗口读取 `current_weekly_used_percent`、`current_weekly_status`、`weekly_end_time`
- 状态值：`1` 正常，`2` 已用尽（即使百分比字段缺失也按 100% 处理），`3` 无此限制（该窗口直接省略，例如 Scale 档位没有 5 小时窗口）
- `end_time` / `weekly_end_time` 是 Unix 毫秒时间戳，转换为 UTC 的 RFC-3339 `resetsAt`
- 如果响应里没有任何有限配额窗口，来源会报错，而不是显示一张 0% 的假卡片
- `base_resp.status_code` 非 0 时直接作为来源错误展示（例如 `1016 invalid API key`、`1003` 等）

### 配置示例：多个账号

```yaml
sources:
  - name: relay-a
    type: newapi
    label: "中转站 A"
    base_url: "${RELAY_A_BASE_URL}"
    api_key: "${RELAY_A_KEY}"
    window_kind: monthly
    window_label: "本月额度"

  - name: relay-b
    type: newapi
    label: "中转站 B"
    base_url: "${RELAY_B_BASE_URL}"
    api_key: "${RELAY_B_KEY}"
    window_kind: other
    window_label: "密钥额度"

  - name: minimax-cn
    type: minimax
    label: "MiniMax 国内"
    region: cn
    api_key: "${MINIMAX_CN_KEY}"
    session_label: "5 小时窗口"
    weekly_label: "每周窗口"

  - name: minimax-global
    type: minimax
    label: "MiniMax 国际"
    region: global
    api_key: "${MINIMAX_GLOBAL_KEY}"
    session_label: "5-hour window"
    weekly_label: "Weekly window"
```

## 接口

| 路径 | 鉴权 | 说明 |
| --- | --- | --- |
| `GET /` | 无 | 内嵌状态页（数据通过 `/api/status` 获取） |
| `GET /v1/quota` | 配置了 `token` 时需要 Bearer | 给 T3 Code 的 `HttpQuotaResponse`；没有任何可用账户时返回 `503 {"error":"..."}` |
| `GET /api/status` | 配置了 `token` 时需要 Bearer | 状态页数据：来源状态、错误、账户、构建信息 |
| `GET /metrics` | 无 | Prometheus 文本格式指标 |
| `GET /healthz` | 无 | 存活探针，始终返回 200（Docker healthcheck 使用它） |
| `GET /readyz` | 无 | 至少有一个可提供的配额账户时返回 200，否则 503 |

鉴权使用常量时间比较；错误的令牌、缺失的 `Bearer` 前缀都会得到 `401` 和 `WWW-Authenticate` 头，不会返回任何配额数据。

> `/metrics`、`/healthz`、`/readyz` 默认不鉴权。`/metrics` 会包含来源名、账户 id、窗口标签和已用百分比，请只在内网 / Tailscale 内暴露，或在反向代理上额外加一层认证。

### 降级与缓存策略

- 所有数据只保存在内存中，没有数据库；启动时先同步刷新一次，之后每 `refresh_interval` 刷新一次
- 上游刷新失败时，服务继续提供最近一次成功读数，状态页显示「缓存数据 / 失败 · 展示缓存」，指标 `t3_usage_hub_source_stale` 变为 1
- 超过 `max_stale` 后丢弃该来源的旧读数；如果没有任何可用账户，`/v1/quota` 返回 503（T3 会显示 “Could not read the HTTP quota source”），`/readyz` 同时返回 503
- 上游恢复后自动替换为新鲜读数并清除错误计数
- `/v1/quota` 永远只返回缓存快照，不在 T3 的请求路径上访问上游，因此响应很快，不会触发 T3 的 10 秒超时
- 每个来源每次只发一个请求；服务按单实例设计，不要同时运行多个副本去轮询同一批上游

### Prometheus 指标

| 指标 | 说明 |
| --- | --- |
| `t3_usage_hub_build_info{version,commit}` | 构建信息，值恒为 1 |
| `t3_usage_hub_last_refresh_timestamp_seconds` | 最近一次完整刷新周期的时间 |
| `t3_usage_hub_accounts` | 当前提供给 T3 的配额账户数 |
| `t3_usage_hub_source_up{source,type}` | 最近一次刷新是否成功（1/0） |
| `t3_usage_hub_source_stale{source,type}` | 是否正在提供失败前的缓存读数（1/0） |
| `t3_usage_hub_source_consecutive_errors{source,type}` | 连续失败次数 |
| `t3_usage_hub_source_duration_seconds{source,type}` | 最近一次上游请求耗时 |
| `t3_usage_hub_source_last_attempt_timestamp_seconds{source,type}` | 最近一次尝试时间 |
| `t3_usage_hub_source_last_success_timestamp_seconds{source,type}` | 最近一次成功时间 |
| `t3_usage_hub_window_used_percent{source,account,window,kind}` | 每个窗口的已用百分比 |
| `t3_usage_hub_window_resets_at_timestamp_seconds{source,account,window}` | 窗口重置时间（仅在上游提供时输出） |

示例抓取配置（Prometheus 与容器在同一台 Ubuntu 上）：

```yaml
scrape_configs:
  - job_name: t3-usage-hub
    static_configs:
      - targets: ["127.0.0.1:8318"]
```

## 资源占用与安全

- **镜像**：`scratch` 基础，仅包含静态二进制与 CA 证书；本地构建后约 7.1 MiB（`docker image inspect t3-usage-hub:local --format '{{.Size}}'`）
- **运行时**：两路数据源、默认日志级别下，实测常驻内存约 **2.5–3.1 MiB**，空闲 CPU 0%
- **Compose 限制**：`mem_limit: 32m`、`cpus: 0.25`、`pids_limit: 64`；日志轮转 `5 MB × 2` 文件
- **容器加固**：`read_only: true`、`cap_drop: ALL`、`no-new-privileges`、非 root 用户 `65532`、无 shell 与包管理器
- **出站安全**：上游请求只允许同 scheme + 同主机重定向（最多 2 次），不会把 API Key 转发到其它主机；上游响应体上限 1 MiB；每个请求受 `request_timeout` 限制
- **日志**：不记录 API Key、Bearer 令牌或完整请求头；上游错误只提取简短的 `message` 字段
- **密钥**：`.env` 与 `config/config.yaml` 均在 `.gitignore` 中，示例文件只含占位符

Compose 里的内存上限对 3 MB 左右的实际占用有充足余量；如果你添加了很多来源（几十个），可以按需把 `compose.yaml` 中的 `mem_limit` 调大。

## 运维与更新

```bash
# 查看日志
docker compose logs -f --tail=100

# 修改 config/config.yaml 后使配置生效
docker compose up -d --force-recreate

# 代码更新
git pull
docker compose up -d --build

# 停止 / 删除
docker compose down
```

支持通过 `.env` 中的 `T3_USAGE_HUB_IMAGE` 切换到预构建镜像。仓库的 GitHub Actions 会在推送到 `main` 或推送 `v*` 标签时构建多架构镜像并推送到 GHCR：

```bash
# 在 .env 中设置：
# T3_USAGE_HUB_IMAGE=ghcr.io/captainji/t3-usage-hub:latest

docker compose pull
docker compose up -d
```

首次发布后，如果 GHCR 包默认是私有的，需要在 GitHub 仓库的 Packages 设置里把 `t3-usage-hub` 的可见性改为 Public，匿名 `docker compose pull` 才能工作；也可以一直使用默认的本地构建方式（`docker compose up -d --build`）。

发布新版本：

```bash
git tag v0.1.1
git push origin v0.1.1
```

服务是无状态的：升级或重建容器只会丢失内存里的最近成功缓存（下一次刷新会自动重新拉取），需要备份的只有 `.env` 与 `config/config.yaml`。

## 开发与测试

需要 Go 1.25+；本机没有 Go 时可用 Docker 运行测试：

```bash
go test ./...
go vet ./...
node --check internal/server/web/app.js   # 状态页脚本语法检查

# 没有本地 Go 时：
make test-docker
```

构建：

```bash
make build          # 输出 bin/t3-usage-hub，注入版本 / commit / 构建时间
make docker-build   # 构建 t3-usage-hub:local
```

目录结构：

```text
cmd/t3-usage-hub/          进程入口：serve / healthcheck / version
internal/config/           YAML 配置、环境变量替换与校验
internal/quota/            T3 HttpQuotaResponse 类型与约束校验
internal/provider/         上游适配器（newapi、minimax）、HTTP 客户端、刷新与缓存管理器
internal/server/           HTTP 路由、鉴权、Prometheus 指标、内嵌状态页
config.example.yaml        配置模板
compose.yaml               Ubuntu 上的 Docker Compose 部署
.github/workflows/ci.yml   测试 + 多架构镜像构建 / 发布
```

新增数据源时：在 `internal/provider/` 实现 `Adapter` 接口并在 `BuildAdapters` 中注册，在 `internal/config/` 增加类型校验，再补对应单元测试与 README 说明。

## 常见问题

**T3 Code 显示 “Could not read the HTTP quota source”**

在状态页确认：至少有一个来源是「正常」；T3 服务所在环境能访问端点 URL；Bearer 令牌与 `T3_USAGE_HUB_TOKEN` 完全一致；端点没有经过会返回 3xx 的代理（T3 不跟随重定向，请直接填最终地址）；状态页能打开但提示「暂时没有可用的配额数据」时，查看「数据源」表格里的错误。

**中转站来源报 `upstream HTTP 404`**

该中转站没有实现 `/api/usage/token`，或者 `base_url` 填的不是站点根地址。可以先用下面的命令验证（需要该中转站支持 New API 的令牌用量查询）：

```bash
curl -H "Authorization: Bearer $RELAY_API_KEY" https://relay.example.com/api/usage/token
```

**MiniMax 报 `minimax API error 1016` 或 `1003`**

检查 Key 是否为 M Plan **订阅 Key**、是否与 `region` 匹配（国内站 `cn` 对应 `platform.minimax.cn`，国际站 `global` 对应 `platform.minimax.io`，两边 Key 不互通）。

**MiniMax 只显示每周窗口，没有 5 小时窗口**

Scale 档位只有每周额度，官方接口会把 5 小时窗口标记为 `current_interval_status: 3`（无限制），服务按官方语义省略该窗口，这是预期行为。

**中转站显示 `Unlimited quota` 且为 0%**

该令牌在 New API 中是无限额度（`unlimited_quota: true`）。T3 没有「无限」百分比，所以服务明确标注 `Unlimited quota`，而不是伪造一个上限。

**状态页要求输入令牌 / 返回 401**

把 `.env` 里的 `T3_USAGE_HUB_TOKEN` 粘贴到状态页的输入框。令牌只保存在当前标签页；关闭标签页后需要重新输入。

**重置时间显示“已到重置时间”**

上游给出的 `resetsAt` 已经过去，但上游还没有刷新百分比（例如接口数据延迟或上游窗口未滚动）。下一次成功刷新后会更新；如果持续出现，请到官方控制台核对。

**修改配置后没生效**

`config/config.yaml` 只在启动时读取，修改后执行 `docker compose up -d --force-recreate`；`.env` 改动同样需要重建容器。

**容器反复重启，日志显示 `read config /etc/t3-usage-hub/config.yaml: permission denied`**

容器以非 root 用户 `65532` 运行，绑定的 `config/config.yaml` 必须对该用户可读（默认 `cp` 出来的 `644` 即可）。如果手动改成过 `600`，执行 `chmod 644 config/config.yaml` 后再 `docker compose up -d --force-recreate`。`.env` 是由 Docker Compose 在宿主机读取的，可以保持 `600`。

## 协议参考

- [T3 Code：HttpQuotaResponse 与用量窗口定义](https://github.com/pingdotgg/t3code/blob/main/packages/contracts/src/providerUsageLimits.ts)
- [T3 Code：HTTP 配额来源服务端实现](https://github.com/pingdotgg/t3code/blob/main/apps/server/src/usage/UsageLimitSources.ts)
- [New API：令牌用量查询](https://doc.newapi.pro/api/token-usage/)
- [MiniMax：M Plan 用量说明（国际站）](https://platform.minimax.io/docs/m-plan/usage-rules)
- [MiniMax：M Plan 常见问题（国内站）](https://platform.minimax.cn/docs/m-plan/faq)

## License

[MIT](LICENSE)
