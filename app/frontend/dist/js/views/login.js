// 登录页

import { api, setToken } from '../api.js'
import { store } from '../store.js'

const { ref, computed, onBeforeUnmount } = Vue
const { useRouter } = VueRouter

export default {
  name: 'LoginView',
  setup() {
    const router = useRouter()
    const form = ref({ username: '', password: '' })
    const loading = ref(false)
    const formRef = ref(null)
    // 登录冷却倒计时（服务端连续输错后返回 HTTP 429 + retry_after 秒数）
    const lockLeft = ref(0)
    let lockTimer = null
    const startLock = (secs) => {
      clearInterval(lockTimer)
      lockLeft.value = secs
      lockTimer = setInterval(() => {
        if (--lockLeft.value <= 0) { lockLeft.value = 0; clearInterval(lockTimer) }
      }, 1000)
    }
    onBeforeUnmount(() => clearInterval(lockTimer))
    const lockText = computed(() => {
      const s = lockLeft.value
      return s >= 60 ? `${Math.floor(s / 60)} 分 ${String(s % 60).padStart(2, '0')} 秒后可重试` : `${s} 秒后可重试`
    })

    const rules = {
      username: [{ required: true, message: '请输入用户名', trigger: 'blur' }],
      password: [{ required: true, message: '请输入密码', trigger: 'blur' }],
    }

    const submit = async () => {
      if (lockLeft.value > 0 || loading.value) return
      await formRef.value.validate().catch(() => Promise.reject())
      loading.value = true
      try {
        const s = await api.setupStatus().catch(() => null)
        if (s && s.need_setup) { store.needSetup = true; router.replace('/setup'); return }
        const data = await api.login(form.value.username.trim(), form.value.password)
        setToken(data.token)
        store.setUser(data.user)
        ElementPlus.ElMessage.success('登录成功')
        router.push('/')
      } catch (e) {
        if (e.status === 429 && e.data && e.data.retry_after > 0) startLock(e.data.retry_after)
        ElementPlus.ElMessage.error({ message: e.message || '登录失败', duration: e.status === 429 ? 5000 : 3000 })
      } finally {
        loading.value = false
      }
    }

    return { form, loading, formRef, rules, submit, lockLeft, lockText }
  },
  template: `
    <div class="login-page">
      <div class="login-card">
        <h1 class="login-title">流媒体管理系统</h1>
        <p class="login-subtitle">Stream Management System</p>
        <el-form ref="formRef" :model="form" :rules="rules" size="large" @submit.prevent="submit">
          <el-form-item prop="username">
            <el-input v-model="form.username" placeholder="用户名" prefix-icon="User" autocomplete="username" />
          </el-form-item>
          <el-form-item prop="password">
            <el-input v-model="form.password" type="password" placeholder="密码" prefix-icon="Lock"
                      show-password autocomplete="current-password" @keyup.enter="submit" />
          </el-form-item>
          <el-form-item style="margin-bottom:0">
            <el-button type="primary" style="width:100%" :loading="loading" :disabled="lockLeft > 0" @click="submit">{{ lockLeft > 0 ? lockText : '登 录' }}</el-button>
          </el-form-item>
        </el-form>
      </div>
    </div>
  `,
}
