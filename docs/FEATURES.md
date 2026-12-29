# 功能说明书 — lafaking

> lafaking 是 Mosen 式**持久化 AI 伙伴 + 云端多租户编排**服务器（Go 实现）。本文按功能域完整列出已实现能力、入口与语义。版本基线：main @ f523582b+（P3-5）。

## 1. 多租户与鉴权（internal/tenant）

| 功能 | 说明 |
|---|---|
| 空间（Space） | 顶层租户边界；每个请求绑定唯一空间，所有数据（bot/设备/run/例程/审批）按空间隔离 |
| 用户令牌 | `X-Lafaking-Token` 或 `Authorization: Bearer` 头；种子开发用户 token `dev-root` |
| Bot | 每空间多个 bot；属性：名称、系统提示词、审批模式（ask/auto/never） |
| 设备（Device） | 与 bot 绑定的节点；签发 `msn_dev_` 前缀令牌（**服务端只存哈希**，明文仅下发一次）；同空间同设备重复签发 = 换发新令牌（旧令牌失效），跨空间拒绝 |
| 越权防护 | 所有资源访问校验空间归属；跨空间访问返回 403/404 |

## 2. 节点网关（internal/gateway，WSS）

| 功能 | 说明 |
|---|---|
| 连接端点 | `wss://<host>/api/v1/user-device/connect`，Bearer `msn_dev_*` 认证 |
| 服务器→节点帧 | `request`（工具执行）、`cancel`、`revoked`、`companion-state`（审批卡片推送） |
| 节点→服务器帧 | `frame`（stdout/result 回执）、`approval-decision` |
| 吊销即时生效 | revoke 后 ≤5s 内节点会话被杀（`revoked` 帧） |
| 设备状态 | 在线判定基于会话表；`GET /metrics` 的 `lafaking_nodes_online` 实时刷新 |

## 3. Agent 内核（internal/agent）

| 功能 | 说明 |
|---|---|
| 执行循环 | llm→tool→llm 多轮循环，直至产出最终答复 |
| LLM 接入 | OpenAI 兼容 API（`tool_calls` 已验证 GLM-5.3-Flash）；未配置时使用确定性 mock |
| 预算控制 | MaxWall 墙钟超时；超时 stopReason=`budget` |
| 环路熔断 | 连续重复工具调用检测，stopReason=`thrashing` |
| 步骤记录 | 每轮 llm/tool/approval/error 步骤完整记录（证据链） |

## 4. 工具集（internal/tools）

| 工具 | 危险级 | 说明 |
|---|---|---|
| memory_read / memory_write | 安全 | per-bot 长期记忆（文件持久化，跨 run / 跨重启存活） |
| sandbox_execute | 危险 | 在 per-agent 沙箱执行命令（经 SecurityGuard 审查） |
| node_execute / node_read_file / node_write_file 等 | 危险 | 经 WSS 下发到配对节点执行（首选在线设备） |

## 5. 审批状态机（internal/approval）

| 功能 | 说明 |
|---|---|
| 模式语义 | `auto` 全放行；`never` 全拒绝；`ask` 危险工具创建审批单并阻塞等待 |
| 审批单 | 5 分钟 TTL（进程级默认），过期自动拒绝；空间归属校验（跨空间拍板 403） |
| 拍板幂等 | **先到先得**：首个决定生效，重复拍板为幂等空操作返回当前状态 |
| 卡片推送 | 创建时向该 bot 全部在线设备推 `companion-state: approval-pending` |
| 持久化 | 拍板后快照落 PG `server_records`（配置 PG 时） |

## 6. 执行租约（internal/lease）

| 功能 | 说明 |
|---|---|
| per-bot 互斥 | 同一 bot 同时只有一个 run 或交棒在执行（`lease:bot:<id>`，SET NX PX + Lua 释放） |
| 后端 | `LAFACING_REDIS_ADDR` 有值 → Redis（多副本共享）；否则进程内 |
| 冲突语义 | 争用返回 409（HTTP）；`lafaking_lease_busy_total` 计数 |

## 7. 例程调度（internal/routine）

| 功能 | 说明 |
|---|---|
| CRUD | POST/GET/PATCH/DELETE `/api/v1/routines`；部分更新；interval 变更重排下次触发 |
| 生命周期 | pause（暂停触发）/ resume（恢复并重排）/ delete；静默时段 quietStart/quietEnd（0-23 时） |
| 失败处理 | maxRetries + backoff 退避；consecutiveFailures 计数 |
| 持久化 | `DataRoot/routines.json`（tmp+rename 原子写）；重启恢复 NextRunAt 与失败计数，错过的窗口补触发一次 |
| 多副本选主 | Redis 锁 `lease:scheduler`（TTL 30s > tick）；仅 leader 的调度器执行；leader 失联 TTL 过期后其他副本接管。**例程清单是实例本地的**（FileStore），接管副本触发其本地同名例程 |
| 运行历史 | `GET /api/v1/routines/{id}/runs`（按 RunRecord.Source=`routine:<id>` 过滤） |

## 8. 沙箱（internal/sandbox）

| 功能 | 说明 |
|---|---|
| Provider 契约 | Describe/Provision/Prepare/Execute/文件 I/O/Export/Import/Stop/Destroy，契约版本 "1" |
| 内存沙箱 | 默认；确定性离线（echo/cat/ls 模拟），用于测试与开发 |
| Docker 沙箱 | `LAFACING_SANDBOX=docker`；每 bot 一容器；加固：no-new-privileges / cap-drop ALL / pids-limit 256 / mem 512m；daemon 不可达自动回退内存 |
| 安全硬边界 | SecurityGuardRefusal（云元数据探测/容器 socket/逃逸原语/内核敏感路径拒绝）+ EvaluateHostCommand（rm -rf /、mkfs、dd、fork 炸弹、凭据窃取拒绝） |
| 路径防护 | 所有文件操作钉在 /workspace 内（相对路径归一后校验，`..` 逃逸拒绝） |
| 一致性套件 | RunConformanceSuite：任何 Provider 必须通过生命周期/文件往返/导出导入/安全断言才能接入沙箱池 |

## 9. 交棒（internal/handoff）

| 功能 | 说明 |
|---|---|
| 方向 | `pull`（节点→沙箱）/ `push`（沙箱→节点），逐文件 readFile/writeFile 帧传输 |
| 互斥 | 与 run 共用 per-bot 租约（杜绝工作区双写） |
| 结果 | Report{copied[], skipped[]{path,reason}, errors[]}；全部失败返回 422 |
| 容量 | MaxFileBytes 单文件上限 |

## 10. 结构化交付（internal/deliver）

| 功能 | 说明 |
|---|---|
| 巡检卡 Cards | 每日按 bot 聚合运行条目（runId/标题/状态/详情/来源）；`GET /deliveries/cards?botId=`、`/cards/dates` |
| Page 文档 | run 输出 Markdown→HTML 落盘；例程产出自动带 Page；空间归属校验 |
| 模板 | `daily-inspection`（通过率统计/表格）、`run-evidence`（步骤/tokens/成本）；`POST /deliveries/pages/render` |

## 11. 可观测（internal/server/metrics.go）

`GET /metrics`（无鉴权，Prometheus 文本格式）：

| 指标 | 类型 | 含义 |
|---|---|---|
| lafaking_runs_total | counter | run 总数（HTTP+例程） |
| lafaking_runs_failed_total | counter | 执行失败数 |
| lafaking_runs_budget_stopped_total | counter | 预算截断数 |
| lafaking_routine_fires_total | counter | 例程触发数 |
| lafaking_routine_failures_total | counter | 例程执行失败数 |
| lafaking_approvals_created_total | counter | 审批单创建数 |
| lafaking_approvals_decided_total | counter | 拍板次数（含幂等重复拍板） |
| lafaking_lease_busy_total | counter | 租约争用次数 |
| lafaking_handoff_total | counter | 交棒请求数 |
| lafaking_handoff_files_copied_total | counter | 交棒成功拷贝文件数 |
| lafaking_nodes_online | gauge | 当前在线节点数（抓取时实时刷新） |

## 12. 持久化（internal/storepg）

| 功能 | 说明 |
|---|---|
| server_records | run/approval 快照（JSONB payload + space_ref 文本列），配置 `LAFACING_PG_DSN` 启用；重启后 run 历史可查 |
| RLS | ENABLE + FORCE ROW LEVEL SECURITY；策略 `space_ref = current_setting('app.space_id_ref', true)`；**必须用非特权角色验证**（超级用户绕过 RLS） |
| 迁移 | `migrations/001_init.sql`（9 表 + FORCE RLS）、`002_server_records.sql` |

## 13. Web 控制台（web/index.html）

5 页签单文件控制台（无外部依赖）：
- **任务**：发起 run（`!` 前缀触发节点命令）、审批队列实时轮询拍板、执行证据链
- **例程**：创建（含静默时段/重试）、暂停/恢复/删除、按例程查运行历史
- **运行历史**：全量 runs 列表（来源列区分手动/例程）
- **交棒**：选择 bot/方向/路径执行节点⇄沙箱文件传输
- **指标**：/metrics 文本实时查看

## 14. CLI（cmd/lafaking）

`run / bots / runs / approvals / approve / reject / routines list|create|pause|resume|delete / cards / pages / handoff / devices issue|revoke / metrics` —— 详见操作手册。
