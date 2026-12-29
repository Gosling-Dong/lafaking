# third_party/mosen — 参考实现引用（Apache-2.0）

上游：https://github.com/basionwang-bot/mosen（Apache-2.0，作者 Basion Wang）

本目录不 vendor 上游源码树（避免体积与许可混淆）。lafaking 采用「**契约移植 + 官方二进制复用**」策略：

| 上游组件 | 引用方式 | 锚点 commit |
|---|---|---|
| `packages/protocol`（帧协议/限制常量/源校验） | Go 移植：`internal/protocol`（字段与上限逐一对齐，契约测试锁定） | main@2026-12-21（pushed_at） |
| `packages/node-sdk` | 不移植；节点侧直接运行官方构建产物 `packages/node-sdk/dist/cli.js`（CI job `node-pairing` 克隆 main 构建） | 同上 |
| `packages/sandbox-kit`（SandboxProvider 契约/一致性套件/安全守卫） | Go 移植：`internal/sandbox`（`RunConformanceSuite` 对齐 `runSandboxConformanceSuite` 断言） | 同上 |
| `packages/plugin-kit`（校验规则） | Go 移植：`internal/plugin`（100KB/`${VAR}`/stdio/私网规则一致） | 同上 |
| `mosen-harness`（Agent 循环语义） | 语义移植：`internal/agent`（瞬态微重试/鬼打墙熔断/预算熔断/上下文外置目录） | main@2026-12-21 |

理由记录：`@mosen/*` 未发布 npm（registry 404，已核验），且 `mosen-harness` 绑定 Node≥22/pnpm10 工具链，Go 服务端无法直接依赖；线上协议是稳定边界，因此以协议为对接面、语义为移植面。
