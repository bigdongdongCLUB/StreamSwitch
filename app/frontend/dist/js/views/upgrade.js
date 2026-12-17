// 侧栏版本号与在线升级。升级状态由服务端维护，页面刷新后可继续查询。
import { api } from '../api.js'
import { store } from '../store.js'

const { ref, computed, onMounted, onUnmounted } = Vue
const runningStates = ['queued', 'downloading', 'installing', 'restarting', 'pulling', 'backup', 'verifying', 'rolling_back']
const stages = {
  queued: '正在启动升级任务…',
  downloading: '正在下载并校验安装包…',
  installing: '正在准备依赖并备份系统…',
  pulling: '正在拉取并核对 Docker 镜像…',
  backup: '正在备份数据库和配置，并复查直播状态…',
  verifying: '正在检查新容器的健康状态和运行版本…',
  rolling_back: '正在恢复原应用容器…',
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
    const pendingTarget = ref(sessionStorage.getItem('livems_upgrade_pending') || '')
    let closed = false
    let statusTimer, releaseTimer
    let polling = false
    let offlineSince = 0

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
        disconnected.value = next.state === 'offline' && !!pendingTarget.value
        if (disconnected.value) {
          if (!offlineSince) offlineSince = Date.now()
          if (Date.now() - offlineSince >= 30000) {
            next.state = 'failed'
            next.target_version = pendingTarget.value
            next.message = '无法连接 Updater，请检查 docker compose logs updater 后重新检查更新。'
            release.value = null
          }
        } else offlineSince = 0
        if (pendingTarget.value && (next.state === 'idle' || next.state === 'unsupported' ||
            (next.target_version && next.target_version !== pendingTarget.value))) {
          sessionStorage.removeItem('livems_upgrade_pending')
          pendingTarget.value = ''
        }
        if (runningStates.includes(next.state)) {
          if (!pendingTarget.value) visible.value = true
          pendingTarget.value = next.target_version
          sessionStorage.setItem('livems_upgrade_pending', pendingTarget.value)
        }
        status.value = next

        if (pendingTarget.value && next.target_version === pendingTarget.value) {
          if (next.state === 'success') {
            // 真实运行版本就绪后刷新静态资源。刷新后显示一次完成提示。
            const expected = pendingTarget.value
            if ((await refreshVersion()).replace(/^v/, '') === expected) {
              sessionStorage.removeItem('livems_upgrade_pending')
              sessionStorage.setItem('livems_upgrade_completed', expected)
              location.reload()
              return
            }
            next.state = 'failed'
            next.message = '运行版本与升级结果不符，请重新检查更新。'
          }
          if (next.state === 'failed') {
            sessionStorage.removeItem('livems_upgrade_pending')
            pendingTarget.value = ''
            visible.value = true
            checkRelease()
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
      if (!release.value?.supported || !release.value?.available || busy.value || checkError.value) return
      const target = release.value.latest_version
      try {
        await ElementPlus.ElMessageBox.confirm(
          (release.value.docker ? '请先停止推流、拉流、转推及制播任务。Updater 将备份数据库和配置并替换应用容器。' : '') +
          '升级期间会重启服务，并短暂中断面板访问。确定升级到 ' + formatVersion(target) + ' 吗？',
          '确认在线升级', { type: 'warning', confirmButtonText: '升级', cancelButtonText: '取消' },
        )
      } catch (e) { return }
      if (busy.value) return
      submitting.value = true
      try {
        const next = await api.startUpgrade(target)
        pendingTarget.value = target
        sessionStorage.setItem('livems_upgrade_pending', target)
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
      if (pendingTarget.value) visible.value = true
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
      <el-alert v-if="!busy && status.state === 'failed'" title="上次升级未完成" type="error" :closable="false" show-icon
                :description="status.message || '可在服务器查看升级日志（journalctl -u streamswitch-panel-upgrade）。'" />
      <el-alert v-if="!busy && checkError" :title="checkError" type="warning" :closable="false" show-icon />
      <el-alert v-else-if="!busy && release?.reason" :title="release.reason" type="warning" :closable="false" show-icon />
      <el-alert v-else-if="!busy && release && !release.supported" title="此安装方式不支持在面板中升级"
                description="在服务器执行 sudo streamswitch 升级。"
                type="info" :closable="false" show-icon />
      <el-alert v-else-if="!busy && release && !release.available && status.state !== 'failed'" title="当前已是最新正式版本"
                type="success" :closable="false" show-icon />
      <el-alert v-else-if="!busy && release?.docker && status.state !== 'failed'" title="Docker 在线升级已就绪" type="info" :closable="false"
                description="仅替换应用容器，保留数据卷、MySQL 和 Redis。请先停流并关闭已启用的任务。" />
      <template #footer>
        <el-button :loading="checking" :disabled="busy" @click="checkRelease(true)">检查更新</el-button>
        <el-button v-if="release?.supported && release.available" type="primary" :disabled="busy || checking || !!checkError"
                   @click="start">升级到 {{ formatVersion(release.latest_version) }}</el-button>
      </template>
    </el-dialog>
  `,
}
