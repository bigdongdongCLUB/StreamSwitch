# StreamSwitch

基于 **ZLMediaKit** 的直播流媒体管理系统：后端 Go（Gin），前端 Vue 3 + Element Plus（免构建）。
支持推流鉴权、播放令牌、HLS AES-128 加密、拉流代理、转推、制播（视频轮播 / 字幕 Logo 压制）、直播分享页、RBAC 与审计日志，后台适配手机端。

## 一键部署

**支持系统**：Ubuntu 22.04 / 24.04、Debian 12 及以上；**CPU 架构**：x86_64、ARM64（自动识别）。需要 root 权限。

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/bigdongdongCLUB/StreamSwitch/main/install.sh)
```

运行后出现中文菜单：

```
  ╔══════════════════════════════════════════╗
  ║     StreamSwitch 流媒体管理系统 一键部署    ║
  ╚══════════════════════════════════════════╝
  状态：未安装

   1. 安装 / 升级
   2. 端口设置
   3. 卸载
   4. 重置管理员密码
   0. 退出
```

### 1. 安装 / 升级
- **首次执行 = 安装**：自动识别架构并下载对应安装包，自动安装依赖（nginx、redis、ffmpeg、MySQL/MariaDB，已有则复用），建库建账号、生成全部密钥、配置 systemd 与 Nginx，启动并做健康检查。
  过程中只需回答几个问题（直接回车即用默认值）：是否切换国内 apt 镜像、HTTP 端口（51880）、HTTPS 端口（51443）、RTMP 端口（1935）、RTSP 端口（554，填 0 关闭）、RTMPS 加密推流端口（1936，填 0 关闭）；端口被占用会提示重新输入。若本机 MySQL 的 root 无法免密登录、或 Redis 设置了密码，会提示输入。
- **再次执行 = 升级**：保留数据库、素材、证书与端口设置，先把当前程序、配置和数据库备份到 `/opt/streamswitch/backup/<时间>/`（保留最近 3 份），再替换程序并自动升级数据库结构。
- **面板在线升级**：登录后可在侧栏底部查看运行版本。超级管理员可在同一位置检查 GitHub 最新正式版本，确认后下载并校验对应架构的安装包。请先停掉推流、拉流和制播任务。升级期间服务会短暂重启，已打开的面板会轮询状态并在新版本就绪后刷新。旧版本须先通过安装器升级到带此入口的版本。
- 部署完成后打印**后台地址**、推流地址与需要在路由器映射的端口。

### 首次登录：注册超级管理员
系统**没有任何默认账号**。安装完成后打开后台地址，页面会直接要求注册账号——**第一个注册的账号即为超级管理员**；注册完成后该入口自动关闭，其他用户请在「用户管理」中创建。

### 2. 端口设置
显示当前端口，输入新值（回车保持不变）后自动更新 Nginx / ZLMediaKit / 后端配置并重启。修改后记得同步路由器端口映射。

### 3. 卸载
停止并删除服务、Nginx 站点与程序目录。会询问是否同时删除数据库与素材：
- 选「否」（默认）：数据库保留在本机，素材、证书和一份数据库备份移到 `/opt/streamswitch-data-<时间>/`，以后重新安装时可一键恢复；
- 选「是」：彻底删除数据库、Redis 缓存与全部数据。

依赖软件（nginx / redis / mysql / ffmpeg）不会被卸载。

### 4. 重置管理员密码
列出全部后台用户，选择用户名（默认第一个超级管理员）后输入新密码；直接回车则随机生成并显示。该账号若被禁用会同时启用。

### 安装后管理
```bash
sudo streamswitch                     # 打开菜单
sudo streamswitch install             # 也可以直接带参数：install | port | uninstall | reset-password | status
```

### 无人值守部署
所有提问都可用环境变量预先给出，配合 `SS_YES=1` 全程不交互：

| 变量 | 说明 |
|---|---|
| `SS_YES=1` | 采用默认值，不提问（卸载时视为已确认） |
| `SS_HTTP_PORT` `SS_HTTPS_PORT` `SS_RTMP_PORT` `SS_RTSP_PORT` `SS_RTMPS_PORT` | 端口（RTSP、RTMPS 填 0 关闭） |
| `SS_MYSQL_ROOT_PASSWORD` / `SS_REDIS_PASSWORD` | 本机 MySQL root 密码 / Redis 密码（需要时） |
| `SS_APT_MIRROR=tuna` | apt 切换为清华镜像 |
| `SS_PACKAGE` / `SS_VERSION` / `GH_PROXY` | 指定本地安装包或 URL / 指定版本 / GitHub 下载加速前缀 |
| `SS_FORCE=1` | 版本相同也重新安装 |
| `SS_PURGE=1` | 卸载时删除数据库与素材 |
| `SS_RESET_USER` `SS_RESET_PASSWORD` | 重置密码的目标用户与新密码 |

```bash
curl -fsSL -o install.sh https://raw.githubusercontent.com/bigdongdongCLUB/StreamSwitch/main/install.sh
sudo SS_YES=1 SS_HTTP_PORT=8880 bash install.sh install
```

**离线安装**：在 [Releases](https://github.com/bigdongdongCLUB/StreamSwitch/releases) 下载对应架构的 `streamswitch-linux-<amd64|arm64>.tar.gz`，解压后执行 `sudo bash streamswitch/install.sh`。

## Docker 部署

镜像同时提供 x86_64 与 ARM64：Docker Hub `bigdongdong1028/streamswitch`，或 GitHub 镜像仓库 `ghcr.io/bigdongdongclub/streamswitch`。一个 StreamSwitch 容器（后端 + ZLMediaKit + Nginx + FFmpeg）加官方 MySQL 8.4、Redis 7 容器，用 Docker Compose 启动。

```bash
mkdir streamswitch && cd streamswitch
curl -fsSLO https://raw.githubusercontent.com/bigdongdongCLUB/StreamSwitch/main/docker/docker-compose.yml
curl -fsSL -o .env https://raw.githubusercontent.com/bigdongdongCLUB/StreamSwitch/main/docker/.env.example
sed -i "s/^DB_PASS=.*/DB_PASS=$(openssl rand -hex 16)/" .env
docker compose up -d
```

启动后打开 `http://<服务器IP>:51880/`，第一个注册的账号即为超级管理员。

| 操作 | 命令（在 docker-compose.yml 所在目录执行） |
|---|---|
| 升级 | `docker compose pull && docker compose up -d` |
| 改端口 | 修改 `.env` 后 `docker compose up -d`（RTMPS / RTSP 填 0 关闭时，同时删掉 docker-compose.yml 里对应的端口映射行） |
| 重置管理员密码 | `docker compose exec app streamswitch reset-password` |
| 日志 | `docker compose logs -f app` |
| 停止 / 删除 | `docker compose down`（加 `-v` 同时删除数据库与全部数据，不可恢复） |

- 端口与一键安装相同（51880 / 51443 / 1935 / 1936 / 554），容器内外保持一致。不要在已用一键安装部署的主机上再用默认端口启动容器。
- 数据保存在三个数据卷：`app-data`（证书、素材、HLS 密钥、站点 Nginx 配置）、`mysql-data`、`redis-data`。后台上传并应用的证书在升级、重建容器后保留。
- 改端口后，若在后台「推流域名设置」中填写过对外端口，请同步修改。

### Docker 面板在线升级（可选）

默认可在面板检查 GitHub 正式版本，手动升级仍可使用上表命令。需要超级管理员在面板发起升级时，可开启独立 Updater。适用于支持 Docker Engine API v1.44 的 Linux 容器、官方 Compose 的默认网络和命名卷，`SS_IMAGE` 选用 Docker Hub 或 GHCR 的官方 `:latest`。固定版本、自定义挂载或网络请使用命令行管理。

1. 旧部署首次启用时，先备份原配置并更新 `docker-compose.yml`，保留原项目名、`.env` 中的密码和端口、已有数据卷。旧镜像没有 Updater 入口，需要手动更新一次。
2. 在 `.env` 添加 `COMPOSE_PROFILES=updater`，确认镜像来源可信。Updater 通过 `/var/run/docker.sock` 管理容器，拥有宿主机管理权限。应用容器只读挂载 `updater-ipc`，使用带认证的 Unix 套接字，Updater 不发布端口。
3. 在维护窗口停流并关闭拉流、转推和制播任务，执行以下命令。

```bash
docker compose pull app updater
docker compose up -d
docker compose logs --tail 20 updater
```

此后从面板左下角打开「在线升级」，检查并确认目标版本。检测到直播流或启用中的任务（含等待重连）时会阻止升级。Updater 独立核对 GitHub 最新正式版本，拉取版本标签和 `latest`，核对两者镜像 ID 后备份并再次检查流状态。只替换 `app`，面板会短暂断开，恢复后轮询结果并自动刷新。MySQL、Redis、Updater 和业务数据卷保持原样。更新 Updater 自身可在没有升级任务时执行 `docker compose pull updater && docker compose up -d --no-deps updater`。

- 新应用需连续三次通过健康和版本检查。失败或替换期间 Updater 重启时尝试恢复原应用容器。数据库和卷内文件不会自动回写，避免覆盖新数据。涉及不兼容的数据库变更时需人工确认恢复方案。回退后，重新执行 Compose 升级前应先确认 `latest` 已修复，或手动固定到已验证的版本。
- `updater-state` 卷的 `/data/backup` 保留最近一次升级前的 `database.sql.gz` 和 `config.tar.gz`，包含证书、站点配置、内部密钥和 HLS 密钥。素材仍保留在 `app-data` 卷，需另行备份。可用 `docker compose cp updater:/data/backup ./upgrade-backup` 导出，请妥善保管敏感数据。
- 面板无法访问时，在服务器运行 `docker compose logs --tail 100 updater app` 排查。关闭功能时先确认没有进行中的任务，执行 `docker compose stop updater`，再移除 `.env` 中的 `COMPOSE_PROFILES=updater`。请勿为升级执行 `docker compose down -v`。

## 部署说明

### 安装目录与服务
```
/opt/streamswitch/
├── backend/bin/livems           后端
├── backend/configs/config.yaml  后端配置（由脚本生成）
├── backend/data/                素材（studio/）、HLS 密钥与缓存
├── backend/logs/livems.log      后端日志（logrotate 每日轮转，保留 7 天）
├── frontend/dist/               前端
├── zlm/                         ZLMediaKit（bin/ conf/ www/ log/）
├── certs/                       SSL 证书（初始为自签名占位，后台可上传）
├── backup/                      升级备份
├── install.env                  安装参数（端口、数据库账号、密钥；权限 600）
└── install.sh                   部署脚本（sudo streamswitch 即运行它）
```
| systemd 服务 | 说明 |
|---|---|
| `streamswitch` | 后端（仅监听 127.0.0.1，由 Nginx 反代） |
| `streamswitch-zlm` | ZLMediaKit 流媒体内核 |

Nginx 站点：`/etc/nginx/conf.d/streamswitch.conf`；数据库：`streamswitch`（账号 `streamswitch`，密码随机生成）。

### 端口
| 端口 | 用途 | 是否对外 |
|---|---|---|
| 51880 / 51443 | 后台与播放（HTTP / HTTPS） | 需要外网访问时在路由器映射 |
| 1935 | RTMP 推流 / 播放 | 同上 |
| 1936 | RTMPS 加密推流（可关闭） | 按需 |
| 554 | RTSP（可关闭） | 按需 |
| 18090 / 18080 | 后端 / ZLM 内部端口（被占用时自动顺延） | **不要**对外 |

若启用了 ufw，脚本会自动放行对外端口。

### 域名与证书
默认**不需要配置域名**：未添加播放域名时，播放与推流地址自动使用浏览器当前访问的地址（如 `http://192.168.1.10:51880`）。

### RTMPS 加密推流
RTMPS 由 Nginx 的 stream 模块在 RTMPS 端口（默认 1936）完成 TLS 握手后，转发到本机 RTMP 端口，证书与站点 HTTPS 共用：在后台「域名配置 → SSL 证书」上传并应用证书后，HTTPS 与 RTMPS 同时生效，无需重启、不中断正在推流的直播。

- OBS 推流：服务器填 `rtmps://<证书中的域名>:1936/live`，串流密钥填 `<流ID>?key=<推流Key>`。用自签名证书或域名不在证书内时，OBS 会因证书校验失败而连接不上。
- 在后台「推流域名设置」中把推流协议选为 RTMPS 后，流详情里显示的推流地址即为 `rtmps://` 地址；本机未开启 RTMPS 端口时不能选择 RTMPS。
- 开启 / 关闭 / 修改端口：`sudo streamswitch` →「端口设置」（填 0 关闭）。关闭后已保存的 RTMPS 推流设置自动改回 RTMP。
需要正式域名时，登录后在「域名配置」中：上传 SSL 证书（支持直接选择 `fullchain.pem` / `privkey.pem` 文件）并「应用」，再添加推流/播放域名即可。

### 内置播放器

流管理预览和观众直播页优先使用 HTTP-FLV，支持 H.264、H.265（HEVC）和增强型 FLV 中的 AV1。预览下方显示播放器识别到的编码、分辨率、帧率及接收速率。解码能力取决于浏览器、系统和硬件，服务器不额外转码。AV1 直播请启用 HTTP-FLV。

HTTP-FLV 加载失败时，如果有 HLS 地址，播放器会自动切换一次。已启用 HLS 加密的预览只使用加密地址。切换协议不会改变视频编码。

### 转推监测与增强型 RTMP

- H.264 转推到普通 RTMP 时使用 ZLMediaKit。RTMPS 固定使用 FFmpeg。检测到 H.265 或 AV1 时，两种协议均使用专用 FFmpeg 转封装为增强型 RTMP（`hvc1` / `av01`）。音视频直接复制，旧式 H.265（CodecID 12）无需修改推流端。目标平台仍需支持相应编码，不会自动降级为 H.264。
- 后台约每 2 秒采样一次。同一连接连续两次发送量增长才显示“运行中”。中断后自动重连，达到本轮重试上限或连续 15 秒无有效输出时显示“连接失败”。无限重试任务会继续尝试，恢复后自动清除告警。重试上限为 0 表示不重试，-1 表示不限。
- 有转推查看权限的用户在面板各页都能看到持续无输出告警。源流离线时显示“等待源流”，中途断流会告警，首次等待开播或手动停用不告警。监测接口不可用时标注“监测异常”。
- 码率按发送字节差和实际采样间隔计算。ZLM 使用连接发送计数，FFmpeg 使用输出封装字节。累计流量和累计重试保存在任务中，短于采样周期的连接可能漏计部分流量。平台是否接收并解码需在平台侧确认。

## 开发与构建

```
app/backend/        Go 后端（启动时自动建表/升级数据库：internal/database/schema.sql + seed_*.sql）
app/frontend/dist/  前端（原生 ES Modules，无需构建）
packaging/          打包脚本、ZLMediaKit 配置模板与版本、CI 安装测试与 Docker 部署测试
docker/             Docker 镜像（Dockerfile、入口脚本）与 docker-compose.yml
install.sh          一键部署脚本
tools/              运维诊断与测试脚本（读取 tools/.env.local，见 .env.example）
```

- **发布**：推送 `v*` 标签后，GitHub Actions 分别在 x86_64 与 ARM64 上编译 livems、转推专用 FFmpeg 与 ZLMediaKit 并打包，随后在全新的 Ubuntu 22.04 / 24.04（x86_64）与 Ubuntu 22.04（ARM64）上自动执行「安装 → 注册首个管理员 → 推流播放（RTMP / RTMPS）→ 换证书 → 重置密码 → 改端口 → 升级 → 关闭 RTMPS → 卸载」全流程测试，同时用 Docker Compose 测试镜像（推流、换证书、重建容器、重置密码），全部通过才发布 Release，并把 amd64 / arm64 镜像推送到 ghcr.io（配置了仓库 Secret `DOCKERHUB_USERNAME`、`DOCKERHUB_TOKEN` 时同时推送 Docker Hub）。
  Release 说明取自标签说明，发布时把本版更新内容写进标签：`git tag -a v1.2.0 -F 更新说明.md && git push origin v1.2.0`（说明用 Markdown，安装方法会自动附在后面）。
- **本地打包**：
  ```bash
  # 在目标架构的 Ubuntu 上执行，需 gcc、make、pkg-config、libssl-dev、xz-utils 和 curl
  bash packaging/build-forward-ffmpeg.sh /tmp/forward
  cp /tmp/forward/ffmpeg-forward app/backend/internal/service/
  (cd app/backend && CGO_ENABLED=0 go build -tags forwardffmpeg -ldflags "-s -w -X main.Version=1.1.0" -o /tmp/livems ./cmd/server)
  bash packaging/build-package.sh arm64 1.1.0 /tmp/livems /path/to/MediaServer dist /tmp/forward
  ```
  正式包内置 FFmpeg 8.1.1，首次转推时释放到后端程序同目录，制播继续使用原有系统 FFmpeg。对应源码、许可与构建脚本在安装包的 `third-party/ffmpeg` 目录。未指定构建标签的开发环境使用 `studio.ffmpeg_path`，增强型转推要求该程序为 FFmpeg 8.1 及以上。
- **本地构建镜像**：先把发布包放到 `dist/`（`gh release download -p 'streamswitch-linux-*.tar.gz' -D dist`，或本地打包产物），再执行 `docker buildx build -f docker/Dockerfile --platform linux/amd64,linux/arm64 -t streamswitch .`；`bash packaging/ci-docker-test.sh <镜像名>` 可在本机跑一遍 Docker 部署测试。
- **后端命令行**：`livems -migrate`（仅建表/升级）、`livems -list-users`、`livems -reset-password -user <用户名>`（密码经环境变量 `LIVEMS_NEW_PASSWORD` 传入）、`livems -version`。

## 版本更新
各版本的更新内容见 [Releases](https://github.com/bigdongdongCLUB/StreamSwitch/releases)。

## 安全说明
- 数据库密码、JWT 与 ZLM 密钥在安装时随机生成，保存在 `/opt/streamswitch/install.env` 与配置文件中（权限 600）。
- 后端与 ZLM 内部端口仅供本机使用；对外请只开放 HTTP/HTTPS、RTMP（RTMPS、RTSP 按需）。
- 仓库不含任何站点私有信息；`tools/` 脚本的站点参数放在不入库的 `tools/.env.local`。

## License
原项目未声明许可证；本仓库仅作部署与改进记录。
