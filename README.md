# lafaking

> Mosen 式**持久化 AI 伙伴 + 云端多租户编排**（Go 实现）。per-agent 隔离边界见 [ARCHITECTURE.md](ARCHITECTURE.md)。

## 快速开始（开发）

```bash
# 依赖：Go 1.23+（本机无 LLM Key 时默认 mock provider）
go build ./... && go test ./... -race

# 启动（无 Postgres/Redis 时自动降级 in-memory，仅限开发）
LAFACING_ADDR=:8080 go run ./cmd/lafakingd

# CLI
go run ./cmd/lafaking --addr http://127.0.0.1:8080 run --bot demo "帮我看看工作区里有什么"

# Web 最小交互面
open http://127.0.0.1:8080/
```

## 全栈（Docker Compose）

```bash
docker compose up -d          # postgres + redis + lafakingd + caddy(HTTPS)
```

- Caddy 本地 TLS：`deploy/Caddyfile`（默认 `lafaking.local`，需 `/etc/hosts` 指向 127.0.0.1）
- 数据库迁移：`migrations/001_init.sql`（启动时自动执行，含 RLS）

## P1 核心 API（租约 / 例程 / 交付）

```bash
# 例程（interval 调度 + 幂等 lastRun + 失败重试 + 静默时段）
POST /api/v1/routines  {"botId":"demo","prompt":"巡检节点状态","interval":"30m","quietStart":23,"quietEnd":7,"maxRetries":2}
GET  /api/v1/routines

# 交付物（每日巡检卡 + Markdown→HTML Pages）
GET  /api/v1/deliveries/cards?botId=demo[&date=YYYY-MM-DD]
GET  /api/v1/deliveries/cards/dates?botId=demo
GET  /api/v1/deliveries/pages?botId=demo
GET  /api/v1/deliveries/pages/{id}      # 渲染后的 HTML

# 执行租约：同一 bot 串行执行；冲突返回 409（holder 随错误信息暴露）
POST /api/v1/runs -> 409 {"error":"bot busy: another run holds the execution lease (holder=run:xxx)"}
```

# 交棒（节点⇄沙箱文件级，per-bot 租约互斥）
POST /api/v1/handoff  {"botId":"demo","direction":"pull","paths":["notes/state.md"]}
# direction: pull (node→sandbox) | push (sandbox→node)；路径守卫：工作区相对 + 凭证黑名单 + 1MiB 上限

# Pages 模板化
GET  /api/v1/deliveries/templates                      # daily-inspection / run-evidence
POST /api/v1/deliveries/pages/render {"botId":"demo","template":"daily-inspection","date":"2026-12-29"(可选)}

- LLM：设置 `LAFACING_LLM_BASE_URL`/`LAFACING_LLM_API_KEY`/`LAFACING_LLM_MODEL` 即接入 OpenAI 兼容 provider（含 tool_calls）；留空保持 mock。
- 租约存储：设置 `LAFACING_REDIS_ADDR` 启用 Redis 分布式租约（SET NX PX + Lua），留空用进程内实现。

## 节点联调（官方 mosen-node）

```bash
cd /path/to/mosen && pnpm i && pnpm build
export MOSEN_DEVICE_TOKEN="msn_dev_<从 lafakingd 设备管理签发>"
node packages/node-sdk/dist/cli.js start --server http://127.0.0.1:8080 --workspace ~/mosen-projects
```

## 文档

- [ROADMAP](ROADMAP.md) · [ARCHITECTURE](ARCHITECTURE.md) · [协议](docs/PROTOCOL.md) · [验收](docs/ACCEPTANCE.md) · [验收报告](docs/ACCEPTANCE-REPORT.md)
- License: Apache-2.0（含 [NOTICE](NOTICE.md)，衍生自 Mosen 项目）

## 仓库结构

```
cmd/          lafakingd（服务端）· lafaking（CLI）
internal/     protocol gateway tenant agent memory tools approval sandbox plugin store
migrations/   Postgres 迁移（RLS）
deploy/       Caddyfile
scripts/      acceptance.sh · coverage-check.sh
web/          最小 Web 交互面
docs/         PROTOCOL · ACCEPTANCE · ACCEPTANCE-REPORT
```
