# ROADMAP · lafaking

> 定位：Mosen 式**持久化 AI 伙伴 + 云端多租户编排**系统（per-agent 隔离边界见 ARCHITECTURE.md §2）。
> 复用 Mosen Apache-2.0 开源件（`protocol` / `node-sdk` / `sandbox-kit` / `plugin-kit` / `harness`）。
> 语言：**Go 1.23**（服务端）；节点侧直接兼容官方 `mosen-node`（TS）二进制协议。

## 阶段总览（修订版，对应审核结论）

| 阶段 | 内容 | 状态 |
|---|---|---|
| 0 | 协议探针：Go 版帧协议 + WS 网关与 `mosen-node` 联调、HTTPS/WSS 前置 | 本期 |
| 1 | 多租户地基：Postgres RLS、迁移、设备 token 生命周期、迁移与回滚 | 本期 |
| 2 | 节点网关：入站帧校验、inflight/cancel/超时、revoked | 本期 |
| 3 | Agent 内核：循环、mock/OpenAI 兼容 provider、预算与鬼打墙熔断、工具路由 | 本期 |
| 4 | 交棒与租约：本地节点 ⇄ 云端沙箱独占租约 + 工作区快照 | 本期（最小实现） |
| 5 | 审批状态机：Ask/Auto/Never、TTL、幂等、实时推送接口（SSE） | 本期 |
| 6 | 沙箱池：SandboxProvider 移植 + 一致性套件 + 生产级用例（CI e2e） | 本期（InMemory + Docker 适配骨架） |
| 7 | 记忆/Routines/结构化交付 + 插件运行时（SKILL.md/远程 MCP 校验先行） | P1 |
| 8 | 模型配额治理、数据生命周期合规、最小交互面灰度 | P1/P2 |

## P0 交付物

- Go 服务 `lafakingd`（REST + WS + SSE）与 CLI `lafaking`
- 协议兼容层（`internal/protocol`，与 `@mosen/protocol` 线上格式对齐）
- 多租户骨架 + RLS 迁移 SQL
- 审批状态机 / Markdown 记忆（乐观锁）/ 沙箱一致性套件
- Docker Compose（postgres/redis/caddy）+ HTTPS 反代配置
- CI：lint、单测（-race）、契约测试、e2e（Postgres/Redis service）、覆盖率门槛 ≥ 70%
- 可复现验收脚本 + 测试报告入库

## P1 / P2（已排期未实现）

- P1：Routines 调度、Pages/卡片交付物、伙伴模板市场、远程 MCP 客户端运行时
- P2：语音直控（`remote-voice-kit` 语义）、表情引擎（`boopface` 语义）、ESP32 拍拍键；**电话终端（CallKit/免 Root 音频注入）明确不做**

## 明确砍掉（V1）

计费订阅、原生多端 App、60fps 远控、CallKit/电话终端、Org Rooms、硬件固件。
