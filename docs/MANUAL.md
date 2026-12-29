# 操作手册 — lafaking

> 面向使用者：如何部署后日常操作 lafaking（Web 控制台 / CLI / API）。

## 1. 准备

- 服务地址：`http://<host>:8090`（默认端口见运维手册）
- 访问令牌：`dev-root`（开发种子用户）；生产环境请替换为自建用户令牌（多租户接入见运维手册 §6）
- Web 控制台：浏览器打开服务根路径；CLI：`export LAFACING_ADDR=http://<host>:8090 && export LAFACING_TOKEN=dev-root`

## 2. 发起任务

### Web 控制台（任务页）
1. 选择 bot（Demo=ask 模式 / 自动驾驶=auto 模式）
2. 输入任务文本；**以 `!` 开头**表示节点命令（如 `!ls`），将经审批后下发到配对节点执行
3. 点击「执行」，下方证据链实时展示 思考→工具→审批→答复 每一步
4. ask 模式的危险操作会在「待审批」区出现审批卡：✓ 放行 / ✕ 拒绝（3 秒轮询刷新）

### CLI
```bash
lafaking run --bot autopilot "把今天的巡检要点写入记忆"
lafaking run --bot demo "!df -h"     # 节点命令（ask 模式会生成审批单）
```

### API
```bash
curl -X POST http://<host>:8090/api/v1/runs \
  -H 'X-Lafaking-Token: dev-root' -H 'Content-Type: application/json' \
  -d '{"botId":"autopilot","input":"你好"}'
```

## 3. 审批

- 审批单 5 分钟过期；**先到先得**，重复拍板为幂等操作
- Web：「待审批」卡片；CLI：`lafaking approvals` → `lafaking approve <id>` / `lafaking reject <id>`
- API：`POST /api/v1/approvals/{id}/decide` body `{"approve":true|false}`

## 4. 节点（Mosen 节点）配对

1. 为 bot 签发设备令牌：
   ```bash
   lafaking devices issue <botId> <deviceId>
   # 输出 msn_dev_... 令牌（只显示一次）
   ```
2. 节点侧携带令牌连接网关：`wss://<host>:8090/api/v1/user-device/connect`（官方 node-sdk 或 devnode）
3. 验证在线：Web「指标」页 `lafaking_nodes_online ≥ 1`，或 `lafaking metrics`
4. 吊销：`lafaking devices revoke <deviceId>`（节点 ≤5s 内被踢下线）

## 5. 例程（定时任务）

### Web（例程页）
- 创建：选 bot + 名称 + 间隔（`30m`/`1h`）+ 提示词；可选静默时段（0-23 时）与最大重试
- 列表：暂停/恢复/删除/查历史
- 每次触发自动产出巡检卡与 Page 文档（「运行历史」页可查每次执行）

### CLI
```bash
lafaking routines create --bot autopilot --interval 30m --name 每日巡检 "巡检系统并生成报告"
lafaking routines list
lafaking routines pause rt-xxx   # 暂停（不触发）
lafaking routines resume rt-xxx  # 恢复（重排下次触发）
lafaking routines delete rt-xxx
```

### API
```bash
POST   /api/v1/routines            {"botId","name","prompt","interval","quietStart","quietEnd","maxRetries","backoff"}
PATCH  /api/v1/routines/{id}       部分更新；{"paused":true|false} 切换暂停/恢复
DELETE /api/v1/routines/{id}
GET    /api/v1/routines/{id}/runs?limit=20   # 该例程触发的运行历史
```

## 6. 运行历史与交付物

```bash
lafaking runs 20                  # 最近 20 次 run（来源列区分手动/例程）
lafaking cards --bot autopilot    # 今日巡检卡
lafaking pages                    # 已生成的 Page 文档列表
```
Page 渲染（模板）：
```bash
curl -X POST .../api/v1/deliveries/pages/render -H "$T" \
  -d '{"botId":"autopilot","template":"daily-inspection"}'   # 或 run-evidence
```

## 7. 交棒（节点 ⇄ 沙箱文件）

前置：节点在线且与 bot 绑定；路径为节点工作区相对路径。

```bash
# Web：交棒页 → 选方向与路径 → 执行交棒
lafaking handoff --bot demo --direction pull --paths report.md,data/x.json
# pull = 节点 → 沙箱；push = 沙箱 → 节点
```
结果字段：`copied[]` 成功清单、`skipped[]`（路径+原因）、`errors[]`。交棒与 run 共用 per-bot 租约，bot 忙时返回 409。

## 8. 指标查看

```bash
curl http://<host>:8090/metrics          # Prometheus 文本格式
lafaking metrics                          # CLI 等价
```
Web「指标」页可随时刷新查看。指标语义见功能说明书 §11。

## 9. 常见问题

| 现象 | 原因与处理 |
|---|---|
| run 返回 409 bot busy | 同 bot 已有 run/交棒在执行；等待或稍后重试 |
| 审批单不见了 | 5 分钟 TTL 过期自动拒绝；重新发起任务 |
| `!` 命令一直等待 | 无在线节点或未拍板；先配对节点，或在 Web/CLI 拍板 |
| 例程没触发 | 已暂停 / 处于静默时段 / 非 leader 副本（多副本时只有 leader 触发） |
| 重复触发被熔断（thrashing） | LLM 连续重复同一工具调用触发环路熔断，属保护行为；优化提示词 |
| 节点突然掉线 | 令牌被吊销；重新 `devices issue` 换发令牌 |
