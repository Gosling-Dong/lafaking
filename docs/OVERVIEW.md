# 项目说明书 — lafaking

## 1. 项目定位

lafaking 是 **Mosen 式持久化 AI 伙伴 + 云端多租户编排服务器**，Go 实现，开源核心（open-core）对齐 @mosen/sandbox-kit 与 mosen 协议契约。它把"一个能长期记住你、定时替你干活、危险操作需要你点头"的 AI 伙伴，做成可托管、可观测、多租户隔离的云服务。

一句话架构：**Web/CLI/API → 多租户编排服务器（Go）→ Agent 内核（LLM + 工具）→ 三类执行面（per-agent 沙箱 / 配对 Mosen 节点 / 长期记忆），全程审批门控 + 租约互斥 + Prometheus 观测。**

## 2. 核心设计原则

1. **per-agent 隔离**：每 bot 独立记忆、独立沙箱、独立执行租约；空间层用 API 校验 + PG FORCE RLS 双保险
2. **危险操作必经审批**：ask 模式下危险工具创建审批单阻塞等待，先到先得，幂等拍板
3. **确定性优先**：契约层全部有确定性一致性套件（沙箱 conformance、协议 contract、离线单测），CI 无外部依赖即可验证主链路
4. **可持久化可恢复**：例程清单、bot 记忆、交付物落盘；run/审批历史落 PG；重启补触发错过的例程窗口
5. **零重依赖**：服务端仅 `golang.org/x/net`（WebSocket）；LLM 走 OpenAI 兼容 HTTP；沙箱 Docker 适配器 shell out docker CLI

## 3. 模块地图

```
cmd/
  lafakingd       服务器入口（装配 + 环境变量 + 启动日志）
  lafaking        CLI（16 子命令）
  devnode         模拟节点（协议联调 Demo）
internal/
  protocol/       Mosen 协议帧定义 + 安全 origin/URL 构造
  gateway/        WSS 网关：会话管理、帧路由、revoke、companion-state
  tenant/         空间/bot/设备/用户 + 令牌哈希 + 跨空间校验
  agent/          Agent 内核：循环、预算、环路熔断、步骤记录
  approval/       审批状态机（ask/auto/never、TTL、幂等、唤醒）
  memory/         per-bot 长期记忆（文件持久化）
  sandbox/        沙箱契约 + 内存/Docker Provider + SecurityGuard + 一致性套件
  lease/          per-bot 执行租约（内存/Redis，Lua 释放）
  routine/        例程调度（CRUD/静默窗/重试退避/持久化/多副本选主）
  deliver/        巡检卡 + Page 文档 + 模板
  handoff/        节点⇄沙箱文件交棒（SafePath + 租约互斥）
  storepg/        PG 持久化（server_records + RLS 会话钉扎）
  tools/          工具集（memory/sandbox/node）
  server/         HTTP API 装配、handlers、metrics、PG 记录接线
web/index.html    5 页签控制台（任务/例程/运行历史/交棒/指标）
migrations/       001_init.sql（9 表 + FORCE RLS）、002_server_records.sql
scripts/          smoke/functional/e2e-leader/acceptance/deploy-remote/api-push
```

## 4. 关键流程

### 4.1 一次 run 的生命周期
`POST /runs` → 取 per-bot 租约（409=忙）→ Agent 循环（llm→tool→llm）→ 危险工具按模式审批（ask 阻塞等拍板）→ 产出 Output → 登记巡检卡（例程来源自动生成 Page）→ run 落 PG → 释放租约。任何时刻客户端断开不影响服务端继续执行。

### 4.2 例程调度 tick
每 15s（可调）tick：leader 副本检查每个未暂停例程 → 到期且不在静默窗 → 经完整 runAgent 执行 → 失败按 maxRetries/backoff 退避 → tick 末原子落盘 routines.json。

### 4.3 审批闭环
危险工具调用 → 创建审批单（TTL 5m）→ 在线节点收 companion-state 卡片 → Web/CLI/API 拍板（先到先得）→ wake 等待中的 run → 继续或中止。

### 4.4 节点吊销
`DELETE /devices/{id}` → 令牌哈希移除 → 向在线会话推 `revoked` 帧 → ≤5s 会话被杀。

## 5. 数据模型（PG 9 表 + server_records）

`bots / devices / runs / steps / approvals / sandbox_computers / audit_log / users / spaces`（均有 FORCE RLS 策略，space 维度隔离）+ `server_records`（应用层持久化：kind=run/approval，JSONB payload，space_ref 文本列）。

## 6. 质量体系

| 层 | 内容 |
|---|---|
| 单测 | 15 包 `-race` 全绿；覆盖率门禁 ≥70% |
| 契约 | 协议帧契约测试（对齐官方 mosen-node 校验规则）；沙箱 Provider 一致性套件（含 Docker，CI 实跑） |
| 端到端 | e2e（PG RLS 三态 + 重启可查）、e2e-leader（双实例选主/接管）、node-pairing（官方 mosen-node 连接） |
| 功能冒烟 | smoke.sh 20 项、functional.sh 50 项（真实 LLM + devnode 全链路） |
| 安全 | SecurityGuard 单测、路径逃逸单测、RLS 非特权角色验证（TEST_PG_APP_DSN） |

## 7. 版本历程

| 里程碑 | 内容 |
|---|---|
| P0 | 骨架：协议/网关/审批/记忆/沙箱契约/Agent 内核/多租户/CI（PR #1） |
| P1 | OpenAI provider 接线 + 执行租约 + 例程调度 + 结构化交付（PR #2） |
| P2 | 节点⇄沙箱文件交棒 + Pages 模板化 + 官方 node 联调（PR #3） |
| P3 | 例程持久化 + 多副本选主 + 真实 LLM 联调 + 181 接入 PG/Redis + RLS 两项安全语义发现与修复（PR #4/#5） |
| P3-4 | /metrics + CLI 新能力 + Docker 沙箱适配器 + 冒烟修复（PR #6） |
| P3-5 | 例程运行历史 API + Web 5 页签控制台 + 选主 e2e + 50 项全功能测试（PR #7） |

详细验收证据见 [ACCEPTANCE-REPORT.md](ACCEPTANCE-REPORT.md)。

## 8. 边界与后续方向

- 例程清单为实例本地（FileStore）：多副本接管触发的是接管副本的本地同名例程；跨副本共享例程存储（PG）为后续方向
- 审批单/run 元数据在无 PG 模式下进程内存态，重启丢失（有 PG 时已持久）
- Web 控制台为单文件轻量实现，认证沿用固定用户令牌；生产化需接入用户体系
- 后续方向：例程管理/审批队列的富 UI、多租户用户注册流、sandbox Kubernetes Provider、官方 node-sdk 深度集成
