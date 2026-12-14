// 管理端预览和观众页共用。只使用后端签发的播放地址，令牌不写入提示。
const { ref, onBeforeUnmount } = Vue

export function playbackFormats({ urls = {}, encrypted = false }) {
  const formats = []
  const local = value => {
    const url = new URL(value, location.origin)
    return location.origin + url.pathname + url.search
  }
  const hls = urls.hls && local(urls.hls)
  // 旧版观众页接口只有 urls，没有 encrypted 字段。
  const secure = encrypted || hls?.startsWith(location.origin + '/hls-enc/')
  if (!secure && urls['http-flv']) {
    formats.push({ key: 'http-flv', label: 'HTTP-FLV（低延迟）', url: local(urls['http-flv']) })
  }
  if (hls) formats.push({ key: 'hls', label: secure ? 'HLS（加密）' : 'HLS', url: hls })
  return formats
}

function codecName(value = '') {
  if (/^(avc|h\.?264)/i.test(value)) return 'H.264'
  if (/^(hvc|hev|h\.?265)/i.test(value)) return 'H.265'
  if (/^av0?1/i.test(value)) return 'AV1'
  return ''
}

export function useLivePlayer(videoRef, muted = false) {
  const playFormats = ref([])
  const playFormat = ref('')
  const playError = ref('')
  const playInfo = ref('')
  let release
  let codec = ''

  function stop() {
    release?.()
    release = null
    playInfo.value = ''
    playError.value = ''
    playFormat.value = ''
  }
  onBeforeUnmount(stop)

  function playWith(format) {
    stop()
    const video = videoRef.value
    if (!video || !format) return
    playFormat.value = format.key
    const flv = format.key === 'http-flv'
    let engine, timeout, stopped = false, failed = false
    let fps = 0, speed = 0
    const updateInfo = () => {
      if (stopped) return
      playInfo.value = [
        codec,
        video.videoWidth && video.videoHeight ? video.videoWidth + ' × ' + video.videoHeight : '',
        fps > 0 ? Number(fps.toFixed(2)) + ' fps' : '',
        speed > 0 ? '接收 ' + (speed * 8192 / 1e6).toFixed(2) + ' Mbps' : '',
      ].filter(Boolean).join('  ·  ')
    }
    const fail = (message) => {
      if (stopped || failed) return
      failed = true
      // 播放库仍在派发回调，下一轮再销毁。只允许 FLV → HLS 一次。
      setTimeout(() => {
        if (stopped) return
        const fallback = flv && playFormats.value.find(item => item.key === 'hls')
        if (fallback) return playWith(fallback)
        release()
        playError.value = message
      })
    }
    const decodeError = () => fail('当前设备无法解码' + (codec ? ' ' + codec : '该音视频流') +
      '，请尝试支持该编码的浏览器或设备。')
    const mediaError = () => {
      if (video.error?.code === 2) fail('网络连接中断，请重新打开播放页。')
      else if (video.error) decodeError()
    }
    const loaded = () => {
      clearTimeout(timeout)
      updateInfo()
    }
    const playing = () => { playError.value = '' }
    const play = async () => {
      if (stopped) return
      try {
        await video.play()
      } catch (error) {
        if (stopped || error.name === 'AbortError') return
        if (error.name !== 'NotAllowedError') return decodeError()
        if (!video.muted) {
          video.muted = true
          return play()
        }
        playError.value = '浏览器已暂停自动播放，请点击播放按钮。'
      }
    }

    video.addEventListener('error', mediaError)
    video.addEventListener('loadeddata', loaded)
    video.addEventListener('resize', updateInfo)
    video.addEventListener('playing', playing)
    release = () => {
      if (stopped) return
      stopped = true
      clearTimeout(timeout)
      video.removeEventListener('error', mediaError)
      video.removeEventListener('loadeddata', loaded)
      video.removeEventListener('resize', updateInfo)
      video.removeEventListener('playing', playing)
      try { engine?.destroy() } catch { /* 初始化未完成时也要释放媒体元素 */ }
      video.pause()
      video.removeAttribute('src')
      video.load()
    }
    timeout = setTimeout(() => fail('等待直播数据超时，请检查源流和网络后重试。'), flv ? 12000 : 25000)
    try {
      if (flv) {
        const lib = window.mpegts
        if (!lib || !(window.MediaSource || window.ManagedMediaSource) || !lib.getFeatureList().networkStreamIO) {
          return fail('当前浏览器不支持 HTTP-FLV 直播。')
        }
        lib.LoggingControl.enableAll = false
        engine = lib.createPlayer({ type: 'flv', isLive: true, url: format.url }, {
          enableStashBuffer: false, autoCleanupSourceBuffer: true,
          autoCleanupMaxBackwardDuration: 60, autoCleanupMinBackwardDuration: 30,
          statisticsInfoReportInterval: 1500,
        })
        engine.on(lib.Events.MEDIA_INFO, info => {
          if (stopped) return
          codec = codecName(info.videoCodec) || codec
          fps = info.fps
          updateInfo()
        })
        engine.on(lib.Events.STATISTICS_INFO, info => {
          if (stopped) return
          speed = info.speed // KiB/s
          updateInfo()
        })
        engine.on(lib.Events.ERROR, type => {
          if (type === lib.ErrorTypes.NETWORK_ERROR) fail('HTTP-FLV 加载失败，请检查网络或重新获取播放地址。')
          else decodeError()
        })
        engine.attachMediaElement(video)
        engine.load()
        play()
      } else if (window.Hls?.isSupported()) {
        const Hls = window.Hls
        engine = new Hls({ enableWorker: true, backBufferLength: 30 })
        engine.on(Hls.Events.ERROR, (_, data) => {
          if (!data.fatal) return
          if (data.type === Hls.ErrorTypes.MEDIA_ERROR) decodeError()
          else fail('HLS 加载失败，请检查源流或重新获取播放地址。')
        })
        engine.on(Hls.Events.BUFFER_CODECS, (_, tracks) => {
          if (stopped) return
          codec = codecName(tracks.video?.codec) || codec
          updateInfo()
        })
        engine.on(Hls.Events.MANIFEST_PARSED, play)
        engine.loadSource(format.url)
        engine.attachMedia(video)
      } else if (video.canPlayType('application/vnd.apple.mpegurl')) {
        video.src = format.url
        play()
      } else {
        fail('当前浏览器不支持 HLS 播放。')
      }
    } catch {
      fail('播放器初始化失败，请刷新后重试。')
    }
  }

  function start(data, videoCodec) {
    stop()
    codec = codecName(videoCodec)
    playFormats.value = playbackFormats(data)
    if (!playFormats.value.length) {
      playError.value = '没有可用的播放格式，请检查播放设置。'
      return
    }
    if (!videoRef.value) return
    videoRef.value.muted = muted
    playWith(playFormats.value[0])
  }

  return { playFormats, playFormat, playError, playInfo, playWith, start, stop }
}
