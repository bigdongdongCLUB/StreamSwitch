#!/usr/bin/env bash
# CI：用 docker compose 部署指定镜像，执行 启动 → 注册首个管理员 → 推流（RTMP / RTMPS）→ 换证书 → 重建容器（数据与证书保留）
#     → 重置密码 → 面板升级提示 → 删除。也可在装有 Docker 的开发机上运行：packaging/ci-docker-test.sh streamswitch:local
set -euo pipefail
IMAGE=${1:?镜像名}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d "${TMPDIR:-/tmp}/ss-docker-test.XXXXXX")
H=http://127.0.0.1 P=51880 S=51443 R=1935 M=1936
cp "$ROOT/docker/docker-compose.yml" "$W/"
sed -e "s/^DB_PASS=.*/DB_PASS=$(openssl rand -hex 16)/" -e "s#^SS_IMAGE=.*#SS_IMAGE=$IMAGE#" "$ROOT/docker/.env.example" >"$W/.env"
cd "$W"
dc() { docker compose -p ss-docker-test "$@"; }
cleanup() { local rc=$?; [[ $rc == 0 ]] || dc logs --tail 80 app || true; dc down -v >/dev/null 2>&1 || true; rm -rf "$W"; exit $rc; }
trap cleanup EXIT
j() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
tls_subject() { openssl s_client -connect "127.0.0.1:$1" -servername localhost </dev/null 2>/dev/null | openssl x509 -noout -subject 2>/dev/null || true; }
wait_tls() { local i; for i in $(seq 1 20); do tls_subject "$1" | grep -q "$2" && return 0; sleep 0.5; done; echo "端口 $1 TLS 证书主题不含 $2：$(tls_subject "$1")"; return 1; }
wait_up() {
  local i; for i in $(seq 1 90); do curl -fsS --max-time 2 $H:$P/health 2>/dev/null | grep -q '"code":0' && return 0; sleep 2; done
  echo "后台未就绪"; return 1
}
push_and_play() { # $1=推流地址
  ffmpeg -hide_banner -loglevel error -re -f lavfi -i testsrc=size=320x240:rate=25 -f lavfi -i sine -t 20 \
    -c:v libx264 -preset ultrafast -g 25 -c:a aac -f flv "$1" &
  sleep 8
  local pt n
  pt=$(curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' $H:$P/api/v1/tokens -d "{\"stream_id\":$SID,\"expire_sec\":600}" | j 'd["data"]["token"]')
  n=$(curl -s --max-time 4 -o /dev/null -w '%{size_download}' "$H:$P/live/ci01.live.flv?token=$pt" || true)
  echo "flv bytes: $n"; wait || true
  test "${n:-0}" -gt 10000
}
step() { echo; echo "::group::$*"; }
end() { echo "::endgroup::"; }

step "1. 启动"
dc up -d
wait_up
dc exec -T app sh -ec '
  test ! -S /var/run/docker.sock
  if grep -qs . /proc/net/if_inet6; then
    grep -qx "listen_ip=::" /opt/streamswitch/zlm/conf/config.ini
    curl -gfsS --noproxy "*" "http://[::1]:$HTTP_PORT/health" | grep -q version
  else
    grep -qx "listen_ip=0.0.0.0" /opt/streamswitch/zlm/conf/config.ini
    ! grep -Fq "listen [::]" /data/nginx/streamswitch.conf
  fi
'
dc logs app | tee /tmp/ss-docker-app.log | tail -n 20
grep -q "RTMPS 端口 $M TLS 握手正常" /tmp/ss-docker-app.log
end

step "2. 注册首个超级管理员 + 创建流"
curl -fsS $H:$P/api/v1/setup/status | grep -q '"need_setup":true'
TOKEN=$(curl -fsS -X POST $H:$P/api/v1/setup -H 'Content-Type: application/json' -d '{"username":"boss","password":"Passw0rd!x"}' | j 'd["data"]["token"]')
SID=$(curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' $H:$P/api/v1/streams -d '{"name":"ci","app":"live","stream":"ci01"}' | j 'd["data"]["stream"]["id"]')
KEY=$(curl -fsS -H "Authorization: Bearer $TOKEN" $H:$P/api/v1/streams/$SID/info | j 'd["data"]["push_key"]')
end

step "3. RTMP / RTMPS 推流 + HTTP-FLV 播放"
push_and_play "rtmp://127.0.0.1:$R/live/ci01?key=$KEY"
wait_tls $M 'StreamSwitch'
push_and_play "rtmps://127.0.0.1:$M/live/ci01?key=$KEY"
end

step "4. 后台应用证书：HTTPS 与 RTMPS 同时生效"
openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=docker-ci.test" -addext "subjectAltName=DNS:docker-ci.test" \
  -keyout "$W/key.pem" -out "$W/cert.pem" 2>/dev/null
python3 -c 'import json,sys; print(json.dumps({"name":"docker-ci.test","fullchain":open(sys.argv[1]).read(),"privkey":open(sys.argv[2]).read(),"apply":True}))' "$W/cert.pem" "$W/key.pem" \
  | curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' $H:$P/api/v1/certs -d @- | grep -q '"code":0'
wait_tls $M 'docker-ci.test'
wait_tls $S 'docker-ci.test'
end

step "5. 重建容器（相当于升级镜像）：账号、流、证书保留"
dc up -d --force-recreate app
wait_up
wait_tls $M 'docker-ci.test'
wait_tls $S 'docker-ci.test'
TOKEN=$(curl -fsS -X POST $H:$P/api/v1/auth/login -H 'Content-Type: application/json' -d '{"username":"boss","password":"Passw0rd!x"}' | j 'd["data"]["token"]')
curl -fsS -H "Authorization: Bearer $TOKEN" $H:$P/api/v1/streams | grep -q ci01
push_and_play "rtmps://127.0.0.1:$M/live/ci01?key=$KEY"
end

step "6. 重置密码 + 面板升级提示"
dc exec -T -e SS_RESET_USER=boss -e SS_RESET_PASSWORD=NewPassw0rd app streamswitch reset-password
curl -fsS -X POST $H:$P/api/v1/auth/login -H 'Content-Type: application/json' -d '{"username":"boss","password":"NewPassw0rd"}' | grep -q '"token"'
TOKEN=$(curl -fsS -X POST $H:$P/api/v1/auth/login -H 'Content-Type: application/json' -d '{"username":"boss","password":"NewPassw0rd"}' | j 'd["data"]["token"]')
curl -fsS -H "Authorization: Bearer $TOKEN" $H:$P/api/v1/system/upgrade/check | j 'd["data"]["docker"] and not d["data"]["supported"] and "Updater" in d["data"]["reason"]' | grep -qx True
end
echo "Docker 部署测试全部通过"
