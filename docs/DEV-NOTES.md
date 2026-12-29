# 开发重点关注事项 — lafaking

> 面向开发者：改动本项目前必读的语义陷阱、安全红线与工程约定。多数条目来自实战踩坑（均已在验收报告留痕）。

## 1. RLS 两项语义（最高优先级红线）

1. **表 owner 默认绕过 RLS**——即使建了 policy。所有表必须 `ENABLE` + `FORCE ROW LEVEL SECURITY`（迁移 001 已做，新表必须照做）。
2. **超级用户无视 FORCE RLS**——CI/本地若以 `POSTGRES_USER` 超管连接，RLS 测试全通过是假象。RLS 语义必须以**非特权角色**验证：CI 使用 `lafaking_app` 角色 + `TEST_PG_APP_DSN`（测试用 `TEST_PG_APP_DSN` 门控）。本地手测同样要用非特权 DSN。

## 2. 拍板与令牌的"幂等/换发"语义（勿"修复"）

- **审批拍板先到先得**：`Store.Decide` 对已终态审批单返回当前状态 + nil error（幂等空操作），HTTP 层重复拍板返回 200 而非 404。这是设计（双端点击/重试安全），不要改成报错。
- **设备令牌同空间换发**：同一空间同一 deviceId 重复 `POST /devices` 返回 200 + 新令牌（旧令牌立即失效），用于重置配对；跨空间才 403。

## 3. 客户端断开 ≠ run 取消

`runAgent` 使用 `context.Background()`（预算自控），HTTP 客户端超时/断开后**服务端继续执行并落库**。因此：
- 测试里不能依赖 curl 返回体判断终态，用 `GET /runs/{id}` 轮询；
- 审批流测试要循环拍板所有 pending（LLM 可能多次调用危险工具产生多张审批单）；
- 客户端断开的 run 仍持有租约，后续交棒可能 409——这是预期。

## 4. 环路熔断与 thrashing

Agent 循环有重复工具调用熔断（stopReason=`thrashing`）。测试环境用 devnode（恒定输出）+ 自动秒批会诱发 thrashing——**这是熔断在工作**，断言终态时应接受 completed 或 thrashing。

## 5. 并发与锁约定

- per-bot 租约是 run 与交棒的**共同互斥域**；新增会动沙箱工作区的功能必须先取租约。
- `Scheduler` 全部操作在锁内；`savePersistLocked` 必须同步写（异步会与 TempDir 清理竞态——踩过）。
- gateway 会话表自带锁；`CountOnline` 直接读表长度，不要遍历外部 device 列表统计（空间过滤会漏，踩过）。
- `atomic.Int64` **没有 `Inc()`**，用 `Add(1)`（Go 1.23 实测）。

## 6. 持久化原子性与测试污染

- 文件写入一律 tmp+rename（`FileStore` 模式）；`go test` 的 TempDir 清理与后台 goroutine 写盘竞态是真实踩坑，测试内写盘要同步完成。
- 例程 `Paused` 字段序列化**不要加 omitempty**（API 必须始终返回 paused 布尔）。

## 7. CI/环境差异

- 本机无 docker/redis：Docker conformance（`TestConformanceDocker`）、leader e2e 都有优雅跳过，**CI 才是真实验证场**（ubuntu-latest 预装 docker + redis service）。别在本机"修复"这些 skip。
- GOPROXY 指向 goproxy.cn；git transport 被代理拦截（502）——**推送一律走 `scripts/api-push.sh`（GitHub API blobs/trees/commits/refs）**，token 在 `/tmp/gh_token`。
- Go 1.23 在 `~/.local/go23`，不在 PATH。

## 8. 脚本约定

- 后台起服务：**先 `go build` 出二进制再直启**，不要 `go run` + 子 shell（PID 捕获错误 + 依赖下载卡死，曾挂 2 小时）；等待健康检查要有界 + 进程早退即报错；清理用 `pkill -f <独有名>`。
- 冒烟/全功能测试的 metrics 断言：`/metrics` 是**文本格式**，不是 JSON（脚本里 jget 会静默失败，要用 grep/awk 解析）。

## 9. 安全红线（改动必须保持）

- 沙箱命令必过 `SecurityGuardRefusal` + `EvaluateHostCommand`；
- 沙箱/节点文件路径必经 `resolvePath`/`SafePath`（先 Clean 后校验前缀——顺序反了就是逃逸漏洞，踩过）；
- 设备令牌只存哈希；env 文件（LLM key）600 权限不落仓库；
- 新 HTTP 资源必须做空间归属校验（参考 `handleDecide` 的跨空间 403 修复）。

## 10. 工程约定

- lint 门禁：gofmt 干净 + `go vet ./...` + 覆盖率 ≥70%（CI unit job）；
- 提交信息中文、范围前缀（feat/fix/test/docs/ops/ci）；
- 代码改动一律走 PR（CI 七 job：lint/unit/contract/e2e/e2e-leader/node-pairing + docs 直推 main）；
- 依赖升级必须 pin 高版本并过 CI（pgx v5.7.5、x/text v0.21.0、x/crypto v0.31.0、x/sync v0.10.0）。
