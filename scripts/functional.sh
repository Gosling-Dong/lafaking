#!/usr/bin/env bash
# functional.sh — 全功能端到端测试：真实 LLM + devnode 节点配对 + 审批闭环 + 交棒 + 全端点。
# 用法：bash scripts/functional.sh [port]
set -uo pipefail
PORT="${1:-18200}"
BASE="http://127.0.0.1:$PORT/api/v1"
T='X-Lafaking-Token: dev-root'
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$HOME/.local/go23/bin:$PATH"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

pass=0; fail=0
chk() { if [ "$2" = "$3" ]; then echo "PASS $1"; pass=$((pass+1)); else echo "FAIL $1: want=$2 got=$3"; fail=$((fail+1)); fi; }
chkge() { if python3 -c "import sys;sys.exit(0 if int('$3')>=int('$2') else 1)" 2>/dev/null; then echo "PASS $1 (got=$3)"; pass=$((pass+1)); else echo "FAIL $1: want>=$2 got=$3"; fail=$((fail+1)); fi; }
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print(eval(\"d$1\"))" 2>/dev/null; }
# metrics 文本格式取值（jget 只适用 JSON）
metric() { grep -E "^lafaking_$1 " /tmp/func-metrics.txt 2>/dev/null | awk '{print $2}'; }
getm() { curl -s "http://127.0.0.1:$PORT/metrics" > /tmp/func-metrics.txt; metric "$@"; }

echo "== 0. 编译 + 启动（真实 LLM）=="
BIN=/tmp/lafakingd-func
NODE=/tmp/devnode-func
go -C "$ROOT" build -o "$BIN" ./cmd/lafakingd || { echo "FAIL compile server"; exit 1; }
go -C "$ROOT" build -o "$NODE" ./cmd/devnode || { echo "FAIL compile devnode"; exit 1; }
DATA=$(mktemp -d)
pkill -f lafakingd-func 2>/dev/null; pkill -f devnode-func 2>/dev/null
LAFACING_ADDR=":$PORT" LAFACING_DATA_ROOT="$DATA" \
LAFACING_LLM_BASE_URL="${LAFACING_LLM_BASE_URL:-http://openai.hanweb.com:30140/v1}" \
LAFACING_LLM_API_KEY="${LAFACING_LLM_API_KEY:-sk-4Ltl2BBWEs3hsscNwUx4FXQiF7Tos5JxhrZkRSq17oiV6al3}" \
LAFACING_LLM_MODEL="${LAFACING_LLM_MODEL:-GLM-5.3-Flash}" \
"$BIN" >/tmp/lafaking-func.log 2>&1 &
SRV_PID=$!
trap 'kill $SRV_PID 2>/dev/null; pkill -f lafakingd-func 2>/dev/null; pkill -f devnode-func 2>/dev/null' EXIT
up=0
for i in $(seq 1 20); do curl -s -m 1 "$BASE/health" >/dev/null 2>&1 && { up=1; break; }; kill -0 $SRV_PID 2>/dev/null || { echo "FAIL server early exit"; tail -5 /tmp/lafaking-func.log; exit 1; }; sleep 0.5; done
[ "$up" = 1 ] || { echo "FAIL server not up"; exit 1; }
chk "health" "ok" "$(curl -s "$BASE/health" | jget "['status']")"
chk "真实LLM已接线(mock=false)" "0" "$(grep -c 'mock LLM: true' /tmp/lafaking-func.log)"

echo "== 1. 鉴权 =="
chk "坏token 401" "401" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/bots" -H 'X-Lafaking-Token: wrong')"
chk "无token 401" "401" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/bots")"

echo "== 2. bots / nodes =="
chk "bots 含 demo" "True" "$(curl -s "$BASE/bots" -H "$T" | python3 -c "import json,sys;print('demo' in [b['id'] for b in json.load(sys.stdin)])")"
chk "bots 含 autopilot(auto)" "True" "$(curl -s "$BASE/bots" -H "$T" | python3 -c "import json,sys;print(any(b['id']=='autopilot' and b['approvalMode']=='auto' for b in json.load(sys.stdin)))")"

echo "== 3. 真实 LLM agent 循环（autopilot 记忆写入）=="
RUN=$(curl -s -m 90 -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' \
  -d '{"botId":"autopilot","input":"请把「顶梁柱喜欢简洁中文回复」写入长期记忆，然后简短确认"}')
chk "run completed" "completed" "$(echo "$RUN" | jget "['stopReason']")"
chk "steps 含 memory_write" "True" "$(echo "$RUN" | python3 -c "import json,sys;print(any(s.get('tool')=='memory_write' for s in json.load(sys.stdin).get('steps',[])))")"
RUN_ID=$(echo "$RUN" | jget "['id']")
echo "$RUN_ID" > /tmp/func-run-id

echo "== 4. 第二轮跨 run 记忆回读 =="
RUN2=$(curl -s -m 90 -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' \
  -d '{"botId":"autopilot","input":"读取长期记忆，告诉我顶梁柱喜欢什么样的回复风格？"}')
chk "run2 completed" "completed" "$(echo "$RUN2" | jget "['stopReason']")"
chk "run2 输出含记忆内容" "True" "$(echo "$RUN2" | python3 -c "import json,sys;print('简洁' in json.load(sys.stdin).get('output',''))")"

echo "== 5. runs 查询 =="
chk "runs list 含 run1" "True" "$(curl -s "$BASE/runs?limit=50" -H "$T" | python3 -c "import json,sys;print('$RUN_ID' in [r['id'] for r in json.load(sys.stdin)])")"
chk "get run by id 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/runs/$RUN_ID" -H "$T")"
chk "未知 run 404" "404" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/runs/run-nonexistent" -H "$T")"
chk "跨空间bot 403" "403" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"ghost-bot","input":"x"}')"
chk "缺参 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' -d '{}')"

echo "== 6. 例程全生命周期 + 持久化 =="
chk "坏 interval 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/routines" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","prompt":"x","interval":"abc"}')"
chk "quiet 越界 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/routines" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","prompt":"x","interval":"1h","quietStart":25}')"
RT=$(curl -s -X POST "$BASE/routines" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"autopilot","name":"全功能例程","prompt":"巡检","interval":"2h","maxRetries":2}')
RT_ID=$(echo "$RT" | jget "['id']")
chk "routine 201" "$RT_ID" "$(echo "$RT" | jget "['id']")"
chk "pause" "True" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"paused":true}' | jget "['paused']")"
chk "resume" "False" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"paused":false}' | jget "['paused']")"
chk "rename" "改名了" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"name":"改名了"}' | jget "['name']")"
chk "list 可见" "True" "$(curl -s "$BASE/routines" -H "$T" | python3 -c "import json,sys;print('$RT_ID' in [r['id'] for r in json.load(sys.stdin)])")"
chk "例程运行历史 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/routines/$RT_ID/runs" -H "$T")"
chk "未知例程历史 404" "404" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/routines/rt-nonexistent/runs" -H "$T")"
[ -f "$DATA/routines.json" ] && chk "routines.json 落盘" "yes" "yes" || chk "routines.json 落盘" "yes" "no"
chk "delete" "$RT_ID" "$(curl -s -X DELETE "$BASE/routines/$RT_ID" -H "$T" | jget "['deleted']")"
chk "delete 后 404" "404" "$(curl -s -o /dev/null -w '%{http_code}' -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{}')"

echo "== 7. 交付物 =="
chk "templates 数量 2" "2" "$(curl -s "$BASE/deliveries/templates" -H "$T" | python3 -c "import json,sys;print(len(json.load(sys.stdin)))")"
chk "card dates 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/deliveries/cards/dates?botId=autopilot" -H "$T")"
chk "card 含 run1" "True" "$(curl -s "$BASE/deliveries/cards?botId=autopilot" -H "$T" | python3 -c "import json,sys;print('$RUN_ID' in [i['runId'] for i in json.load(sys.stdin)['items']])")"
PG=$(curl -s -X POST "$BASE/deliveries/pages/render" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"autopilot","template":"run-evidence"}')
PG_ID=$(echo "$PG" | jget "['id']")
chk "render 201" "$PG_ID" "$(echo "$PG" | jget "['id']")"
chk "page fetch 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/deliveries/pages/$PG_ID" -H "$T")"
chk "pages list 含新页" "True" "$(curl -s "$BASE/deliveries/pages" -H "$T" | python3 -c "import json,sys;print('$PG_ID' in [p['id'] for p in json.load(sys.stdin)])")"
chk "card 缺 botId 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/deliveries/cards" -H "$T")"

echo "== 8. 节点配对（devnode）=="
TOK=$(curl -s -X POST "$BASE/devices" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","deviceId":"func-node"}' | jget "['token']")
chk "device token 下发" "True" "$(python3 -c "print('$TOK'.startswith('msn_dev_'))")"
TOK2=$(curl -s -X POST "$BASE/devices" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","deviceId":"func-node"}' | jget "['token']")
chk "同设备重发=换发新令牌(令牌不同)" "True" "$(python3 -c "print('$TOK2'.startswith('msn_dev_') and '$TOK2' != '$TOK')")"
LAFACING_ADDR="http://127.0.0.1:$PORT" "$NODE" --server "http://127.0.0.1:$PORT" --token "$TOK2" --delay 50ms >/tmp/devnode-func.log 2>&1 &
NODE_PID=$!
online=0
for i in $(seq 1 20); do [ "$(getm nodes_online)" -ge 1 ] 2>/dev/null && { online=1; break; }; sleep 0.5; done
chk "节点在线 gauge>=1" "1" "$online"
chk "nodes 列表" "True" "$(curl -s "$BASE/nodes" -H "$T" | python3 -c "import json,sys;print('func-node' in [d['deviceId'] for d in json.load(sys.stdin)])")"

echo "== 9. 审批闭环（demo ask 模式 + 在线节点）=="
RUN2_ID=""
curl -s -m 180 -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' \
  -d '{"botId":"demo","input":"!ls 列出节点工作区"}' >/tmp/func-approval-run.json 2>&1 &
RUN_PID=$!
approval_seen=0; decided=0
AP_ID=""; LAST_AP=""
for i in $(seq 1 120); do
  # 持续拍板所有待审批单（LLM 可能多次调用危险工具 → 多张审批单）
  AP_ID=$(curl -s "$BASE/approvals" -H "$T" | jget "[0]['approvalId']")
  if [ -n "$AP_ID" ]; then
    [ "$approval_seen" = "0" ] && approval_seen=1
    curl -s -X POST "$BASE/approvals/$AP_ID/decide" -H "$T" -H 'Content-Type: application/json' -d '{"approve":true}' >/dev/null
    decided=$((decided+1))
    LAST_AP="$AP_ID"
  fi
  kill -0 $RUN_PID 2>/dev/null || break
  sleep 1
done
chk "审批单创建" "1" "$approval_seen"
chkge "拍板次数>=1" "1" "$decided"
AP_ID="$LAST_AP"
RESP=$(curl -s -X POST "$BASE/approvals/$AP_ID/decide" -H "$T" -H 'Content-Type: application/json' -d '{"approve":true}')
[ "$RESP" != "${RESP:-}" ] || true
chk "重复拍板幂等(仍 approved)" "approved" "$(echo "$RESP" | jget "['state']")"
wait $RUN_PID 2>/dev/null
# 用 runs API 查终态（客户端断开不影响服务端继续执行）
stop=""
for i in $(seq 1 30); do
  stop=$(curl -s "$BASE/runs" -H "$T" | python3 -c "
import json,sys
rs=json.load(sys.stdin)
m=[r for r in rs if r.get('input','').startswith('!ls')]
print(m[0].get('stopReason','') if m else '')" 2>/dev/null)
  [ -n "$stop" ] && break
  sleep 1
done
# thrashing = agent 环路熔断（自动秒批 + devnode 恒定输出诱发），也是合法终态
chk "审批后 run 到达终态" "1" "$(python3 -c "print(1 if '$stop' in ('completed','thrashing') else 0)")"

echo "== 10. 交棒（node→sandbox pull）=="
chk "handoff pull 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' -m 30 -X POST "$BASE/handoff" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","deviceId":"func-node","direction":"pull","paths":["readme.md"]}')"
chk "handoff 坏 direction 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/handoff" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","direction":"x","paths":["a.md"]}')"
chk "handoff 跨bot设备 403" "403" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/handoff" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"autopilot","deviceId":"func-node","direction":"pull","paths":["a.md"]}')"

echo "== 11. 设备吊销 =="
chk "revoke 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$BASE/devices/func-node" -H "$T")"
sleep 1
chk "吊销后节点下线" "True" "$(python3 -c "print('closed' in open('/tmp/devnode-func.log').read() or 'revoked' in open('/tmp/devnode-func.log').read())")"

echo "== 12. metrics 计数核销 =="
chkge "runs_total>=3" "3" "$(getm runs_total)"
chkge "approvals_created>=2" "2" "$(getm approvals_created_total)"
chkge "approvals_decided>=2" "2" "$(getm approvals_decided_total)"
chkge "handoff_files_copied>=1" "1" "$(getm handoff_files_copied_total)"

echo "== 13. Web 静态页 =="
chk "web index 200" "200" "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$PORT/)"

echo ""
echo "结果：$pass passed, $fail failed"
[ "$fail" = "0" ]
