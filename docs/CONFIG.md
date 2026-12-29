# 核心配置参数 — lafaking

> 全部环境变量、默认值、语义与生效位置。来源：`cmd/lafakingd/main.go`、`internal/server/server.go`、`internal/routine/routines.go`。

## 1. 服务器本体

| 变量 | 默认值 | 语义 |
|---|---|---|
| `LAFACING_ADDR` | `:8080` | HTTP+WSS 监听地址。生产 `:8090`（181 上 8080 被 docker-proxy 占用） |
| `LAFACING_WEB_DIR` | `web` | Web 控制台静态目录；相对路径相对 WorkingDirectory |
| `LAFACING_DATA_ROOT` | `""`（空=禁用） | 数据根目录：例程 `routines.json`、bot 记忆 `memory/`、Page `deliveries/`。**置空则例程持久化/恢复禁用** |

## 2. 持久化 / 多副本

| 变量 | 默认值 | 语义 |
|---|---|---|
| `LAFACING_PG_DSN` | `""`（空=内存态） | PostgreSQL 连接串；配置后 run/审批落 `server_records`（RLS 隔离），重启后历史可查。**必须用非特权角色**（超级用户绕过 RLS） |
| `LAFACING_REDIS_ADDR` | `""`（空=进程内） | Redis 地址（如 `127.0.0.1:6379`）；配置后 per-bot 执行租约与调度选主锁（`lease:scheduler`）共享到 Redis，多副本部署必配。单副本可不配 |

## 3. LLM 网关（OpenAI 兼容）

| 变量 | 默认值 | 语义 |
|---|---|---|
| `LAFACING_LLM_BASE_URL` | `""` | OpenAI 兼容 API 基址（如 `http://openai.hanweb.com:30140/v1`）。**空 = 使用确定性 mock provider**（离线/测试） |
| `LAFACING_LLM_API_KEY` | `""` | API Key。空 = mock。启动日志 `mock LLM: false` 即已接线 |
| `LAFACING_LLM_MODEL` | `""` | 模型名（当前验证：`GLM-5.3-Flash`） |

## 4. 沙箱

| 变量 | 默认值 | 语义 |
|---|---|---|
| `LAFACING_SANDBOX` | `""`（=内存沙箱） | `docker` = 启用 Docker Provider（daemon 不可达自动回退内存）；其他值/空 = 内存沙箱 |
| `LAFACING_SANDBOX_IMAGE` | `alpine:3.19` | Docker 沙箱镜像；容器参数固定加固（no-new-privileges / cap-drop ALL / pids-limit 256 / mem 512m），工作区 `/workspace` |

## 5. 调度

| 变量 | 默认值 | 语义 |
|---|---|---|
| `LAFACING_ROUTINE_TICK_SEC` | `15` | 例程调度 tick 周期（秒）。选主锁 TTL 固定 30s，**必须保持 tick < 30s**（接管时延 ≈ TTL）。测试调小加速 |

## 6. 进程内固定值（非环境变量，代码定义）

| 参数 | 值 | 位置/语义 |
|---|---|---|
| ApprovalTTL | 5 分钟 | `cmd/lafakingd/main.go`；审批单过期自动拒绝 |
| 租约 TTL（run） | 10 分钟 | `internal/lease`；per-bot 执行租约自愈周期 |
| 选主锁 TTL | 30 秒 | `internal/routine` LeaseElector；leader 失联后接管上限 |
| 节点吊销生效 | ≤5 秒 | gateway revoke → 会话被杀 |
| run 预算 | MaxWall+30s | agent 循环墙钟上限（budget 截断） |
| 交棒超时 | 60s（单帧 10s） | `internal/server/handoff_api.go` |
| 交棒单文件上限 | MaxFileBytes | `internal/handoff` |
| dev-root | 开发种子用户令牌 | `server.DevUserToken`；生产必须替换 |

## 7. 生产 env 文件基线（181 实机 `/opt/lafaking/lafaking.env`，600 权限）

```ini
LAFACING_ADDR=:8090
LAFACING_DATA_ROOT=/opt/lafaking/data
LAFACING_REDIS_ADDR=127.0.0.1:6379
LAFACING_PG_DSN=postgres://<user>:<pass>@127.0.0.1:5432/lafaking?sslmode=disable
LAFACING_LLM_BASE_URL=http://openai.hanweb.com:30140/v1
LAFACING_LLM_API_KEY=<密钥，不落仓库>
LAFACING_LLM_MODEL=GLM-5.3-Flash
LAFACING_SANDBOX=docker
LAFACING_SANDBOX_IMAGE=alpine:3.19
```

## 8. 测试门控变量（CI/本地）

| 变量 | 语义 |
|---|---|
| `TEST_PG_DSN` | PG 集成测试（超级用户连接；仅迁移/连接性） |
| `TEST_PG_APP_DSN` | **RLS 语义验证专用**（非特权角色 lafaking_app；RLS 测试门控于此） |
| `MOSEN_DEVICE_TOKEN` | 官方 mosen-node / devnode 配对令牌 |

## 9. CI 七 job 门禁

| Job | 内容 |
|---|---|
| lint | golangci-lint |
| unit | gofmt + vet + `-race` 全量 + 覆盖率 ≥70% |
| contract | 协议帧契约（对齐官方 mosen-node 校验） |
| e2e | PG 迁移 + 非特权角色 → 沙箱 conformance（含 Docker）/ storepg RLS / server PG 重启可查 |
| e2e-leader | 双实例 + Redis：A 领导触发 / B 零触发 / 杀 A 后 B 接管 |
| node-pairing | 官方 mosen-node 连接网关 |
| （docs 直推 main） | 验收报告 / 说明书 |
