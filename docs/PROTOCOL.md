# PROTOCOL · lafaking 节点线协议（与 `@mosen/protocol` 对齐）

> 来源：`basionwang-bot/mosen` `packages/protocol/src/{frames,limits}.ts`（Apache-2.0）。
> lafaking 服务端为协议的 **server 实现**；节点侧直接使用官方 `mosen-node`。

## 1. 接入

- 端点：`GET(wss) /api/v1/user-device/connect`（常量 `USER_DEVICE_CONNECT_PATH`）
- 鉴权：`Authorization: Bearer <device_token>`；服务端校验 token 哈希、scope(space_id+bot_id)、未撤销
- 服务器 URL 校验：必须 `https:`（仅 loopback 允许 `http:`），禁止内嵌凭据 → `ParseSecureServerOrigin`
- 撤销通知：HTTP 响应头 `x-mosen-device-revoked` + WS 消息 `{type:"revoked", reason}`（`session-ended` | `token-revoked`）

## 2. 帧（JSON 文本帧）

### 服务端 → 节点（`UserDeviceServerMessage`，节点侧由 Mosen `parseServerMessage` 校验）

```jsonc
{ "type":"request", "id":"<64>","request":{ "botId":"", "runId":"", "method":"..." } }
{ "type":"cancel", "id":"<64>" }
{ "type":"revoked", "reason":"session-ended|token-revoked" }
{ "type":"companion-state", "state":"idle|thinking|approval-pending|speaking|done",
  "approval":{ "approvalId":"", "botName":"", "summary":"", "commandPreview":"", "expiresAtIso":"" } }
```

`request.method`：

| method | 载荷 |
|---|---|
| `provision`/`prepare`/`isRunning`/`environment`/`listLocalClis`/`listHooks`/`stop` | 无 |
| `execute` | `command:{argv[], cwd?, timeoutMs?}` |
| `runLocalCli` | `cli:{toolId, prompt(≤256KiB), cwd?, readOnly?, sessionId?, timeoutMs?}` |
| `invokeHook` | `hook:{hookName(≤64), input{}, timeoutMs?}` |
| `readFile`/`readUserFile` | `path(≤4096), maxBytes?` |
| `writeFile` | `file:{path(≤4096), content(≤12MiB), executable?}` |

### 节点 → 服务端（`UserDeviceClientMessage`，**lafaking 自研校验**，Mosen 缺口）

```jsonc
{ "type":"frame", "id":"<64>", "frame":{ "kind":"stdout|stderr|result|error", "chunk?":"", "data?":any, "message?":"", "code?":"" } }
{ "type":"approval-decision", "approvalId":"<128>", "decision":"approve|reject" }
```

校验规则（`internal/protocol.ParseClientMessage`）：未知 type 拒绝；字符串长度上限同帧定义；单帧 ≤ `USER_DEVICE_MAX_MESSAGE_BYTES = 12MiB+4096`；`frame.result.data` ≤ 12MiB；重复 `id` 的 `frame` 以首到为准（幂等），其余丢弃并计审计。

## 3. 限制常量（与 Mosen limits.ts 对齐）

| 常量 | 值 |
|---|---|
| `HOST_COMPUTER_MAX_BYTES` | 12 MiB |
| `HOST_COMPUTER_MAX_FILE_BYTES` | 8 MiB |
| `HOST_COMPUTER_DIRECT_UPLOAD_MAX_BYTES` | 100 MiB |
| `HOST_WEB_FETCH_MAX_BYTES` | 2 MiB |
| `HOST_WEB_FETCH_MAX_TIMEOUT_MS` | 30 000 |
| `USER_DEVICE_MAX_MESSAGE_BYTES` | 12 MiB + 4096 |
| `BLOCKED_CREDENTIAL_SEGMENTS` | `.ssh .gnupg .aws .kube .netrc .npmrc .docker keychains` |

## 4. 超时与取消

- 每请求默认超时：`execute` 120s、`runLocalCli` 600s（与 node-sdk 默认一致），可被请求内 `timeoutMs` 收窄
- `cancel` 幂等：对不存在/已完成的 `id` 静默忽略
- stdout/stderr 为流式帧，`result` 终止帧；先 `result` 后到帧丢弃
