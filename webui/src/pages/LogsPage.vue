<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HPopconfirm from '@/components/hero/HPopconfirm.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import { RefreshCw, Trash2 } from '@lucide/vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import { http } from '@/api'
import { systemApi } from '@/api'
import { toastError, useFeedback } from '@/composables/useFeedback'
import { logToneOf } from '@/utils/logTone'

const { message } = useFeedback()

const lines = ref<string[]>([])
const error = ref('')
const loading = ref(false)
const keyword = ref('')
/** 关掉自动刷新是为了能安心翻阅历史日志——3 秒一刷时滚动位置很难保持 */
const autoRefresh = ref(true)
const viewer = ref<HTMLElement | null>(null)

async function load(manual = false) {
  if (manual) loading.value = true
  try {
    const data = await systemApi.logs()
    const raw = typeof data.logs === 'string' ? data.logs : (data.logs ?? []).join('\n')
    // 后端按时间正序追加，这里倒序显示：最新的在最上面，不用每次滚到底
    lines.value = String(raw || '')
      .split('\n')
      .filter((l) => l.trim() !== '' && !l.includes('删除事件原始载荷'))
      .reverse()
    error.value = ''
  } catch (e) {
    error.value = e instanceof Error ? e.message : '加载失败'
  } finally {
    loading.value = false
  }
}

const filtered = computed(() => {
  const k = keyword.value.trim().toLowerCase()
  if (!k) return lines.value
  return lines.value.filter((l) => l.toLowerCase().includes(k))
})

const toneOf = logToneOf

// ---- 日志级别开关（log-level：simple / verbose / debug）----
// 三档的语义：
//   simple 只留关键节点与异常
//   verbose 加上过程性日志（整理/同步的每一步）
//   debug   再加上「本来就该跳过」的判定记录（入库回声、改名回声、容器条目），
//           排查「这张卡为什么没推」时才开
const logLevel = ref<'simple' | 'verbose' | 'debug'>('verbose')
const verbose = computed(() => logLevel.value !== 'simple')
const debug = computed(() => logLevel.value === 'debug')

async function loadLevel() {
  try {
    const v = await http.get<{ level?: string }>('/system/log-level')
    const lv = (v as { level?: string })?.level
    logLevel.value = lv === 'simple' || lv === 'debug' ? lv : 'verbose'
  } catch {
    logLevel.value = 'verbose'
  }
}

async function setLevel(next: 'simple' | 'verbose' | 'debug') {
  const prev = logLevel.value
  logLevel.value = next
  try {
    await systemApi.setLogLevel(next)
  } catch {
    logLevel.value = prev
  }
}

const toggleVerbose = (on: boolean) => void setLevel(on ? 'verbose' : 'simple')
const toggleDebug = (on: boolean) => void setLevel(on ? 'debug' : 'verbose')

onMounted(() => void loadLevel())

let timer: number | undefined
function startTimer() {
  stopTimer()
  if (autoRefresh.value) timer = window.setInterval(() => load(), 3000)
}
function stopTimer() {
  if (timer !== undefined) {
    clearInterval(timer)
    timer = undefined
  }
}

watch(autoRefresh, startTimer)

async function clear() {
  try {
    await systemApi.clearLogs()
    message.success('日志已清空')
    await load(true)
    nextTick(() => viewer.value?.scrollTo({ top: 0 }))
  } catch (e) {
    toastError(e, '清空失败')
  }
}

onMounted(() => {
  load(true)
  startTimer()
})
onUnmounted(stopTimer)
</script>

<template>
  <SectionCard title="任务日志" :hint="`共 ${filtered.length} 行`">
    <template #extra>
      <div class="tools">
        <div class="log-mode">
          <span class="log-mode-label">详细模式</span>
          <HSwitch :model-value="verbose" aria-label="详细日志模式" @update:model-value="toggleVerbose" />
        </div>
        <div v-if="verbose" class="log-mode">
          <span class="log-mode-label">调试</span>
          <HSwitch :model-value="debug" aria-label="调试日志" @update:model-value="toggleDebug" />
        </div>
        <HInput v-model="keyword" placeholder="过滤关键字" clearable class="filter" />
        <label class="auto">
          <HSwitch v-model="autoRefresh" />
          <span>自动刷新</span>
        </label>
        <HButton variant="tertiary" size="sm" :loading="loading" @click="load(true)">
          <template #icon><RefreshCw :size="14" /></template>
          刷新
        </HButton>
        <HPopconfirm @confirm="void clear()" danger>
<HButton variant="danger-soft" size="sm">
              <template #icon><Trash2 :size="14" /></template>
              清空
            </HButton>
<template #content>确定清空任务日志？清空后不可恢复（新日志会继续正常写入）。</template>
</HPopconfirm>
      </div>
    </template>

    <div ref="viewer" class="viewer">
      <p v-if="error" class="state err">{{ error }}</p>
      <p v-else-if="!filtered.length" class="state">{{ keyword ? '没有匹配的日志行' : '暂无日志' }}</p>
      <div v-for="(l, i) in filtered" v-else :key="i" class="line" :class="toneOf(l)">{{ l }}</div>
    </div>
  </SectionCard>
</template>

<style scoped>
.tools {
  display: flex;
  align-items: center;
  gap: 8px;
}
.filter {
  width: 180px;
}
.auto {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  color: var(--c-text-2);
  cursor: pointer;
  white-space: nowrap;
}

.viewer {
  height: calc(100vh - 230px);
  min-height: 320px;
  overflow: auto;
  padding: 12px 14px;
  border-radius: 16px;
  background: var(--surface-secondary);
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.75;
}

.line {
  white-space: pre-wrap;
  word-break: break-all;
  color: var(--c-text-2);
}
.line.ok {
  color: var(--c-success);
}
.line.err {
  color: var(--c-danger);
}
.line.warn {
  color: var(--c-warning);
}
.line.dim {
  color: var(--c-text-3);
}
/* 分类配色（用户 2026-12-06 指定，深色底可读） */
.line.ingest {
  color: #ffff99;
}
.line.notify {
  color: #4da6ff;
}
.line.probe {
  color: #dc73ff;
}
.line.delete {
  color: #f472b6;
}

.state {
  margin: 0;
  padding: 24px 0;
  text-align: center;
  color: var(--c-text-3);
}
.state.err {
  color: var(--c-danger);
}

@media (max-width: 720px) {
  .filter {
    width: 110px;
  }
  .auto span {
    display: none;
  }
}
</style>

<style scoped>
.log-mode {
  display: flex;
  align-items: center;
  gap: 8px;
}
.log-mode-label {
  font-size: 13px;
  color: var(--muted);
}
</style>
