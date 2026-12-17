// 侧栏版本号与在线升级。升级状态由服务端维护，页面刷新后可继续查询。
import { api } from '../api.js'
import { store } from '../store.js'

const { ref, computed, onMounted, onUnmounted } = Vue
const runningStates = ['queued', 'downloading', 'installing', 'restarting']
const stages = {
  queued: '正在启动升级任务…',
  downloading: '正在下载并校验安装包…',
  installing: '正在准备依赖并备份系统…',
  restarting: '正在替换程序并重启服务…',
}

export default {
  name: 'SystemUpgrade',
  props: { compact: Boolean },
  setup() {
    const version = ref('')
    const visible = ref(false)
    const release = ref(null)
    const status = ref({ state: 'idle' })
    const checking = ref(false)
    const submitting = ref(false)
    const disconnected = ref(false)
    const checkError = ref('')
    const pendingTarget = ref('')
    let closed = false
    let statusTimer, releaseTimer
    let polling = false

    const formatVersion = value => value ? (/^[0-9]/.test(value) ? 'v' + value : value) : '—'
    const running = computed(() => runningStates.includes(status.value.state))
    const busy = computed(() => submitting.value || running.value || !!pendingTarget.value)
    const progress = computed(() => disconnected.value ? '等待服务恢复连接…' :
      (stages[status.value.state] || '正在确认升级结果…'))

    const refreshVersion = async () => {
      const health = await api.health()
      version.value = health.version
      return health.version
    }

    async function checkRelease(manual = false) {
      if (!store.isSuper || checking.value || closed || busy.value) return
      checking.value = true
      checkError.value = ''
      try {
        release.value = await api.checkUpgrade()
        version.value = release.value.current_version
      } catch (e) {
        checkError.value = e.message
        if (manual) release.value = null
      } finally {
        checking.value = false
      }
    }

    async function pollStatus() {
      clearTimeout(statusTimer)
      if (!store.isSuper || closed || polling) return
      polling = true
      try {
        const next = await api.upgradeStatus()
        if (closed) return
        disconnected.value = false
        if (runningStates.includes(next.state)) {
          if (!pendingTarget.value) visible.value = true
          pendingTarget.value = next.target_version
        }
        status.value = next

        if (pendingTarget.value && next.target_version === pendingTarget.value) {
          if (next.state === 'success') {
            // 真实运行版本就绪后刷新静态资源。刷新后显示一次完成提示。
            const expected = pendingTarget.value
            if ((await refreshVersion()).replace(/^v/, '') === expected) {
              sessionStorage.setItem('livems_upgrade_completed', expected)
              location.reload()
              return
            }
          } else if (next.state === 'failed') {
            pendingTarget.value = ''
            visible.value = true
          }
        }
      } catch (e) {
        if (pendingTarget.value || running.value) disconnected.value = true
      } finally {
        polling = false
        if (!closed) statusTimer = setTimeout(pollStatus, busy.value ? 2500 : 15000)
      }
    }

    function open() {
      visible.value = true
      checkRelease(true)
      pollStatus()
    }

    async function start() {
      if (!release.value?.available || busy.value || checkError.value) return
      const target = release.value.latest_version
      try {
        await ElementPlus.ElMessageBox.confirm(
          '升级期间会重启服务，并短暂中断面板访问。确定升级到 ' + formatVersion(target) + ' 吗？',
          '确认在线升级', { type: 'warning', confirmButtonText: '升级', cancelButtonText: '取消' },
        )
      } catch (e) { return }
      if (busy.value) return
      submitting.value = true
      try {
        const next = await api.startUpgrade(target)
        pendingTarget.value = target
        status.value = next
      } catch (e) {
        ElementPlus.ElMessage.error(e.message)
      } finally {
        submitting.value = false
        pollStatus()
      }
    }

    onMounted(() => {
      const completed = sessionStorage.getItem('livems_upgrade_completed')
      if (completed) {
        sessionStorage.removeItem('livems_upgrade_completed')
        ElementPlus.ElMessage.success('已升级到 ' + formatVersion(completed))
      }
      refreshVersion().catch(() => {})
      if (!store.isSuper) return
      checkRelease()
      pollStatus()
      releaseTimer = setInterval(checkRelease, 120000)
    })
    onUnmounted(() => {
      closed = true
      clearTimeout(statusTimer)
      clearInterval(releaseTimer)
    })

    return {
      store, version, visible, release, status, busy, checking, checkError,
      progress, formatVersion, open, checkRelease, start,
    }
  },
  template: `
    <div class="layout-version" :class="{ 'layout-version-compact': compact }">
      <span class="layout-version-value" :title="'当前版本 ' + formatVersion(version)">
        {{ formatVersion(version) }}
      </span>
      <el-button v-if="store.isSuper" link class="layout-upgrade-button"
                 :aria-label="release?.available ? '有新版本，打开在线升级' : '在线升级'"
                 :title="release?.available ? '有新版本' : '在线升级'" @click="open">
        <el-icon><Upload /></el-icon>
        <span v-if="!compact">{{ busy ? '正在升级' : (release?.available ? '有新版本' : '在线升级') }}</span>
      </el-button>
    </div>

    <el-dialog v-if="store.isSuper" v-model="visible" title="在线升级"
               :width="store.isMobile ? '92%' : '440px'" append-to-body>
      <dl class="upgrade-versions">
        <dt>当前版本</dt><dd>{{ formatVersion(version) }}</dd>
        <dt>最新正式版本</dt>
        <dd>
          <a v-if="release?.release_url" :href="release.release_url" target="_blank" rel="noopener">{{ formatVersion(release.latest_version) }}</a>
          <span v-else>—</span>
        </dd>
      </dl>
      <el-alert v-if="busy" :title="progress" type="info" :closable="false" show-icon />
      <el-alert v-else-if="status.state === 'failed'" title="上次升级未完成" type="error" :closable="false" show-icon
                description="可在服务器查看升级日志（journalctl -u streamswitch-panel-upgrade）。" />
      <el-alert v-else-if="checkError" :title="checkError" type="warning" :closable="false" show-icon />
      <el-alert v-else-if="release && !release.supported" title="此安装方式不支持在面板中升级"
                description="一键安装：在服务器执行 sudo streamswitch 升级；Docker 部署：在 docker-compose.yml 所在目录执行 docker compose pull && docker compose up -d"
                type="info" :closable="false" show-icon />
      <el-alert v-else-if="release && !release.available" title="当前已是最新正式版本"
                type="success" :closable="false" show-icon />
      <template #footer>
        <el-button :loading="checking" :disabled="busy" @click="checkRelease(true)">检查更新</el-button>
        <el-button v-if="release?.available" type="primary" :disabled="busy || checking || !!checkError"
                   @click="start">升级到 {{ formatVersion(release.latest_version) }}</el-button>
      </template>
    </el-dialog>
  `,
}
