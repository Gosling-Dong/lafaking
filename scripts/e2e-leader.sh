#!/usr/bin/env bash
# e2e-leader.sh — 多副本选主端到端验证（需 Redis）：
#   1. 双实例共享 Redis 锁（lease:scheduler）
#   2. A 当选 → A 触发例程、B 备用零触发
#   3. 杀 A → B 在 TTL 过期后接管，开始触发
# 用法：bash scripts/e2e-leader.sh [basePort]   （默认 Redis 127.0.0.1:6379）
set -uo pipefail
BASE_PORT="${1:-18300}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$HOME/.local/go23/bin:$PATH"
REDIS="${LAFACING_REDIS_ADDR:-127.0.0.1:6379}"
T='X-Lafaking-Token: dev-root'

pass=0; fail=0
chk() { if [ "$2" = "$3" ]; then echo "PASS $1"; pass=$((pass+1)); else echo "FAIL $1: want=$2 got=$3"; fail=$((fail+1)); fi; }
mval() { curl -s -m 2 "http://127.0.0.1:$2/metrics" | grep -E "^lafaking_$1 " | awk '{print $2}'; }

# redis 可达性（不可达则跳过而非失败）
if ! redis-cli -h "${REDIS%%:*}" -p "${REDIS##*:}" ping >/dev/null 2>&1; then
  echo "SKIP: redis unreachable at $REDIS (此 e2e 需要 Redis；CI e2e-leader job 提供)"
  exit 0
fi

echo "== 编译 =="
BIN=/tmp/lafakingd-leader
go -C "$ROOT" build -o "$BIN" ./cmd/lafakingd || exit 1
pkill -f lafakingd-leader 2>/dev/null
redis-cli -h "${REDIS%%:*}" -p "${REDIS##*:}" DEL lease:scheduler >/dev/null

PA=$((BASE_PORT)); PB=$((BASE_PORT+1))
DA=$(mktemp -d); DB=$(mktemp -d)
echo "== 启动双实例（tick=2s）=="
LAFACING_ADDR=":$PA" LAFACING_DATA_ROOT="$DA" LAFACING_REDIS_ADDR="$REDIS" LAFACING_ROUTINE_TICK_SEC=2 "$BIN" >/tmp/leader-a.log 2>&1 &
PID_A=$!
LAFACING_ADDR=":$PB" LAFACING_DATA_ROOT="$DB" LAFACING_REDIS_ADDR="$REDIS" LAFACING_ROUTINE_TICK_SEC=2 "$BIN" >/tmp/leader-b.log 2>&1 &
PID_B=$!
trap 'kill $PID_A $PID_B 2>/dev/null; pkill -f lafakingd-leader 2>/dev/null' EXIT
for port in $PA $PB; do
  for i in $(seq 1 20); do curl -s -m 1 "http://127.0.0.1:$port/api/v1/health" >/dev/null 2>&1 && break; sleep 0.5; done
done
curl -s "http://127.0.0.1:$PA/api/v1/health" >/dev/null || { echo "FAIL A not up"; exit 1; }
curl -s "http://127.0.0.1:$PB/api/v1/health" >/dev/null || { echo "FAIL B not up"; exit 1; }

echo "== 两实例各建同一例程（interval 1s，tick 2s → 每 tick 触发）=="
for port in $PA $PB; do
  curl -s -X POST "http://127.0.0.1:$port/api/v1/routines" -H "$T" -H 'Content-Type: application/json' \
    -d '{"botId":"demo","name":"选主e2e","prompt":"noop","interval":"1s"}' >/dev/null
done

echo "== 阶段1：A 应为 leader（A 触发，B 零触发）=="
sleep 10
A_FIRES=$(mval routine_fires_total $PA)
B_FIRES=$(mval routine_fires_total $PB)
chkge() { if python3 -c "import sys;sys.exit(0 if int('$3')>=int('$2') else 1)" 2>/dev/null; then echo "PASS $1 (got=$3)"; pass=$((pass+1)); else echo "FAIL $1: want>=$2 got=$3"; fail=$((fail+1)); fi; }
chkge "A 例程触发>=2" "2" "${A_FIRES:-0}"
chkge "B 例程触发=0" "0" "${B_FIRES:-0}"
python3 -c "import sys;sys.exit(0 if int('${B_FIRES:-0}')==0 else 1)" \
  && { echo "PASS B 备用零触发"; pass=$((pass+1)); } \
  || { echo "FAIL B 备用零触发: got=$B_FIRES"; fail=$((fail+1)); }

echo "== 阶段2：杀 A → B 在 TTL(30s) 过期后接管 =="
kill $PID_A 2>/dev/null; wait $PID_A 2>/dev/null
takeover=0
for i in $(seq 1 30); do   # 最多 60s（TTL 30s + tick 2s 余量）
  BF=$(mval routine_fires_total $PB)
  [ "${BF:-0}" -ge 1 ] 2>/dev/null && { takeover=1; break; }
  sleep 2
done
chk "B 接管并触发例程" "1" "$takeover"

echo ""
echo "结果：$pass passed, $fail failed"
[ "$fail" = "0" ]
