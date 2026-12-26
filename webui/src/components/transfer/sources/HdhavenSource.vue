<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import SecretInput from '@/components/ui/SecretInput.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import ShareOutRow from './ShareOutRow.vue'
import AutoUnlockRows from './AutoUnlockRows.vue'
import FormActions from '@/components/ui/FormActions.vue'
import { resourcesApi } from '@/api'
import type { HdhavenForm, Re0BrowserState, Re0Checkin, Re0OpState } from '@/api/resources'
import { plainProps } from '@/utils/autofill'
import { toastError, useFeedback } from '@/composables/useFeedback'

/**
 * 栖影（hdhaven.com）：账号密码或 Cookie 登录（可以都开，Cookie 兜底）。浏览器（CloakBrowser）和 RE0 / 癫影共用同一个，
 * 下载 / 重新下载在 RE0 那张卡片上；这里只显示状态。
 */
const emit = defineEmits<{ changed: [] }>()
const { message } = useFeedback()
const shareOutRow = ref<InstanceType<typeof ShareOutRow> | null>(null)

const form = ref<HdhavenForm>({ username: '', password: '', auth_mode: 'password', cookie: '', use_proxy: false })
const MODES: { label: string; value: HdhavenForm['auth_mode'] }[] = [
  { label: '账号密码', value: 'password' },
  { label: 'Cookie', value: 'cookie' },
  { label: '账密 + Cookie 兜底', value: 'both' },
]
const usePassword = computed(() => form.value.auth_mode !== 'cookie')
const useCookie = computed(() => form.value.auth_mode !== 'password')
const cookieBad = ref(false)
const okAt = ref('')
let savedForm = ''
const saving = ref(false)
const checking = ref(false)
const account = ref<{ user?: string; points?: number; vip?: boolean } | null>(null)
const checkin = ref<Re0Checkin | null>(null)
const checkinSaving = ref(false)
const checkinRunning = ref(false)
const browser = ref<Re0BrowserState | null>(null)

const op = ref<Re0OpState | null>(null)
const opNow = ref(Date.now())
let opTimer: ReturnType<typeof setInterval> | undefined
const opText = computed(() => {
  if (!op.value) return '等待开始…'
  const secs = Math.max(0, Math.round(opNow.value / 1000 - op.value.since))
  return `${op.value.step}（${op.value.what}，已用 ${secs} 秒）`
})

function startOpPoll() {
  stopOpPoll()
  const tick = async () => {
    opNow.value = Date.now()
    try {
      const d = await resourcesApi.re0Browser()
      op.value = d.op ?? op.value
      browser.value = d.browser
    } catch {
      // 读不到进度不影响操作本身
    }
  }
  void tick()
  opTimer = setInterval(tick, 1000)
}

function stopOpPoll() {
  clearInterval(opTimer)
  opTimer = undefined
  op.value = null
}

const browserText = computed(() => {
  const b = browser.value
  if (!b) return '读取中…'
  switch (b.state) {
    case 'ready':
      return `已就绪（CloakBrowser ${b.version}，与 RE0 共用）`
    case 'missing':
      return '还没下载（保存账号后自动下载，约 210MB）'
    case 'downloading':
    case 'verifying':
    case 'extracting':
      return b.total > 0 ? `下载中 ${Math.floor((b.done / b.total) * 100)}%` : '下载中…'
    case 'error':
      return `下载失败：${b.error ?? ''}（到 RE0 设置里重新下载）`
    case 'unsupported':
      return b.error || '这个平台用不了'
  }
  return b.state
})

async function load() {
  try {
    const d = await resourcesApi.hdhavenConfig()
    form.value = {
      username: d.username ?? '',
      password: d.password ?? '',
      auth_mode: d.auth_mode ?? 'password',
      cookie: d.cookie ?? '',
      use_proxy: !!d.use_proxy,
    }
    cookieBad.value = !!d.cookie_bad
    okAt.value = d.ok_at ?? ''
    savedForm = JSON.stringify(form.value)
  } catch {
    // 首次使用尚无配置
  }
  await Promise.all([loadCheckin(), loadBrowser()])
}

/** 只刷新登录状态，不动表单里没保存的内容 */
async function loadStatus() {
  try {
    const d = await resourcesApi.hdhavenConfig()
    cookieBad.value = !!d.cookie_bad
    okAt.value = d.ok_at ?? ''
  } catch {
    // 状态读不到不影响操作本身
  }
}

async function loadBrowser() {
  try {
    browser.value = (await resourcesApi.re0Browser()).browser
  } catch {
    browser.value = null
  }
}

async function loadCheckin() {
  try {
    checkin.value = await resourcesApi.hdhavenCheckin()
  } catch {
    checkin.value = null
  }
}

async function save() {
  saving.value = true
  try {
    const d = await resourcesApi.hdhavenSaveConfig(form.value)
    savedForm = JSON.stringify(form.value)
    message.success(d?.message || '保存成功')
    emit('changed')
    await load()
    shareOutRow.value?.reload()
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    saving.value = false
  }
}

async function check() {
  const hasPassword = usePassword.value && !!form.value.username.trim() && !!form.value.password
  if (!hasPassword && !(useCookie.value && form.value.cookie)) {
    message.warning(form.value.auth_mode === 'cookie' ? '请先贴上栖影的 Cookie' : '请先填写栖影账号和密码')
    return
  }
  checking.value = true
  try {
    if (JSON.stringify(form.value) !== savedForm) {
      await resourcesApi.hdhavenSaveConfig(form.value)
      savedForm = JSON.stringify(form.value)
      message.info('配置有改动，已先保存')
      emit('changed')
    }
    startOpPoll()
    const d = await resourcesApi.hdhavenCheck()
    account.value = d
    message.success(d.message)
    await loadCheckin()
  } catch (e) {
    account.value = null
    toastError(e, '检查失败')
  } finally {
    stopOpPoll()
    checking.value = false
    await loadStatus()
  }
}

async function toggleCheckin(on: boolean) {
  if (!checkin.value) return
  checkinSaving.value = true
  try {
    await resourcesApi.hdhavenSaveCheckin(on)
    checkin.value.enabled = on
    message.success(on ? `已开启：每天 ${checkin.value.hour}:00 后自动签到` : '已关闭自动签到')
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    checkinSaving.value = false
  }
}

async function runCheckin() {
  checkinRunning.value = true
  startOpPoll()
  try {
    const d = await resourcesApi.hdhavenRunCheckin()
    message.success(d.message)
  } catch (e) {
    toastError(e, '签到失败')
  } finally {
    stopOpPoll()
    checkinRunning.value = false
    await loadCheckin()
  }
}

onMounted(load)
onBeforeUnmount(stopOpPoll)
</script>

<template>
  <FieldRow
    label="登录方式"
    wide
    tip="账号密码要过登录页的人机验证，有的网络过不去，这时改用 Cookie。选「账密 + Cookie 兜底」时先用账密，登不上再用 Cookie。已经登录着就不会重新登。"
  >
    <HSegmented v-model="form.auth_mode" :options="MODES" aria-label="栖影登录方式" />
  </FieldRow>

  <FieldRow
    v-if="usePassword"
    label="账号密码"
    wide
    tip="本站用浏览器以你的账号登录 hdhaven.com，调站点自己的接口查资源、预览文件、解锁、签到。资源列表按 TMDB 条目读，解锁花站内积分。密码只发给栖影。"
  >
    <div class="app-row">
      <HInput v-model="form.username" placeholder="用户名或邮箱" class="w220" :input-attrs="plainProps('hdhaven-username')" />
      <div class="w200">
        <SecretInput v-model="form.password" name="hdhaven-password" :reveal="{ key: 'hdhaven', field: 'password' }" placeholder="密码" />
      </div>
    </div>
  </FieldRow>

  <FieldRow
    v-if="useCookie"
    label="Cookie"
    wide
    tip="在自己的浏览器里登录 hdhaven.com，按 F12 打开「网络」，刷新页面，点开一条发往 hdhaven.com 的请求，复制请求头里整行 Cookie；也可以贴 Cookie 导出插件的 JSON。Cookie 等于登录凭证，只存在本站、只发给栖影。"
  >
    <SecretInput v-model="form.cookie" name="hdhaven-cookie" :reveal="{ key: 'hdhaven', field: 'cookie' }" placeholder="整行 Cookie，形如 a=1; b=2" />
    <div v-if="cookieBad" class="hint bad">这份 Cookie 已失效：重新登录栖影后贴新的</div>
    <div class="hint last">超过 6 小时没用过会自动保活一次。站点若设了固定有效期，到期仍要重新贴，失效时会推送通知。</div>
  </FieldRow>

  <FieldRow label="通过代理访问" tip="几个站共用同一个浏览器，这个开关和 RE0 设置里的是同一个，改一处两处都变。">
    <div class="app-row">
      <HSwitch v-model="form.use_proxy" aria-label="通过代理访问栖影" />
      <span class="hint">走「系统配置 → 代理」（默认直连）；RE0、癫影、不太灵会一起变</span>
    </div>
  </FieldRow>

  <FieldRow label="浏览器" tip="与 RE0 / 癫影网页登录共用同一个 CloakBrowser，下载与重新下载在「RE0」小节里。">
    <span class="state" :class="browser?.state">{{ browserText }}</span>
  </FieldRow>

  <FieldRow label="检查登录" tip="会真的打开浏览器登录一次，读出账号与积分。人机验证没通过后 30 分钟内不会自动再登，点这里可以马上重试。登录态存在浏览器的用户数据目录里，之后不用每次登录。">
    <div class="app-row">
      <HButton variant="tertiary" :loading="checking" @click="check">检查状态</HButton>
      <span v-if="account?.user" class="hint">
        {{ account.user }}　积分 <b>{{ account.points }}</b>{{ account.vip ? '　VIP' : '' }}
      </span>
    </div>
    <div v-if="okAt" class="hint last">上次确认登录有效：{{ okAt }}</div>
    <div v-if="checking" class="op">⏳ {{ opText }}</div>
  </FieldRow>

  <FieldRow
    label="每日签到"
    :tip="`开启后每天 ${checkin?.hour ?? 8}:00 之后自动签到一次（普通签到，不选赌狗签到），没签成一小时后再试，结果推送到消息通知。`"
  >
    <div class="app-row">
      <HSwitch
        :model-value="!!checkin?.enabled"
        :disabled="!checkin || checkinSaving"
        aria-label="自动签到"
        @update:model-value="toggleCheckin"
      />
      <HButton variant="tertiary" :loading="checkinRunning" :disabled="!!checkin?.blocked" @click="runCheckin">立即签到</HButton>
      <span v-if="checkin?.blocked" class="hint">{{ checkin.blocked }}</span>
      <span v-else-if="checkin?.done_today" class="hint">今天已签到</span>
    </div>
    <div v-if="checkinRunning" class="op">⏳ {{ opText }}</div>
    <div v-if="checkin?.last_result" class="hint last">上次（{{ checkin.last_result_at }}）：{{ checkin.last_result }}</div>
  </FieldRow>

  <ShareOutRow ref="shareOutRow" site="hdhaven" />

  <FormActions>
    <HButton variant="primary" :loading="saving" @click="save">保存配置</HButton>
  </FormActions>

  <AutoUnlockRows site="hdhaven" />
</template>

<style scoped>
.app-row {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
}
.w200 {
  width: 200px;
}
.w220 {
  width: 220px;
}
.hint {
  color: var(--muted);
  font-size: 12px;
}
.hint b {
  color: var(--foreground);
}
.hint.bad {
  margin-top: 6px;
  color: var(--danger);
}
.state {
  font-size: 13px;
}
.state.ready {
  color: var(--success);
}
.state.error,
.state.unsupported {
  color: var(--danger);
}
.op {
  margin-top: 6px;
  font-size: 12px;
  color: var(--accent);
}
.last {
  margin-top: 6px;
}
</style>
