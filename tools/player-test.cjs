// 运行 node tools/player-test.cjs，需要 playwright-core、Chrome 及可生成增强 FLV 的 FFmpeg。
// 用临时合成的音视频验证真实解码，不需要账号或运行中的服务器。
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
const { execFileSync } = require('node:child_process')
const { join } = require('node:path')
const fs = require('node:fs')
const tmp = fs.mkdtempSync(join(require('node:os').tmpdir(), 'ss-player-'))
const dist = join(__dirname, '../app/frontend/dist')
const origin = 'http://localhost'
const codecs = { 'H.264': 'libx264', 'H.265': 'libx265', 'AV1': 'libsvtav1' }

function generate(encoder) {
  execFileSync('ffmpeg', [
    '-nostdin', '-v', 'error', '-f', 'lavfi', '-i', 'testsrc2=s=480x270:r=25',
    '-f', 'lavfi', '-i', 'sine=sample_rate=48000', '-t', '5', '-c:v', encoder,
    '-preset', encoder === 'libsvtav1' ? '10' : 'ultrafast', '-g', '25',
    '-c:a', 'aac', '-ac', '2', '-f', 'flv', join(tmp, encoder + '.flv'),
  ], { stdio: 'pipe' })
}

async function verify(browser, codec, preview) {
  const page = await browser.newPage()
  const errors = []
  page.on('pageerror', e => errors.push(e.message))
  try {
    await page.addInitScript(() => {
      localStorage.livems_user = JSON.stringify({ permissions: ['stream:list'] })
      localStorage.livems_token = 'fixture'
    })
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      const path = url.pathname
      if (path.startsWith('/api/')) {
        const data = path.endsWith('/streams')
          ? { list: [{ id: 1, name: '测试流', app: 'live', stream: 'test', online: 1 }], total: 1 }
          : { online: true, urls: { 'http-flv': '/live/test.live.flv?token=fixture' } }
        return route.fulfill({ json: { code: 0, data } })
      }
      if (path === '/live/test.live.flv' && url.search === '?token=fixture') {
        return route.fulfill({ path: join(tmp, codecs[codec] + '.flv'), contentType: 'video/x-flv' })
      }
      const file = join(dist, path === '/' ? 'index.html' : path)
      return fs.existsSync(file) ? route.fulfill({ path: file }) : route.fulfill({ status: 404 })
    })
    await page.goto(origin + (preview ? '/#/streams' : '/#/p/test'))
    if (preview) await page.getByText('预览', { exact: true }).click()
    await page.waitForFunction(() => {
      const video = document.querySelector('video')
      return video?.videoWidth === 480 && video.videoHeight === 270 &&
        video.currentTime > 1 && video.getVideoPlaybackQuality().totalVideoFrames > 20
    }, null, { timeout: 12000 })
    if (preview) {
      assert.ok((await page.locator('.el-dialog .mono').first().innerText()).includes(codec))
      await page.locator('.el-dialog__headerbtn').click()
      await page.waitForFunction(() => !document.querySelector('video')?.getAttribute('src'))
    }
    assert.deepEqual(errors, [])
    console.log(codec, preview ? '预览通过' : '直播页通过')
  } finally {
    await page.close()
  }
}

async function run() {
  for (const encoder of Object.values(codecs)) generate(encoder)
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    for (const codec of Object.keys(codecs)) {
      await Promise.all([verify(browser, codec, true), verify(browser, codec, false)])
    }
  } finally {
    await browser.close()
  }
}
run().finally(() => fs.rmSync(tmp, { recursive: true, force: true }))
