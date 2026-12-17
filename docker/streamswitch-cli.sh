#!/usr/bin/env bash
# 容器内的管理命令：docker compose exec app streamswitch reset-password
# Docker 部署的安装、升级、改端口、卸载都由 docker compose 完成，这里只保留重置密码。
case ${1:-} in
  reset-password|passwd)
    SS_SOURCE_ONLY=1 . /opt/streamswitch/install.sh
    lan_ip() { echo "<服务器IP>"; }   # 容器内 IP 对用户没有意义
    do_reset_password ;;
  *)
    cat <<'EOF'
Docker 部署的管理方式（在 docker-compose.yml 所在目录执行）：
  重置管理员密码：docker compose exec app streamswitch reset-password
  升级：          docker compose pull && docker compose up -d
  改端口：        修改 .env 后执行 docker compose up -d
  查看日志：      docker compose logs -f app
  停止 / 卸载：   docker compose down        （加 -v 同时删除数据库与全部数据，不可恢复）
EOF
    [[ -z ${1:-} || $1 == help || $1 == -h ]] ;;
esac
