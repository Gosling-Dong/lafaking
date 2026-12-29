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
