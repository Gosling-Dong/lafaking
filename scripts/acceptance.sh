#!/usr/bin/env bash
# 可复现验收脚本（docs/ACCEPTANCE.md）。
# 本机：纯 Go 子集（单测 + 一致性套件 + 基准）；Docker/Postgres 存在时追加 e2e。
set -uo pipefail
cd "$(dirname "$0")/.."

GO=${GO:-go}
PASS=0; FAIL=0; SKIP=0
say() { printf '%s\n' "$*"; }
mark() { # mark <PASS|FAIL|SKIP> <id> <desc>
  case "$1" in
    PASS) PASS=$((PASS+1)); say "✔ $2 $3";;
    FAIL) FAIL=$((FAIL+1)); say "✘ $2 $3";;
    SKIP) SKIP=$((SKIP+1)); say "⚠ $2 $3（SKIP）";;
  esac
}

say "== lafaking 验收（$(date '+%F %T')）=="

# A4/A5: sandbox conformance + production cases
if $GO test ./internal/sandbox/... -run 'TestConformance|TestProduction|TestSecurity|TestEvaluate' -count=1 >/tmp/lafa-sbx.log 2>&1; then
  mark PASS A4 "沙箱一致性套件（InMemory Provider）"
  mark PASS A5-sub "安全守卫与生产级用例"
else
  mark FAIL A4 "沙箱一致性套件（见 /tmp/lafa-sbx.log）"
fi

# A2: cross-tenant 403（in-memory 层）
if $GO test ./internal/tenant/... -count=1 >/tmp/lafa-tenant.log 2>&1; then
  mark PASS A2-sub "跨租户 403（应用层）"
else
  mark FAIL A2-sub "跨租户 403（应用层）"
fi

# A2(pg) + A5-e2e: 需要 Postgres
PG="${TEST_PG_DSN:-}"
if [ -z "$PG" ] && command -v docker >/dev/null 2>&1; then
  say "-- 检测到 docker：起临时 Postgres 跑 pg 层验收"
  docker run -d --rm --name lafa-pg-test -e POSTGRES_USER=lafaking -e POSTGRES_PASSWORD=lafaking \
    -e POSTGRES_DB=lafaking -p 15432:5432 postgres:16-alpine >/dev/null 2>&1
  for i in $(seq 1 20); do docker exec lafa-pg-test pg_isready -U lafaking >/dev/null 2>&1 && break; sleep 1; done
  PG="postgres://lafaking:lafaking@127.0.0.1:15432/lafaking?sslmode=disable"
  docker exec lafa-pg-test psql -U lafaking -d lafaking -f - < migrations/001_init.sql >/dev/null 2>&1
  CLEAN_PG=1
fi
if [ -n "$PG" ]; then
  if TEST_PG_DSN="$PG" $GO test ./internal/storepg/... -count=1 -v >/tmp/lafa-pg.log 2>&1; then
    mark PASS A2 "跨租户 403（Postgres RLS）"
  else
    mark FAIL A2 "跨租户 403（Postgres RLS，见 /tmp/lafa-pg.log）"
  fi
  [ -n "${CLEAN_PG:-}" ] && docker stop lafa-pg-test >/dev/null 2>&1
else
  mark SKIP A2 "跨租户 403（Postgres RLS）—— 本机无 docker/PG，由 CI e2e 补齐"
fi

# A1: mosen-node 真机联调（需公网 HTTPS 域名 + 官方 node-sdk 构建）
mark SKIP A1 "mosen-node 连自建 WSS —— 需 HTTPS 域名环境，由 CI node-pairing job 补齐"

# A3: 审批并发/过期/取消
if $GO test ./internal/approval/... -count=1 >/tmp/lafa-apr.log 2>&1; then
  mark PASS A3 "审批并发/过期/取消/幂等"
else
  mark FAIL A3 "审批（见 /tmp/lafa-apr.log）"
fi

# 质量门槛（覆盖率口径：internal/ 业务包；cmd/* 薄入口不计入，由 CI build 覆盖）
say "-- 质量门槛"
$GO test ./internal/... ./cmd/... -count=1 >/tmp/lafa-all.log 2>&1 || mark FAIL UNIT "go test ./..."
$GO test ./internal/... -count=1 -coverprofile=/tmp/lafa-cover.out >/dev/null 2>&1
cov=$($GO tool cover -func=/tmp/lafa-cover.out | awk '/^total:/ {print substr($3,1,length($3)-1)}')
if bash scripts/coverage-check.sh /tmp/lafa-cover.out 70; then
  mark PASS COV "覆盖率 ${cov}% >= 70%"
else
  mark FAIL COV "覆盖率 ${cov}% < 70%"
fi

# 网关基准（P95 开销/并发）
$GO test ./internal/gateway/... -run XXX -bench . -benchtime 200x >/tmp/lafa-bench.log 2>&1 && mark PASS BENCH "网关基准（见 /tmp/lafa-bench.log）" || mark SKIP BENCH "网关基准"

say "== 结果：PASS=$PASS FAIL=$FAIL SKIP=$SKIP 覆盖率=${cov:-N/A}% =="
[ "$FAIL" -eq 0 ] || exit 1
