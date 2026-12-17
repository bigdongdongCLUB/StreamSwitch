# StreamSwitch 一体化镜像：后端 livems + ZLMediaKit + Nginx（HTTP/HTTPS 与 RTMPS）+ ffmpeg。
# MySQL 与 Redis 使用官方镜像，见 docker-compose.yml。
#
# 构建上下文为仓库根目录，需先把发布包放到 dist/（CI 构建产物，或从 GitHub Releases 下载）：
#   docker buildx build -f docker/Dockerfile --platform linux/amd64,linux/arm64 -t streamswitch .
FROM ubuntu:24.04

ARG TARGETARCH
LABEL org.opencontainers.image.source="https://github.com/bigdongdongCLUB/StreamSwitch" \
      org.opencontainers.image.title="StreamSwitch" \
      org.opencontainers.image.description="StreamSwitch 直播流媒体管理系统（livems + ZLMediaKit + Nginx）"
ENV DEBIAN_FRONTEND=noninteractive LC_ALL=C.UTF-8 TZ=Asia/Shanghai

RUN apt-get update -q \
 && apt-get install -y -q --no-install-recommends \
      nginx libnginx-mod-stream ffmpeg openssl ca-certificates curl iproute2 tini tzdata \
 && rm -rf /var/lib/apt/lists/* /etc/nginx/sites-enabled/default

# 与一键安装相同的目录布局（/opt/streamswitch），install.sh 生成的配置无需改路径。
# 需要持久化的证书、素材、站点 Nginx 配置与密钥都通过符号链接放在 /data（唯一的数据卷）。
COPY dist/streamswitch-linux-${TARGETARCH}.tar.gz /tmp/pkg.tar.gz
RUN set -e; P=/tmp/streamswitch; I=/opt/streamswitch; \
    tar -xzf /tmp/pkg.tar.gz -C /tmp; \
    install -d "$I"/backend/bin "$I"/backend/configs "$I"/backend/assets/fonts "$I"/backend/logs \
               "$I"/frontend "$I"/zlm/bin "$I"/zlm/conf "$I"/zlm/www "$I"/zlm/log "$I"/templates /data; \
    install -m 755 "$P/bin/livems" "$I/backend/bin/livems"; \
    install -m 755 "$P/bin/MediaServer" "$I/zlm/bin/MediaServer"; \
    cp -a "$P/web" "$I/frontend/dist"; \
    cp -a "$P/assets/fonts/." "$I/backend/assets/fonts/"; \
    cp "$P/templates/zlm.ini" "$I/templates/zlm.ini"; \
    install -m 755 "$P/install.sh" "$I/install.sh"; \
    cp "$P/VERSION" "$P/ARCH" "$I/"; \
    if [ -d "$P/third-party" ]; then cp -a "$P/third-party" "$I/"; fi; \
    ln -s /data/certs "$I/certs"; ln -s /data/app "$I/backend/data"; ln -s /data/nginx "$I/nginx"; \
    printf 'include /opt/streamswitch/nginx/*.conf;\n' > /etc/nginx/conf.d/streamswitch-docker.conf; \
    ln -sf /dev/stdout /var/log/nginx/streamswitch.access.log; \
    ln -sf /dev/stderr /var/log/nginx/streamswitch.error.log; \
    rm -rf /tmp/pkg.tar.gz "$P"

COPY docker/entrypoint.sh /usr/local/bin/streamswitch-entrypoint
COPY docker/streamswitch-cli.sh /usr/local/bin/streamswitch

VOLUME /data
EXPOSE 51880 51443 1935 1936 554
HEALTHCHECK --interval=30s --timeout=5s --start-period=90s --retries=3 \
  CMD curl -fsS --max-time 4 "http://127.0.0.1:${HTTP_PORT:-51880}/health" >/dev/null || exit 1
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/streamswitch-entrypoint"]
