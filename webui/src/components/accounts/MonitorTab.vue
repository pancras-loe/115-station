<script setup lang="ts">
/**
 * VICETK: 监控目录（对齐 ETK 实时监控功能区的 VICETK 风格实现）
 *
 * fsnotify 观察「监控目录列表」：新媒体文件落盘（去抖 500ms、忽略下载临时文件）
 * → 自动入 local 库台账（海报墙 / 刮削 / 翻译立即可用）。
 * 与「监控上传」（NFO 回传 115）职责不同、共存。
 */
import { computed, onMounted, ref } from 'vue'
import { FolderPlus, Trash2, Video, ChevronLeft, Check } from '@lucide/vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import TestBanner, { type BannerState } from '@/components/ui/TestBanner.vue'
import { http } from '@/api/client'
import { toastError, useFeedback } from '@/composables/useFeedback'

const { message } = useFeedback()

interface MonitorCfg {
  enabled: boolean
  paths: string[]
  extensions: string[]
}
interface DirItem {
  name: string
  path: string
  empty: boolean
}

const cfg = ref<MonitorCfg>({ enabled: false, paths: [], extensions: [] })
const running = ref(false)
const mediaRoot = ref('/media')
const loading = ref(true)
const saving = ref(false)
const newExt = ref('')

const banner = ref<BannerState | null>(null)
const savedJson = ref('')

/** 目录选择器（browse 模式）：sub 为空列根层 */
const treeShow = ref(false)
const treeSub = ref('')
const treeDirs = ref<DirItem[]>([])
const treeLoading = ref(false)

const dirty = computed(() => !!savedJson.value && JSON.stringify(cfg.value) !== savedJson.value)
const extsText = computed(() => (cfg.value.extensions.length ? cfg.value.extensions.join(' ') : '（默认视频全家桶）'))

async function load() {
  loading.value = true
  try {
    const d = await http.get<{ config: MonitorCfg; running: boolean; media_root: string }>('/vicetk/monitor')
    cfg.value = { ...d.config, paths: [...(d.config.paths ?? [])], extensions: [...(d.config.extensions ?? [])] }
    running.value = d.running
    mediaRoot.value = d.media_root
    savedJson.value = JSON.stringify(cfg.value)
    banner.value = null
  } catch (e) {
    toastError(e, '读配置失败')
  } finally {
    loading.value = false
  }
}
onMounted(load)

/** 打开目录选择器（复用 vicetkLocalPaths：mediaRoot 下的目录树） */
async function openTree(sub = '') {
  treeLoading.value = true
  treeShow.value = true
  try {
    const d = await http.get<{ root: string; sub: string; dirs: DirItem[] }>('/emby/local-paths', {
      params: sub ? { sub } : {},
    })
    treeSub.value = d.sub
    treeDirs.value = d.dirs
    mediaRoot.value = d.root
  } catch (e) {
    toastError(e, '读目录失败')
    treeShow.value = false
  } finally {
    treeLoading.value = false
  }
}

/** 选定当前浏览层为监控目录（绝对路径 = root + sub） */
function pickCurrent() {
  const abs = treeSub.value ? `${mediaRoot.value}/${treeSub.value}` : mediaRoot.value
  if (cfg.value.paths.includes(abs)) {
    banner.value = { status: 'err', title: '这个目录已经在监控列表里' }
    return
  }
  cfg.value.paths.push(abs)
  treeShow.value = false
  banner.value = null
}

function upLevel() {
  const parent = treeSub.value.split('/').slice(0, -1).join('/')
  openTree(parent)
}

function removePath(p: string) {
  cfg.value.paths = cfg.value.paths.filter((x) => x !== p)
}
function addExt() {
  let e = newExt.value.trim().toLowerCase()
  if (!e) return
  if (!e.startsWith('.')) e = '.' + e
  if (!cfg.value.extensions.includes(e)) cfg.value.extensions.push(e)
  newExt.value = ''
}
function removeExt(e: string) {
  cfg.value.extensions = cfg.value.extensions.filter((x) => x !== e)
}

async function save() {
  saving.value = true
  try {
    const d = await http.post<{ ok: boolean; message: string; running: boolean }>('/vicetk/monitor', cfg.value)
    message.success(d.message)
    running.value = d.running
    savedJson.value = JSON.stringify(cfg.value)
    banner.value = null
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="stack">
    <TestBanner v-if="banner" :state="banner" />

    <SectionCard
      title="实时监控"
      :hint="`fsnotify 观察 ${mediaRoot} 下（或其他挂载）的目录，新媒体文件落盘即入台账——海报墙、刮削、翻译马上可用。与「监控上传」（NFO 回传 115）互不影响`"
    >
      <FieldRow label="启用" tip="开了才真正开始监听。改目录列表、改扩展名后保存会自动重启引擎。">
        <div class="row-line">
          <HSwitch v-model="cfg.enabled" aria-label="启用监控" />
          <span v-if="running" class="running"><Video :size="13" />监控中</span>
        </div>
      </FieldRow>

      <div class="sub-title">监控目录</div>
      <p class="lead">点「添加目录」在目录树里选（容器内路径）。建议选 local 库的本地目录；STRM 目录不用监听（本站自己产的）。</p>
      <ul class="path-list">
        <li v-for="p in cfg.paths" :key="p" class="path-row">
          <code class="path-code">{{ p }}</code>
          <HButton variant="ghost" size="sm" @click="removePath(p)"><Trash2 :size="13" />移除</HButton>
        </li>
        <li v-if="!cfg.paths.length" class="empty">还没添加监控目录</li>
      </ul>
      <div class="add-row">
        <HButton size="sm" variant="secondary" @click="openTree('')"><FolderPlus :size="13" />添加目录</HButton>
      </div>

      <!-- 目录树选择浮层 -->
      <div v-if="treeShow" class="pick-panel">
        <p class="pick-title">
          <ChevronLeft v-if="treeSub" :size="14" style="cursor: pointer" @click="upLevel" />
          {{ mediaRoot }}<template v-if="treeSub"> / {{ treeSub }}</template>
          <HButton size="sm" variant="primary" class="text-btn" @click="pickCurrent"><Check :size="13" />就选这里</HButton>
        </p>
        <div class="tree-grid">
          <button
            v-for="d in treeDirs"
            :key="d.path"
            type="button"
            class="pick-path"
            :disabled="d.empty"
            @click="openTree(d.path)"
          >
            📁 {{ d.name }}<span v-if="d.empty" class="muted">（空）</span>
          </button>
        </div>
        <p v-if="!treeLoading && !treeDirs.length" class="empty">这个目录下没有子目录</p>
      </div>

      <div class="sub-title">监控扩展名</div>
      <p class="lead">当前：{{ extsText }}</p>
      <div class="ext-tags">
        <span v-for="e in cfg.extensions" :key="e" class="ext-tag">
          {{ e }}
          <button type="button" class="ext-x" @click="removeExt(e)">×</button>
        </span>
      </div>
      <div class="add-row">
        <HInput v-model="newExt" placeholder="如 .rmvb" aria-label="新扩展名" />
        <HButton size="sm" variant="secondary" @click="addExt">添加扩展名</HButton>
      </div>

      <p class="foot">
        下载中的临时文件（.part / .!qB / .crdownload / .tmp / .aria2）自动忽略；新文件静默 500ms 等下载写完才入账；
        小于 1MB 的当样本忽略。
      </p>
    </SectionCard>

    <div class="save-bar" :class="{ show: dirty }">
      <HButton variant="primary" :loading="saving" :disabled="!dirty" @click="save">保存并生效</HButton>
      <HButton v-if="dirty" variant="ghost" @click="load">放弃修改</HButton>
    </div>
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
/* 目录树选择浮层（与 EmbyTab 同款） */
.pick-panel {
  margin-top: 12px;
  border: 1px solid var(--bd-1, #ccc);
  border-radius: 8px;
  padding: 10px 12px;
  background: var(--bg-2, #fafafa);
}
.pick-title {
  margin: 0 0 8px;
  font-size: 13px;
  font-weight: 600;
  display: flex;
  align-items: center;
  gap: 6px;
  word-break: break-all;
}
.tree-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(160px, 1fr));
  gap: 6px;
}
.pick-path {
  font-family: inherit;
  font-size: 12.5px;
  background: none;
  border: 1px dashed var(--bd-1, #ccc);
  border-radius: 6px;
  padding: 4px 8px;
  cursor: pointer;
  word-break: break-all;
  text-align: left;
}
.pick-path:hover:not(:disabled) {
  border-style: solid;
}
.pick-path:disabled {
  opacity: 0.5;
  cursor: default;
}
.muted {
  color: var(--muted, #999);
}
.text-btn {
  margin-left: auto;
}
.row-line {
  display: flex;
  align-items: center;
  gap: 10px;
}
.running {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  color: var(--success, #2e7d32);
}
.sub-title {
  margin-top: 14px;
  padding-top: 10px;
  border-top: 1px dashed var(--bd-1, #ddd);
  font-size: 13px;
  font-weight: 600;
}
.lead {
  margin: 6px 0;
  font-size: 12.5px;
  color: var(--muted, #888);
  line-height: 1.6;
}
.path-list {
  list-style: none;
  margin: 0 0 8px;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.path-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border: 1px solid var(--bd-1, #ddd);
  border-radius: 8px;
}
.path-code {
  font-size: 13px;
  word-break: break-all;
}
.empty {
  font-size: 12.5px;
  color: var(--muted, #999);
  padding: 6px 2px;
}
.add-row {
  display: flex;
  gap: 8px;
  align-items: center;
}
.ext-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin: 6px 0 10px;
}
.ext-tag {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  padding: 2px 8px;
  border: 1px solid var(--bd-1, #ccc);
  border-radius: 999px;
}
.ext-x {
  border: none;
  background: none;
  cursor: pointer;
  color: var(--muted, #999);
  padding: 0;
  line-height: 1;
}
.ext-x:hover {
  color: var(--danger, #c62828);
}
.foot {
  margin: 12px 0 0;
  font-size: 12px;
  color: var(--muted, #999);
  line-height: 1.7;
}
.save-bar {
  display: flex;
  gap: 8px;
  opacity: 0;
  pointer-events: none;
  transition: opacity 0.2s;
}
.save-bar.show {
  opacity: 1;
  pointer-events: auto;
}
</style>
