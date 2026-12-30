#!/usr/bin/env bash
# deploy-remote.sh — lafaking 一键远程部署（编译/迁移/上传/env/systemd/验证自包含，幂等）
# 前置：本机 PATH 有 go（~/.local/go23/bin）、expect、ssh/scp；目标机 systemd
# 用法：bash scripts/deploy-remote.sh [host] [port]
#   环境变量可覆盖：DEPLOY_HOST DEPLOY_PORT DEPLOY_USER DEPLOY_PASS
set -euo pipefail

HOST="${1:-${DEPLOY_HOST:-192.168.0.181}}"
PORT="${2:-${DEPLOY_PORT:-8090}}"
USER="${DEPLOY_USER:-root}"
PASS="${DEPLOY_PASS:-hanweb@123456}"   # 仅用于内网部署；如已换发钥请改用 ssh key
APP_DIR="${DEPLOY_APP_DIR:-/opt/lafaking}"
PG_DSN='postgres://lafaking_app:app123@127.0.0.1:5432/lafaking?sslmode=disable'  # 非特权应用角色（RLS 生效）
LLM_BASE_URL='http://openai.hanweb.com:30140/v1'
LLM_API_KEY='sk-4Ltl2BBWEs3hsscNwUx4FXQiF7Tos5JxhrZkRSq17oiV6al3'
LLM_MODEL='GLM-5.3-Flash'
PORT=8090

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$HOME/.local/go23/bin:$PATH"
export GOPROXY=https://goproxy.cn,direct

# 生成 expect 会话脚本（自包含，不依赖外部文件）
RUN_EXP="/tmp/lafaking-ssh-run.$$.exp"
PUT_EXP="/tmp/lafaking-ssh-put.$$.exp"
cat > "$RUN_EXP" <<EXP
#!/usr/bin/expect -f
set timeout 120
set cmd [lindex \$argv 0]
spawn ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null $USER@$HOST \$cmd
expect {
  "password:" { send "$PASS\r"; exp_continue }
  "Password:" { send "$PASS\r"; exp_continue }
  timeout { puts "EXPECT_TIMEOUT: remote command did not finish"; exit 4 }
  eof
}
catch wait result; exit [lindex \$result 3]
EXP
cat > "$PUT_EXP" <<EXP
#!/usr/bin/expect -f
set timeout 300
set lf [lindex \$argv 0]
set rp [lindex \$argv 1]
spawn scp -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \$lf $USER@$HOST:\$rp
expect {
  "password:" { send "$PASS\r"; exp_continue }
  "Password:" { send "$PASS\r"; exp_continue }
  timeout { puts "EXPECT_TIMEOUT: scp did not finish"; exit 4 }
  eof
}
catch wait result; exit [lindex \$result 3]
EXP

sshrun() { expect "$RUN_EXP" "$1"; }
sshput() { expect "$PUT_EXP" "$1" "$2"; }

echo "== 1/6 连通性检查 =="
ping -c 2 -t 3 "$HOST" >/dev/null || { echo "host $HOST unreachable"; exit 1; }
nc -z -G 3 "$HOST" 22 || { echo "ssh port closed"; exit 1; }

echo "== 2/6 交叉编译 =="
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -o /tmp/lafakingd-linux-amd64 ./cmd/lafakingd )

echo "== 3-4/6 依赖服务 + 数据库迁移（内层脚本，免引号嵌套） =="
cat > /tmp/lafaking-inner.sh <<'INNER'
#!/usr/bin/env bash
set -uo pipefail
APP_DIR="__APP_DIR__"
echo "-- 依赖服务 --"
systemctl is-active redis >/dev/null 2>&1 || systemctl enable --now redis >/dev/null 2>&1 || true
systemctl is-active postgresql >/dev/null 2>&1 || systemctl enable --now postgresql >/dev/null 2>&1 || true
if ! command -v redis-server >/dev/null 2>&1 && ! systemctl is-active redis >/dev/null 2>&1 && command -v docker >/dev/null 2>&1; then
  docker inspect lafaking-redis >/dev/null 2>&1 || docker run -d --name lafaking-redis --restart=always \
    -p 127.0.0.1:6379:6379 -v lafaking-redis-data:/data redis:7-alpine >/dev/null || true
  sleep 1
fi
if ! command -v psql >/dev/null 2>&1 && ! systemctl is-active postgresql >/dev/null 2>&1 && command -v docker >/dev/null 2>&1; then
  docker inspect lafaking-pg >/dev/null 2>&1 || docker run -d --name lafaking-pg --restart=always \
    -p 127.0.0.1:5432:5432 -v lafaking-pg-data:/var/lib/postgresql/data \
    -e POSTGRES_USER=lafaking -e POSTGRES_PASSWORD=lafaking123 -e POSTGRES_DB=lafaking \
    postgres:16-alpine >/dev/null || true
  for i in $(seq 1 30); do docker exec lafaking-pg pg_isready -U lafaking >/dev/null 2>&1 && break; sleep 1; done
fi

echo "-- psql 通道选择 --"
if command -v psql >/dev/null 2>&1; then
  SQLF() { PGPASSWORD=lafaking123 psql -h 127.0.0.1 -U lafaking -d lafaking -f "$1"; }   # SQL 文件（host 直连）
  SQLC() { PGPASSWORD=lafaking123 psql -h 127.0.0.1 -U lafaking -d lafaking -c "$1"; }   # 单条 SQL
else
  SQLF() { docker exec -i lafaking-pg psql -U lafaking -d lafaking < "$1"; }             # SQL 文件（stdin 进容器）
  SQLC() { docker exec lafaking-pg psql -U lafaking -d lafaking -c "$1"; }
fi

echo "-- 迁移（幂等） --"
SQLC 'CREATE EXTENSION IF NOT EXISTS pgcrypto' 2>/dev/null || true
SQLF /tmp/001_init.sql || { echo 'FAIL migration 001'; exit 1; }
SQLF /tmp/002.sql || { echo 'FAIL migration 002'; exit 1; }

echo "-- 非特权应用角色（超级用户绕过 RLS） --"
SQLC "CREATE ROLE lafaking_app LOGIN PASSWORD 'app123'" 2>/dev/null || echo "(role 已存在)"
SQLC 'GRANT USAGE ON SCHEMA public TO lafaking_app'
SQLC 'GRANT ALL ON ALL TABLES IN SCHEMA public TO lafaking_app'
SQLC 'GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO lafaking_app'
SQLC 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO lafaking_app'
SQLC 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON SEQUENCES TO lafaking_app'
rm -f /tmp/001_init.sql /tmp/002.sql
echo 'INNER_OK'
INNER
sed -i '' "s|__APP_DIR__|$APP_DIR|" /tmp/lafaking-inner.sh 2>/dev/null || sed -i "s|__APP_DIR__|$APP_DIR|" /tmp/lafaking-inner.sh
sshput "$ROOT/migrations/001_init.sql" /tmp/001_init.sql
sshput "$ROOT/migrations/002_server_records.sql" /tmp/002.sql
sshput /tmp/lafaking-inner.sh /tmp/lafaking-inner.sh
sshrun "bash /tmp/lafaking-inner.sh"

echo "== 5/6 上传二进制并配置 =="
sshrun "systemctl stop lafakingd 2>/dev/null; mkdir -p $APP_DIR/web; echo STOP_OK"
sshput /tmp/lafakingd-linux-amd64 "$APP_DIR/lafakingd"
# Web 控制台静态文件（不传则 `GET /` 404；WorkingDirectory=$APP_DIR 下找 web/）
sshput "$ROOT/web/index.html" "$APP_DIR/web/index.html"

cat > /tmp/lafaking-inner2.sh <<INNER2
#!/usr/bin/env bash
set -uo pipefail
APP_DIR="$APP_DIR"
PORT="$PORT"
PG_DSN="$PG_DSN"
LLM_BASE_URL="$LLM_BASE_URL"
LLM_API_KEY="$LLM_API_KEY"
LLM_MODEL="$LLM_MODEL"

chmod 600 /opt/lafaking/lafaking.env 2>/dev/null || true
cat > \$APP_DIR/lafaking.env <<ENV
LAFACING_ADDR=:\$PORT
LAFACING_DATA_ROOT=\$APP_DIR/data
LAFACING_REDIS_ADDR=127.0.0.1:6379
LAFACING_PG_DSN=\$PG_DSN
LAFACING_LLM_BASE_URL=\$LLM_BASE_URL
LAFACING_LLM_API_KEY=\$LLM_API_KEY
LAFACING_LLM_MODEL=\$LLM_MODEL
LAFACING_SANDBOX=docker
LAFACING_SANDBOX_IMAGE=alpine:3.19
ENV
chmod 600 \$APP_DIR/lafaking.env && chmod +x \$APP_DIR/lafakingd

cat > /etc/systemd/system/lafakingd.service <<UNIT
[Unit]
Description=lafaking orchestration server
After=network.target docker.service

[Service]
EnvironmentFile=\$APP_DIR/lafaking.env
ExecStart=\$APP_DIR/lafakingd
Restart=always
RestartSec=3
WorkingDirectory=\$APP_DIR

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload && systemctl restart lafakingd && sleep 2 && systemctl is-active lafakingd
INNER2
sshput /tmp/lafaking-inner2.sh /tmp/lafaking-inner2.sh
sshrun "bash /tmp/lafaking-inner2.sh"

echo "== 6/6 验证 =="
sshrun "journalctl -u lafakingd -n 8 --no-pager | grep -E 'listening|lease store|durable|restored'; curl -s -m 5 http://127.0.0.1:$PORT/api/v1/health; echo; echo VERIFY_END"
echo "部署完成：http://$HOST:$PORT"
rm -f "$RUN_EXP" "$PUT_EXP" /tmp/lafaking-inner.sh /tmp/lafaking-inner2.sh
