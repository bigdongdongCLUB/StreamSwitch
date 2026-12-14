#!/usr/bin/env bash
# 只为转推编译 FFmpeg，不替换制播使用的系统版本。输出目录同时保留对应源码与许可。
set -euo pipefail
out=${1:?output directory}
mkdir -p "$out"
out=$(cd "$out" && pwd)
version=8.1.1
archive=ffmpeg-$version.tar.xz
sha=b6863adde98898f42602017462871b5f6333e65aec803fdd7a6308639c52edf3
if [[ ! -f "$out/$archive" ]]; then
  curl --fail --location --retry 3 "https://ffmpeg.org/releases/$archive" -o "$out/$archive"
fi
echo "$sha  $out/$archive" | sha256sum -c -
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar xf "$out/$archive" -C "$work"
cd "$work/ffmpeg-$version"
./configure --disable-everything --disable-autodetect --disable-doc --disable-debug \
  --disable-x86asm --disable-programs --enable-ffmpeg --enable-version3 --enable-openssl \
  --enable-protocol=file,http,https,tcp,udp,tls,rtmp,rtmps,pipe \
  --enable-demuxer=flv,live_flv --enable-muxer=flv \
  --enable-parser=h264,hevc,aac,av1,mpegaudio --enable-decoder=h264,hevc,aac,av1,mp3 \
  --enable-bsf=aac_adtstoasc,extract_extradata
make -j"${JOBS:-$(nproc)}" ffmpeg
./ffmpeg -hide_banner -protocols | grep -qw rtmps
install -m 755 ffmpeg "$out/ffmpeg-forward"
cp COPYING.LGPLv3 COPYING.GPLv3 LICENSE.md "$out/"
