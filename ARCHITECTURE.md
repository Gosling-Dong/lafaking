# ARCHITECTURE · lafaking

## 1. 总体拓扑

```mermaid
flowchart TB
  subgraph Clients[触点层]
    W[Web 最小交互面] --- CLI[lafaking CLI]
  end
  subgraph Server[lafakingd（Go 单进程，模块化）]
    API[REST + SSE API] --- ORCH[编排器]
    ORCH --> LOOP[Agent 循环 internal/agent]
    LOOP --> MEM[Markdown 记忆 internal/memory]
    LOOP --> APR[审批状态机 internal/approval]
    LOOP --> ROUTE[工具路由 internal/tools]
    ROUTE --> GW[节点网关 internal/gateway]
    ROUTE --> SBX[沙箱池 internal/sandbox]
  end
  GW -. wss://…/api/v1/user-device/connect .-> N[mosen-node（官方 TS）]
  SBX --> DK[(Docker / InMemory)]
  API --- PG[(Postgres RLS)]
  API --- RD[(Redis 租约/ pub-sub)]
```

## 2. per-agent 隔离边界（明确定义）

| 维度 | 隔离粒度 | 机制 |
|---|---|---|
| **租户** | `space_id`（行级） | Postgres RLS：所有表 `USING (space_id = current_setting('app.space_id')::uuid)`；连接事务内 `SET LOCAL app.space_id`；跨租户读写一律 `403 FORBIDDEN` |
| **Agent 实例** | `bot_id` | 每个 agent（bot）是独立编排实体：独立系统提示词版本、独立审批策略、独立记忆命名空间 |
| **进程** | 每个运行中 agent 绑定**一个专用沙箱容器实例**（Docker `--name lafa-sbx-<bot>_<run>`），非共享进程；本地节点执行则复用节点进程但命令经网关逐条下发并受本地 guard 约束 |
| **工作区** | 每沙箱实例挂载**独立卷** `lafa-ws-<bot_id>_<run_id>`；本地节点 `workspaceRoot` 由配对时声明，网关只按协议路径下发，不共享 |
| **记忆** | `agents/<bot_id>/memory/*.md` 目录级隔离 + 乐观锁版本号 + 审计 |
| **设备/节点** | `device_token`（哈希存储、scope 绑定 `space_id+bot_id`，可撤销即断连） |
| **执行租约（交棒）** | 同一 `bot_id` 同时只能有一个执行位：Redis 租约 `lease:bot:<bot_id>`（holder = `node:<device>` 或 `sandbox:<ref>`，TTL 30s 心跳续约）；抢占需先 `revoke` 旧 holder 并等其释放，杜绝双写 |

**组合结论**：每 agent = 租户内独立实体 + 独立沙箱容器/工作区卷/记忆命名空间 + 执行位互斥租约；网关与编排进程为共享多租户进程（隔离靠 RLS 与 token scope），后续可按空间分片水平扩展。

## 3. 模块与 Mosen 开源件映射

| Mosen 开源件（Apache-2.0） | lafaking 落地 | 说明 |
|---|---|---|
| `@mosen/protocol` | `internal/protocol`（Go 移植） | 帧类型/限制常量/安全源校验逐字段对齐；另补 **ParseClientMessage**（Mosen 未提供节点→服务端入站校验，审核缺口 #4） |
| `@mosen/node-sdk` | 不移植；节点侧直接运行官方 `mosen-node` | 服务端保持线上协议兼容，联调目标 |
| `@mosen/sandbox-kit` | `internal/sandbox`（契约移植） | `SandboxProvider` 接口 + `runSandboxConformanceSuite` 等价套件 + 安全守卫（元数据探测/逃逸原语/凭证黑名单/灾难命令正则） |
| `@mosen/plugin-kit` | `internal/plugin`（校验规则移植） | `plugin.json`/`mcp.json`/`SKILL.md` 校验（100KB、禁 `${VAR}`、禁 stdio/私网）；运行时为 P1 |
| `@mosen/harness` | `internal/agent`（语义移植） | TS 未经 npm 发布且强绑 Node 工具链，无法被 Go 直接依赖；移植其语义：流式工具调度、瞬态微重试、鬼打墙熔断、预算熔断、上下文外置 |
| `@mosen/boopface` / `remote-voice-kit` | P2，暂不落地 | — |

## 4. 关键时序（执行 + 审批）

```mermaid
sequenceDiagram
  participant U as 用户(Web/CLI)
  participant O as 编排器
  participant L as Agent循环
  participant A as 审批状态机
  participant N as mosen-node
  U->>O: POST /api/v1/runs {bot_id, input}
  O->>L: start(run)
  L->>L: LLM(plan) → tool call
  L->>A: 需要 Ask 审批?
  alt Ask
    A-->>U: SSE approval.pending
    U->>A: POST /approvals/{id} decide
    A->>L: resume(approved)
  end
  L->>N: WS request{execute|runLocalCli|readFile|writeFile}
  N-->>L: frame{stdout|result|error}
  L-->>U: SSE step/tool_event
  L->>O: run 完成 + 证据链落库
```

## 5. 技术决策

- **Go 1.23**：类型安全 + 并发模型契合网关/编排；依赖最小化（`golang.org/x/net/websocket`、`pgx/v5`）。
- **Postgres RLS** 为租户隔离底座；in-memory 仓储用于单测，`TEST_PG_DSN` 触发 pg 集成测试（CI service）。
- **Redis**：执行租约 + SSE pub-sub（P1 事件扇出）。
- **无 LLM Key 时**：默认 `mock` provider（确定性脚本响应，支撑全链路测试）；配置 `LAFACING_LLM_*` 后启用 OpenAI 兼容 provider。
- **审核缺口闭环**：入站帧校验（#4）、交棒租约（#5）、工作区同步快照（#6）、审批实时触达前置（#8）、阶段 0 临时 token 替换点（#12）均在 P0 落地。
