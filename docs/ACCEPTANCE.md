# ACCEPTANCE · 验收标准与阈值

> 可复现脚本：`scripts/acceptance.sh`（本机跑纯 Go 子集；CI 跑全量含 e2e）。报告：`docs/ACCEPTANCE-REPORT.md`。

## 1. 硬性验收场景（用户指定）

| # | 场景 | 验收方式 | 判定 |
|---|---|---|---|
| A1 | **mosen-node 连自建 WSS 服务** | CI/联调环境：`node packages/node-sdk/dist/cli.js start --server <ours>` 发 `environment/listLocalClis/readFile` 收 `frame`；`cancel` 中止 | 全部回执正确，撤销 5s 内停止 |
| A2 | **跨租户 403** | `internal/tenant` + pg 集成测试（CI）：空间 B 读写空间 A 资源一律 `FORBIDDEN`；RLS 直查行数为 0 | 全 403 |
| A3 | **审批并发/过期/取消** | `internal/approval` 测试：并发双决、重复点击幂等、TTL 过期、取消恢复 | 五类全绿 |
| A4 | **沙箱一致性套件** | `internal/sandbox` 一致性套件（对齐 Mosen `runSandboxConformanceSuite`）：provision→prepare→execute→文件读写列→export/import→security→stop→destroy | PASS |
| A5 | **生产级沙箱用例** | 一致性套件之外：并发执行、网络出口策略、大文件上限、销毁幂等（CI e2e） | PASS |

## 2. 质量阈值

| 维度 | 阈值 | 度量 |
|---|---|---|
| 覆盖率 | **≥ 70%**（语句，`go test -cover`） | `scripts/coverage-check.sh` |
| 竞态 | `-race` 全绿 | CI |
| 网关开销 | 除 LLM 外单工具调用 P95 **< 200 ms**（本地回环基准） | `go test -bench Gateway -benchtime` + 报告记录 |
| 并发 | **≥ 50** 并发 WS 会话同时收发无错 | 基准测试（本地内存网关） |
| 审批时延 | SSE 通知 → 决策落库 P95 < 100 ms | 单测断言 |
| 预算熔断 | 每 run 默认上限：token 200 000、成本 $2、工具调用 50 次、墙钟 10 min；超限熔断并留证据 | `internal/agent` 测试 |
| 鬼打墙 | 同工具+同参数连续 ≥ 5 次强制熔断 | `internal/agent` 测试 |
| Lint | `golangci-lint run` 0 error | CI |

## 3. 本地 / CI 执行差异

- 本机无 Docker/Postgres：本地跑 `internal/...` 单测 + 一致性套件（InMemory Provider）+ 基准；**A1/A2(pg)/A5 标注 SKIP**，由 CI（GitHub Actions：postgres:16、redis:7 service + node:22 跑官方 `mosen-node` 联调）补齐。
- 验收报告记录：环境、各项 IS_PASS、覆盖率数值、基准数据、SKIP 项及原因。

## 4. 已知边界（如实记录）

- `mosen-node` 真机联调需公网 HTTPS/WSS 域名与已安装 6 款 CLI 的机器，本地仅完成 **协议等价自测**（Go 侧实现节点模拟器对打）+ CI 联调任务预留。
- 电话终端/通话类合规功能不在本期范围。
