# 运维手册 — lafaking

> 面向运维：部署、升级、监控、故障排查、数据管理、安全基线。

## 1. 部署形态

| 形态 | 说明 |
|---|---|
| 单机 systemd（推荐起步） | 二进制 + env 文件 + systemd unit；`bash scripts/deploy-remote.sh` 一键完成（跨编译→迁移→上传→env→systemd→验证） |
| 依赖服务 | PostgreSQL（可选，run/审批持久化）、Redis（可选，租约/选主多副本共享） |
| 多副本 | 每副本一份二进制 + 各自 DataRoot + 共享 Redis（`LAFACING_REDIS_ADDR`）；调度自动选主 |

### 一键部署（目标机 Kylin V10 / 通用 Linux x86_64）
```bash
HOST=192.168.0.181 PORT=8090 bash scripts/deploy-remote.sh
# 脚本内置 expect 免交互（root 密码在脚本内配置）；幂等可重复执行
```
部署内容：`/opt/lafaking/lafakingd`（二进制）、`/opt/lafaking/lafaking.env`（600 权限）、`/etc/systemd/system/lafakingd.service`、PG 迁移 001+002（幂等）。

### systemd 日常
```bash
systemctl status lafakingd
journalctl -u lafakingd -f
systemctl restart lafakingd
```

## 2. 启动验证三要素（每次部署/重启后必查）

```bash
journalctl -u lafakingd -n 10 --no-pager | grep -E 'listening|lease store|durable|restored'
curl -s http://127.0.0.1:8090/api/v1/health
```
- `listening on :8090 (mock LLM: false)` —— LLM 已接线（true = 未配置 LLM，走 mock）
- `lease store: redis (tick 15s)` —— 租约/选主后端（in-memory = 未配 Redis，仅单副本）
- `durable records: postgres` —— run/审批落库（缺失 = 未配 PG，重启丢历史）
- `restored N routine(s)` —— 例程持久化恢复数

## 3. 监控

| 项 | 方式 |
|---|---|
| 健康检查 | `GET /api/v1/health`（无鉴权） |
| Prometheus 指标 | `GET /metrics`（无鉴权，文本格式 11 指标；语义见 FEATURES.md §11） |
| 告警建议 | health 不可达、`runs_failed_total` 增速异常、`routine_failures_total` 连续增长、`nodes_online` 骤降、`lease_busy_total` 持续增长 |
| 日志 | systemd journal；关键行前缀 `[lafakingd]` |

## 4. 升级流程

1. 拉取新代码，`bash scripts/deploy-remote.sh`（幂等；自动停服务→替换二进制→重启→验证）
2. 数据库迁移幂等，可安全重放（001/002）
3. 例程清单持久化于 `DataRoot/routines.json`，升级不丢失
4. 回滚 = 重新部署旧版本二进制（env/迁移向后兼容）

## 5. 数据管理

| 数据 | 位置 | 说明 |
|---|---|---|
| 例程清单 | `<DataRoot>/routines.json` | tmp+rename 原子写；直接编辑需停服 |
| bot 记忆 | `<DataRoot>/memory/`（per-bot） | JSON 文件 |
| Page 交付 | `<DataRoot>/deliveries/` | HTML 文档 |
| run/审批历史 | PG `server_records` | JSONB payload；RLS 按 space_ref 隔离 |
| 结构化库 | PG（bots/devices/runs/steps/approvals/users 等 9 表） | 均启用 FORCE RLS |

备份：PG `pg_dump` + DataRoot 目录 tar 即可全覆盖。

## 6. 多租户接入

1. 生产用户令牌：在 tenant 层创建空间与用户（当前种子 `dev-root`；扩展点 `InMemoryStore.CreateSpace/CreateUser`）
2. 应用角色：PG 连接必须用**非特权角色**（CI 基线 `lafaking_app`；超级用户绕过 RLS，FORCE 也无效）
3. 令牌安全：设备令牌只存哈希；env 文件（含 LLM key）600 权限且不落仓库

## 7. 安全基线

- 唯一鉴权入口：用户令牌（API）/ 设备令牌哈希（WSS）
- 跨空间访问一律 403/404（API 层 + PG RLS 双层）
- 沙箱命令过 SecurityGuard（云元数据/容器 socket/逃逸原语/危险命令拒绝）
- Docker 沙箱容器加固：no-new-privileges、cap-drop ALL、pids-limit 256、mem 512m
- 文件操作路径钉死在 /workspace，越界拒绝
- `/metrics` 无鉴权但只含聚合计数，无业务数据；如需可前置反代加 ACL

## 8. 故障排查

| 症状 | 排查 |
|---|---|
| 服务起不来 | journalctl 报错；查 8090 端口占用、env 文件语法 |
| `durable records` 缺失 | PG 不可达：`pg_isready`、DSN、迁移是否执行 |
| `lease store: redis` 缺失 | Redis 不可达：`redis-cli ping`；未配则多副本不可用 |
| 例程不触发 | `systemctl status`；`metrics routine_fires_total`；多副本时只有 leader 触发（查 `lease:scheduler` 锁 holder） |
| run 全部 failed | LLM 端点可达性（`curl $LAFACING_LLM_BASE_URL/models`）、key 有效性、模型名 |
| 节点频繁掉线 | 令牌被换发/吊销；网络抖动；服务端 `revoked` 帧日志 |
| 409 bot busy | 正常互斥；若长期不释放查 Redis `lease:bot:<id>` 残留（TTL 自愈） |

## 9. 环境变量速查

完整列表与默认值见 [CONFIG.md](CONFIG.md)。
