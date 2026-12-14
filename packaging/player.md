# 内置播放器维护

前端直接加载仓库中的本地文件，安装、运行和发版无需 npm。仅在更新播放库时才需要重新生成文件。

## HTTP-FLV

使用 npm 发布的 mpegts.js 1.8.2。上游版本在部分 AV1 关键帧上读错显示尺寸，并且会将增强型 FLV 的颜色元数据当作未知视频包。项目补丁修正这些情况、移除调试输出并在取得 AV1 宽高后通知预览页。

在仓库根目录用 Node 22 和 Bash 运行以下命令。更新版本时应先检查上游是否已包含相同修复。

```bash
set -euo pipefail
root=$PWD
lib="$root/app/frontend/dist/lib"
work=$(mktemp -d)
(
  cd "$work"
  npm pack --ignore-scripts mpegts.js@1.8.2
  tar -xzf mpegts.js-1.8.2.tgz
  cd package
  patch -p1 < "$root/packaging/mpegts-av1.patch"
  npm install --ignore-scripts --no-audit --no-fund
  node_modules/.bin/webpack --mode production --no-devtool
  (echo '/*! mpegts.js 1.8.2 | StreamSwitch AV1 fixes in packaging/mpegts-av1.patch | Apache-2.0 */'
   cat dist/mpegts.js) > "$lib/mpegts.js"
  cat dist/mpegts.js.LICENSE.txt node_modules/{es6-promise,events}/LICENSE > "$lib/mpegts.js.LICENSE.txt"
  cp LICENSE "$lib/Apache-2.0.txt"
)
```

## HLS

使用 npm 发布的 hls.js 1.7.5。将包中的 `dist/hls.min.js` 和 `LICENSE` 分别复制为前端 lib 目录中的 `hls.min.js` 和 `hls.LICENSE.txt`。替换播放库后同步更新 index.html 的资源版本参数。

## 回归验证

安装 Chrome 和支持 libx264、libx265、libsvtav1 及增强 FLV 的 FFmpeg 后，在仓库根目录运行以下命令。测试使用临时音视频和模拟接口，检查预览与观众页的解码帧数、画面尺寸及预览关闭后的资源释放。

```bash
deps=$(mktemp -d)
npm install --prefix "$deps" --ignore-scripts playwright-core
NODE_PATH="$deps/node_modules" node tools/player-test.cjs
```

还需用经过 ZLMediaKit 的直播流检查手动切换、HTTP-FLV 故障时自动切换到 HLS、加密 HLS 只请求加密地址。AV1 主要验证增强型 HTTP-FLV，不应依赖 MPEG-TS 切片。
