#!/usr/bin/env bash
# StreamSwitch 容器入口：按环境变量生成配置（复用 install.sh 的生成函数，与一键安装完全一致），
# 再依次启动 ZLMediaKit、后端 livems 与 Nginx。任一进程退出则容器退出，由 Docker 的 restart 策略拉起。
# 每次启动都会重新生成配置：改端口只需修改 .env 后执行 docker compose up -d。
set -Eeo pipefail
export SS_DOCKER=1
export INSTALL_DIR=/opt/streamswitch
SS_SOURCE_ONLY=1 . "$INSTALL_DIR/install.sh"
trap 'echo "${C_R} ✘ 容器启动失败（第 $LINENO 行）${C_0}" >&2' ERR
trap - EXIT
PKG_DIR=$INSTALL_DIR
NGX_CONF=$INSTALL_DIR/nginx/streamswitch.conf   # 站点配置放在数据卷：后台应用的证书在重建容器后保留

install -d -m 700 /data/certs
install -d -m 755 /data/nginx
install -d -m 750 /data/app /data/app/studio/videos /data/app/studio/logos /data/app/hls_key /data/app/hls_cache

# ----------------------------------------------------------------------------- 参数
: "${HTTP_PORT:=51880}" "${HTTPS_PORT:=51443}" "${RTMP_PORT:=1935}" "${RTMPS_PORT:=1936}" "${RTSP_PORT:=554}"
: "${APP_PORT:=18090}" "${ZLM_HTTP_PORT:=18080}"
: "${DB_HOST:=mysql}" "${DB_PORT:=3306}" "${DB_NAME:=streamswitch}" "${DB_USER:=streamswitch}"
: "${REDIS_HOST:=redis}" "${REDIS_PORT:=6379}" "${REDIS_PASS:=}"
DB_SERVICE=mysql
[[ -n ${DB_PASS:-} ]] || die "未设置 DB_PASS（数据库密码），请在 .env 中填写"
for v in HTTP_PORT HTTPS_PORT RTMP_PORT RTMPS_PORT RTSP_PORT APP_PORT ZLM_HTTP_PORT; do
  [[ ${!v} =~ ^[0-9]+$ ]] && (( ${!v} <= 65535 )) || die "$v 无效：${!v}"
done
for v in HTTP_PORT HTTPS_PORT RTMP_PORT APP_PORT ZLM_HTTP_PORT; do (( ${!v} > 0 )) || die "$v 不能为 0"; done
check_dup_ports

# ZLM 接口密钥与登录令牌密钥：首次启动随机生成并保存在数据卷
SECRETS=/data/secrets.env
if [[ ! -f $SECRETS ]]; then
  ( umask 077; printf 'ZLM_SECRET=%s\nJWT_SECRET=%s\n' "$(rand_hex 16)" "$(rand_hex 24)" >"$SECRETS" )
fi
# shellcheck disable=SC1090
. "$SECRETS"

# ----------------------------------------------------------------------------- 生成配置
check_rtmps        # 镜像已带 stream 模块；不可用时自动关闭 RTMPS
save_env           # 供容器内 streamswitch reset-password 使用（位于容器文件系统，每次启动重新生成）
write_app_conf
write_zlm_conf
ensure_cert
write_nginx_conf   # 含 RTMPS stream 配置与 nginx -t 校验

# ----------------------------------------------------------------------------- 数据库
BIN=$INSTALL_DIR/backend/bin/livems CONF=$INSTALL_DIR/backend/configs/config.yaml
info "等待数据库 $DB_HOST:$DB_PORT 并初始化表结构"
for i in $(seq 1 60); do
  "$BIN" -c "$CONF" -migrate >/tmp/migrate.log 2>&1 && break
  (( i == 60 )) && { tail -n 20 /tmp/migrate.log >&2; die "无法连接数据库或初始化失败"; }
  sleep 2
done
ok "数据库已就绪"

# ----------------------------------------------------------------------------- 启动
pids=()
stop_all() { trap - TERM INT; kill -TERM "${pids[@]}" 2>/dev/null || true; wait || true; exit 0; }
trap stop_all TERM INT

(cd "$INSTALL_DIR/zlm" && exec ./bin/MediaServer -c conf/config.ini >/dev/null) & pids+=($!)
sleep 1
(cd "$INSTALL_DIR/backend" && exec ./bin/livems -c "$CONF") & pids+=($!)
for i in $(seq 1 40); do
  curl -fsS --max-time 2 "http://127.0.0.1:$APP_PORT/health" >/dev/null 2>&1 && break
  (( i == 40 )) && die "后端未能正常启动"
  sleep 1
done
nginx -g 'daemon off;' & pids+=($!)
nginx_forward_ok || die "Nginx 未能转发到后端（端口 $HTTP_PORT）"
[[ $RTMPS_PORT == 0 ]] || check_rtmps_tls
ok "StreamSwitch $(cur_version) 已启动：后台 http://<服务器IP>:$HTTP_PORT/ ｜ RTMP $RTMP_PORT ｜ RTMPS $(off_txt "$RTMPS_PORT") ｜ RTSP $(off_txt "$RTSP_PORT")"

# 任一进程退出：停止其余进程并以非零状态退出，交给 restart 策略
rc=0; wait -n "${pids[@]}" || rc=$?
names=(MediaServer livems nginx)
for i in "${!pids[@]}"; do kill -0 "${pids[$i]}" 2>/dev/null || warn "${names[$i]} 已退出（退出码 $rc）"; done
kill -TERM "${pids[@]}" 2>/dev/null || true; wait || true
exit 1
