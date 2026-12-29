#!/usr/bin/env bash
# smoke.sh — lafakingd 功能冒烟：起服务（内存模式）跑完整 API 链路。
# 用法：bash scripts/smoke.sh [port]
set -euo pipefail
PORT="${1:-18099}"
BASE="http://127.0.0.1:$PORT/api/v1"
T='X-Lafaking-Token: dev-root'
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$HOME/.local/go23/bin:$PATH"

pass=0; fail=0
chk() { # chk <name> <want> <got>
  if [ "$2" = "$3" ]; then echo "PASS $1"; pass=$((pass+1)); else echo "FAIL $1: want=$2 got=$3"; fail=$((fail+1)); fi
}
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print(eval(\"d$1\"))" 2>/dev/null; }

echo "== 编译 + 启动 lafakingd（内存模式）=="
BIN=/tmp/lafakingd-smoke
(cd "$ROOT" && go build -o "$BIN" ./cmd/lafakingd) || { echo "FAIL compile"; exit 1; }
DATA=$(mktemp -d)
pkill -f lafakingd-smoke 2>/dev/null || true
LAFACING_ADDR=":$PORT" LAFACING_DATA_ROOT="$DATA" "$BIN" >/tmp/lafaking-smoke.log 2>&1 &
SRV_PID=$!
trap 'kill "$SRV_PID" 2>/dev/null; pkill -f lafakingd-smoke 2>/dev/null || true' EXIT
up=0
for i in $(seq 1 20); do
  if curl -s -m 1 "$BASE/health" >/dev/null 2>&1; then up=1; break; fi
  kill -0 "$SRV_PID" 2>/dev/null || { echo "FAIL server exited early (see /tmp/lafaking-smoke.log)"; exit 1; }
  sleep 0.5
done
[ "$up" = "1" ] || { echo "FAIL server did not come up"; exit 1; }
chk "health" "ok" "$(curl -s "$BASE/health" | jget "['status']")"

echo "== run 链路（mock LLM → 卡片）=="
RUN=$(curl -s -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","input":"冒烟巡检"}')
chk "run stopReason" "completed" "$(echo "$RUN" | jget "['stopReason']")"
RUN_ID=$(echo "$RUN" | jget "['id']")
chk "card item count>=1" "True" "$(curl -s "$BASE/deliveries/cards?botId=demo" -H "$T" | python3 -c "import json,sys;print(len(json.load(sys.stdin)['items'])>=1)")"
chk "runs list contains" "True" "$(curl -s "$BASE/runs?limit=50" -H "$T" | python3 -c "import json,sys;print('$RUN_ID' in [r['id'] for r in json.load(sys.stdin)])")"
chk "get run by id" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/runs/$RUN_ID" -H "$T")"

echo "== 例程生命周期 =="
RT=$(curl -s -X POST "$BASE/routines" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","name":"冒烟例程","prompt":"x","interval":"1h"}')
RT_ID=$(echo "$RT" | jget "['id']")
chk "routine created" "$RT_ID" "$(echo "$RT" | jget "['id']")"
chk "routine pause" "True" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"paused":true}' | jget "['paused']")"
chk "routine resume" "False" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"paused":false}' | jget "['paused']")"
chk "routine rename" "改名" "$(curl -s -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{"name":"改名"}' | jget "['name']")"
chk "routine delete" "$RT_ID" "$(curl -s -X DELETE "$BASE/routines/$RT_ID" -H "$T" | jget "['deleted']")"
chk "routine 404 after delete" "404" "$(curl -s -o /dev/null -w '%{http_code}' -X PATCH "$BASE/routines/$RT_ID" -H "$T" -H 'Content-Type: application/json' -d '{}')"

echo "== 交付物：模板渲染 =="
chk "templates count" "2" "$(curl -s "$BASE/deliveries/templates" -H "$T" | python3 -c "import json,sys;print(len(json.load(sys.stdin)))")"
PG=$(curl -s -X POST "$BASE/deliveries/pages/render" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","template":"daily-inspection"}')
chk "render page 201" "201" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/deliveries/pages/render" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","template":"daily-inspection"}')"
PG_ID=$(echo "$PG" | jget "['id']")
chk "page html fetch" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/deliveries/pages/$PG_ID" -H "$T")"
chk "page contains report" "True" "$(curl -s "$BASE/deliveries/pages/$PG_ID" -H "$T" | grep -c '巡检日报' | python3 -c "print(int(input())>0)")"

echo "== 审批 + 租约互斥 =="
# demo bot 是 ask 模式：!ls 触发 node_execute 审批；无节点时 hook 报错但流程走通
chk "handoff no device 422" "422" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/handoff" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","direction":"pull","paths":["a.md"]}')"
chk "handoff bad direction 400" "400" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/handoff" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"demo","direction":"x","paths":["a.md"]}')"
chk "cross-space run 403" "403" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/runs" -H "$T" -H 'Content-Type: application/json' -d '{"botId":"ghost-bot","input":"x"}')"
chk "metrics endpoint" "200" "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$PORT/metrics)"
chk "metrics runs_total>=1" "True" "$(curl -s http://127.0.0.1:$PORT/metrics | python3 -c "import sys; print(any(l.startswith('lafaking_runs_total ') and int(l.split()[1])>=1 for l in sys.stdin))")"

echo ""
echo "结果：$pass passed, $fail failed"
[ "$fail" = "0" ]
