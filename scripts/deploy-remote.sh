#!/usr/bin/env bash
# deploy-remote.sh — 192.168.0.181 一键部署（主机可达后执行）
# 前置：本机 PATH 有 go（~/.local/go23/bin）、expect、ssh/scp；目标机 systemd
# 用法：bash scripts/deploy-remote.sh
set -euo pipefail

HOST=192.168.0.181
USER=root
PASS='hanweb@123456'   # 仅用于内网部署；如已换发钥请改用 ssh key
APP_DIR=/opt/lafaking
PG_DSN='postgres://lafaking:lafaking123@127.0.0.1:5432/lafaking?sslmode=disable'
LLM_BASE_URL='http://openai.hanweb.com:30140/v1'
LLM_API_KEY='sk-4Ltl2BBWEs3hsscNwUx4FXQiF7Tos5JxhrZkRSq17oiV6al3'
LLM_MODEL='GLM-5.3-Flash'
PORT=8090

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$HOME/.local/go23/bin:$PATH"
export GOPROXY=https://goproxy.cn,direct

# 生成 expect 会话脚本（自包含，不依赖外部文件）
RUN_EXP=$(mktemp /tmp/lafaking-ssh-run.XXXX.exp)
PUT_EXP=$(mktemp /tmp/lafaking-ssh-put.XXXX.exp)
cat > "$RUN_EXP" <<EXP
#!/usr/bin/expect -f
set timeout 60
set cmd [lindex \$argv 0]
spawn ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null $USER@$HOST \$cmd
expect { "password:" { send "$PASS\r"; exp_continue } "Password:" { send "$PASS\r"; exp_continue } eof }
catch wait result; exit [lindex \$result 3]
EXP
cat > "$PUT_EXP" <<EXP
#!/usr/bin/expect -f
set timeout 180
set lf [lindex \$argv 0]
set rp [lindex \$argv 1]
spawn scp -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \$lf $USER@$HOST:\$rp
expect { "password:" { send "$PASS\r"; exp_continue } "Password:" { send "$PASS\r"; exp_continue } eof }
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

echo "== 3/6 依赖服务 =="
sshrun "systemctl is-active redis || systemctl enable --now redis; systemctl is-active postgresql || systemctl enable --now postgresql"

echo "== 4/6 数据库迁移（幂等） =="
sshput "$ROOT/migrations/001_init.sql" /tmp/001_init.sql
sshput "$ROOT/migrations/002_server_records.sql" /tmp/002.sql
sshrun "PGPASSWORD=lafaking123 psql -h 127.0.0.1 -U lafaking -d lafaking \
  -c 'CREATE EXTENSION IF NOT EXISTS pgcrypto' >/dev/null 2>&1 || true
PGPASSWORD=lafaking123 psql -h 127.0.0.1 -U lafaking -d lafaking -f /tmp/001_init.sql
PGPASSWORD=lafaking123 psql -h 127.0.0.1 -U lafaking -d lafaking -f /tmp/002.sql
rm -f /tmp/001_init.sql /tmp/002.sql"

echo "== 5/6 上传并配置 =="
sshrun "systemctl stop lafakingd 2>/dev/null || true; mkdir -p $APP_DIR"
sshput /tmp/lafakingd-linux-amd64 "$APP_DIR/lafakingd"
sshrun "printf 'LAFACING_ADDR=:%s\nLAFACING_DATA_ROOT=%s/data\nLAFACING_REDIS_ADDR=127.0.0.1:6379\nLAFACING_PG_DSN=%s\nLAFACING_LLM_BASE_URL=%s\nLAFACING_LLM_API_KEY=%s\nLAFACING_LLM_MODEL=%s\nLAFACING_SANDBOX=docker\nLAFACING_SANDBOX_IMAGE=alpine:3.19\n' \
  '$PORT' '$APP_DIR' '$PG_DSN' '$LLM_BASE_URL' '$LLM_API_KEY' '$LLM_MODEL' > $APP_DIR/lafaking.env
chmod 600 $APP_DIR/lafaking.env && chmod +x $APP_DIR/lafakingd
printf '[Unit]\nDescription=lafaking orchestration server\nAfter=network.target postgresql.service redis.service\n\n[Service]\nEnvironmentFile=%s/lafaking.env\nExecStart=%s/lafakingd\nRestart=always\nRestartSec=3\nWorkingDirectory=%s\n\n[Install]\nWantedBy=multi-user.target\n' \
  '$APP_DIR' '$APP_DIR' '$APP_DIR' > /etc/systemd/system/lafakingd.service
systemctl daemon-reload && systemctl restart lafakingd && sleep 2 && systemctl is-active lafakingd"

echo "== 6/6 验证 =="
sshrun "journalctl -u lafakingd -n 5 --no-pager | grep -E 'listening|lease store|durable|restored'
curl -s -m 5 http://127.0.0.1:$PORT/api/v1/health"
echo "部署完成：http://$HOST:$PORT"
rm -f "$RUN_EXP" "$PUT_EXP"
