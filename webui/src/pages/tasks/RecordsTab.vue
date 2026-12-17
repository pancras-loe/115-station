<script setup lang="ts">
import MediaTypeChip from '@/components/MediaTypeChip.vue'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  Ban,
  Check,
  ChevronDown,
  Copy,
  File as FileIcon,
  Folder,
  PencilLine,
  RefreshCw,
  RotateCcw,
  Trash2,
  X,
  Zap,
} from '@lucide/vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import HAlert from '@/components/hero/HAlert.vue'
import HModal from '@/components/hero/HModal.vue'
import { http } from '@/api/client'
const categoryShow=ref(false)
const categoryOptions=ref<{label:string;value:string}[]>([])
const categoryValue=ref<string|null>(null)
const categoryTarget=ref<OrganizeRecord|null>(null)
const categoryBusy=ref(false)
function canAssignCategory(r:OrganizeRecord){return r.tmdb_id>0&&r.stage==='classify'&&['unrecognized','failed'].includes(r.status)}
async function openCategory(r:OrganizeRecord){try{const d=await http.get<{options:{label:string;value:string}[]}>(`/organize/records/${r.id}/category`);categoryOptions.value=d.options;categoryValue.value=null;categoryTarget.value=r;categoryShow.value=true;manualShow.value=false}catch(e){toastError(e,'加载分类失败')}}
async function submitCategory(){if(!categoryTarget.value||!categoryValue.value)return;categoryBusy.value=true;try{await http.post(`/organize/records/${categoryTarget.value.id}/category`,{category:categoryValue.value});categoryShow.value=false;void reload()}catch(e){toastError(e,'指定分类失败')}finally{categoryBusy.value=false}}
const manualShow=ref(false)
const manualTarget=ref<OrganizeRecord|null>(null)
function openManual(r:OrganizeRecord){manualTarget.value=r;manualShow.value=true}
import HButton from '@/components/hero/HButton.vue'
import HCheckbox from '@/components/hero/HCheckbox.vue'
import HChip from '@/components/hero/HChip.vue'
import HPagination from '@/components/hero/HPagination.vue'
import HPopconfirm from '@/components/hero/HPopconfirm.vue'
import HSearchField from '@/components/hero/HSearchField.vue'
import HSelect from '@/components/hero/HSelect.vue'
import HSkeleton from '@/components/hero/HSkeleton.vue'
import HTabs from '@/components/hero/HTabs.vue'
import HTooltip from '@/components/hero/HTooltip.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import SourceLink from '@/components/ui/SourceLink.vue'
import RedoDialog from '@/components/organize/RedoDialog.vue'
import DupChoiceDialog from '@/components/organize/DupChoiceDialog.vue'
import DupScanDialog from '@/components/organize/DupScanDialog.vue'
import PosterImage from '@/components/PosterImage.vue'
import { organizeApi, resourcesApi } from '@/api'
import type { DupAction, OrganizeRecord, OrganizeRecordLink, ShareOutResult } from '@/api/organize'
import type { TmdbCandidate } from '@/api/resources'
import { toastError, useFeedback } from '@/composables/useFeedback'
import { useQueueStore } from '@/stores/queue'
import { recordStats, refreshRecordStats } from '@/stores/recordStats'
import { fullTime, relTime } from '@/utils/time'

/** 行上的「任务 #N」：交给任务中心打开那条任务的详情 */
const emit = defineEmits<{ openJob: [id: number] }>()

const { message } = useFeedback()
const queue = useQueueStore()
const route = useRoute()
const router = useRouter()

const rows = ref<OrganizeRecord[]>([])
const total = ref(0)
const page = ref(1)
const size = ref(20)
/** 从「开始整理」跳过来时带着 ?status=awaiting，直接落在待确认那一档 */
const status = ref((route.query.status as string) || (route.name==='manual-processing'?'manual':'all'))
const mediaType = ref('all')
const keyword = ref('')
const loading = ref(false)
/** 任务详情里「在整理记录中查看」跳过来时带 ?job_id=：只看这个任务涉及的记录 */
const jobFilter = computed(() => {
  const n = Number(route.query.job_id)
  return Number.isInteger(n) && n > 0 ? n : 0
})
/** 落点带上附加媒体库的库名（主库不带，和原来一样）：几个库里可能有同名的分类目录 */
const libDir = (r: { target_dir: string; lib_name?: string }) => (r.lib_name ? `${r.lib_name}/${r.target_dir}` : r.target_dir)

/** 网盘文件页片目「整理记录」跳过来时带 ?target_dir=：只看这个片目的记录 */
const dirFilter = computed(() => (typeof route.query.target_dir === 'string' ? route.query.target_dir : ''))
/** 订阅详情里「整理记录」跳过来时带 ?link_id=：只看这条来源链接认领到的记录 */
const linkFilter = computed(() => {
  const n = Number(route.query.link_id)
  return Number.isInteger(n) && n > 0 ? n : 0
})

type TagType = 'success' | 'warning' | 'error' | 'info' | 'default'

/** 筛选栏：顺序即显示顺序。「需要处理」「待确认」是用户最常点的两档，排在最前 */
const FILTERS: { key: string; label: string; type: TagType }[] = [
  { key: 'all', label: '全部', type: 'default' },
  { key: 'manual', label: '待手动处理', type: 'warning' },
  { key: 'awaiting', label: '待确认', type: 'warning' },
  { key: 'problem', label: '需要处理', type: 'error' },
  { key: 'staged', label: '已指定', type: 'info' },
  { key: 'success', label: '成功', type: 'success' },
  { key: 'exists', label: '已存在 / 不洗版', type: 'info' },
  { key: 'unrecognized', label: '未识别', type: 'warning' },
  { key: 'failed', label: '失败', type: 'error' },
]

const TYPE_OPTIONS = [
  { label: '全部类型', value: 'all' },
  { label: '电影', value: 'movie' },
  { label: '剧集', value: 'tv' },
]

const SIZE_OPTIONS = [20, 50, 100]

/** 筛选栏用页签的样子：每档带条数，「待确认」「需要处理」的角标用实色，有货时一眼看得到 */
const filterTabs = computed(() =>
  FILTERS.map((f) => ({
    value: f.key,
    label: f.label,
    count: recordStats.value[f.key] ?? 0,
    countTone:
      f.key === 'awaiting' ? ('warning' as const) : f.key === 'problem' ? ('danger' as const) : ('accent' as const),
  })),
)

/** 状态语义 → HeroUI chip 颜色 */
function chipColor(t?: TagType) {
  return ({ success: 'success', warning: 'warning', error: 'danger', info: 'accent' } as const)[
    t as 'success' | 'warning' | 'error' | 'info'
  ] ?? 'default'
}

const STATUS_META: Record<string, { text: string; type: TagType }> = {
  awaiting: { text: '待确认', type: 'warning' },
  success: { text: '成功', type: 'success' },
  exists: { text: '已存在', type: 'info' },
  unrecognized: { text: '未识别', type: 'warning' },
  failed: { text: '失败', type: 'error' },
}

/**
 * 状态文案。「已存在」状态里有两种：同一份文件（sha1 相同）真的已经在库里，
 * 和洗版判输没换（stage=wash，老记录看「没换：」开头）—— 后者叫「不洗版」，混成一个词会被读成库里就是这一份
 */
function statusText(r: OrganizeRecord) {
  if (r.status === 'exists' && (r.stage === 'wash' || /^(没换|不洗版)：/.test(r.message ?? ''))) return '不洗版'
  return STATUS_META[r.status]?.text ?? r.status
}

const STAGE_TEXT: Record<string, string> = {
  recognize: '识别阶段',
  move: '搬移阶段',
  strm: 'STRM 阶段',
  scrape: '刮削阶段',
  confirm: '人工确认',
  moved: '已移出媒体库',
}

const KIND_TEXT: Record<string, string> = {
  video: '视频',
  subtitle: '字幕',
  meta: '元数据',
  junk: '其他',
}

async function load() {
  loading.value = true
  try {
    const d = await organizeApi.listRecords({
      status: status.value,
      type: mediaType.value === 'all' ? '' : mediaType.value,
      q: keyword.value.trim(),
      job_id: jobFilter.value || undefined,
      target_dir: dirFilter.value || undefined,
      link_id: linkFilter.value || undefined,
      page: page.value,
      size: size.value,
    })
    rows.value = d.data ?? []
    total.value = d.total ?? 0
    // 翻页/筛选后，已不在当前页的勾选没有意义，按当前页收敛
    const visible = new Set(rows.value.map((r) => r.id))
    selected.value = new Set([...selected.value].filter((id) => visible.has(id)))
  } catch (e) {
    toastError(e, '读取整理记录失败')
  } finally {
    loading.value = false
  }
}

/** 列表 + 角标一起刷：确认/忽略/删除都会改变各档的条数 */
async function reload() {
  await Promise.all([load(), refreshRecordStats()])
}

function refilter() {
  page.value = 1
  void load()
}

function pickStatus(key: string) {
  if (status.value === key) return
  status.value = key
  selected.value = new Set()
  refilter()
}

function onPageChange(n: number) {
  page.value = n
  void load()
}

function onSizeChange(n: number) {
  size.value = n
  refilter()
}

onMounted(reload)
watch([jobFilter, dirFilter, linkFilter], refilter)

function clearJobFilter() {
  const { job_id: _jobId, ...rest } = route.query
  void router.replace({ query: rest })
}
function clearDirFilter() {
  const { target_dir: _dir, ...rest } = route.query
  void router.replace({ query: rest })
}
function clearLinkFilter() {
  const { link_id: _link, ...rest } = route.query
  void router.replace({ query: rest })
}
// 重新整理 / 确认入库都进任务队列异步执行：任务跑完再刷新列表，结果才落在记录上
const offFinished = queue.onFinished((j) => {
  if (['redo', 'confirm', 'ignore', 'deepdel', 'organize', 'orgpick', 'libredo', 'libepisode', 'filemove', 'transfer'].includes(j.kind)) void reload()
})
onUnmounted(offFinished)

function humanSize(n?: number) {
  if (!n) return ''
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${units[i]}`
}

/** 成功记录的消息就是「→ 入库目录」，与上面那行重复；待确认的原因已经在 plan 那行 */
function showMsg(r: OrganizeRecord) {
  if (!r.message || r.status === 'awaiting') return false
  return !(r.status === 'success' && r.message.startsWith('→'))
}


// ---- 文件清单展开 ----
const expanded = ref(new Set<number>())
function toggleFiles(id: number) {
  const s = new Set(expanded.value)
  if (s.has(id)) s.delete(id)
  else s.add(id)
  expanded.value = s
}

// 不再因为「后台有任务在跑」禁用按钮：点了就是入队，由任务队列排队执行
const busy = computed(() => acting.value !== 0 || batching.value)

/** 这条记录是否已在任务队列里（排队中 / 执行中） */
function queuedJob(r: OrganizeRecord) {
  return queue.recordJob(r.id)
}

// ---- 勾选与统一提交 ----
const selected = ref(new Set<number>())
/**
 * 能提交的：暂存了指定的（任意状态），或已识别出 TMDB 条目的待确认记录。
 * 前者按暂存的指定执行，后者按识别结果确认入库（后端 planSubmit 同一套口径）
 */
function canSubmit(r: OrganizeRecord) {
  if (needsDupPick(r)) return false // 同片多份要先选留哪份，批量提交帮不了它
  if (needsWashPick(r) && !(r.pending_tmdb_id ?? 0)) return false // 洗版待确认要先答强制洗版还是按已存在
  return (r.pending_tmdb_id ?? 0) > 0 || (r.status === 'awaiting' && r.tmdb_id > 0)
}

/** 同片多份待选、还没提交过选择（待确认的新条目，或重新整理撞名停下的已整理条目） */
function needsDupPick(r: OrganizeRecord) {
  return !!r.hold_dup && !Object.keys(r.dup_picked ?? {}).length
}
/** 洗版待确认、还没答过 */
function needsWashPick(r: OrganizeRecord) {
  return !!r.hold_wash && !r.wash_choice
}
const confirmable = computed(() => rows.value.filter(canSubmit))
const allPicked = computed(
  () => confirmable.value.length > 0 && confirmable.value.every((r) => selected.value.has(r.id)),
)
const somePicked = computed(() => selected.value.size > 0 && !allPicked.value)

function toggleSelect(id: number, on: boolean) {
  const s = new Set(selected.value)
  if (on) s.add(id)
  else s.delete(id)
  selected.value = s
}
function toggleAll(on: boolean) {
  selected.value = on ? new Set(confirmable.value.map((r) => r.id)) : new Set()
}

const batching = ref(false)
async function submitSelected() {
  const ids = [...selected.value]
  if (!ids.length) return
  batching.value = true
  try {
    const d = await organizeApi.submitRecords(ids)
    message.success(d.message)
    selected.value = new Set()
    for (const id of d.job_ids ?? []) void queue.submitted(id)
    await reload() // 暂存已清空，行上的「将改为」要消失
  } catch (e) {
    toastError(e, '提交失败')
  } finally {
    batching.value = false
  }
}

/** 暂存指定：只记在记录上，不执行；勾选后统一提交 */
async function doStage(pick: TmdbCandidate) {
  const target = pickTarget.value
  if (!target) return
  pickShow.value = false
  const label = pick.year ? `${pick.title} (${pick.year})` : pick.title
  try {
    const d = await organizeApi.setPending(target.id, { tmdbId: pick.id, mediaType: pick.media_type, label })
    message.success(d.message)
    selected.value = new Set([...selected.value, target.id]) // 暂存了多半就是要提交的，顺手勾上
    await reload()
  } catch (e) {
    toastError(e, '暂存失败')
  }
}

async function unstage(r: OrganizeRecord) {
  try {
    await organizeApi.setPending(r.id)
    toggleSelect(r.id, false)
    await reload()
  } catch (e) {
    toastError(e, '撤销失败')
  }
}

/** 正在处理的那一行（确认 / 忽略 / 深度删除），用来给按钮上 loading */
const acting = ref(0)

async function confirmOne(r: OrganizeRecord) {
  acting.value = r.id
  try {
    const d = await organizeApi.confirmRecord(r.id)
    message.success(d.message)
    await queue.submitted(d.job_id)
  } catch (e) {
    toastError(e, '确认失败')
  } finally {
    acting.value = 0
  }
}

// ---- 洗版待确认：手动提交的不如库里的，强制洗版 / 不洗版（都走确认入库的执行器） ----
async function doWash(r: OrganizeRecord, choice: 'force' | 'skip') {
  acting.value = r.id
  try {
    const d = await organizeApi.submitWashChoice(r.id, choice)
    message.success(d.message)
    await queue.submitted(d.job_id)
    await reload()
  } catch (e) {
    toastError(e, '提交失败')
  } finally {
    acting.value = 0
  }
}

async function ignoreOne(r: OrganizeRecord) {
  acting.value = r.id
  try {
    const d = await organizeApi.ignoreRecord(r.id)
    message.success(d.message)
    await queue.submitted(d.job_id)
  } catch (e) {
    toastError(e, '忽略失败')
  } finally {
    acting.value = 0
  }
}

// ---- 同片多份：选留哪份（DupChoiceDialog）。待确认的走确认入库，重新整理撞名停下的按暂存的条目再整理一次 ----
function dupNote(r: OrganizeRecord) {
  const n = r.dup_list?.length ?? 0
  const head = r.dup_list?.[0]
  const what = head?.episode || '有一组'
  const labels = (head?.files ?? []).map((f) => f.label).filter(Boolean)
  const tail = labels.length === head?.files.length ? `（${labels.join(' / ')}）` : ''
  return `重新整理停下了：${what} 有几份不同的文件改名后会重名${tail}${n > 1 ? `，共 ${n} 组` : ''}，选完按「${r.pending_label || r.title}」再整理一次`
}

const dupShow = ref(false)
/** 库内同片多份体检弹窗 */
const scanShow = ref(false)
const dupTarget = ref<OrganizeRecord | null>(null)

function openDup(r: OrganizeRecord) {
  dupTarget.value = r
  dupShow.value = true
}

async function doDup(actions: DupAction[]) {
  const target = dupTarget.value
  if (!target) return
  dupShow.value = false
  acting.value = target.id
  try {
    const d = await organizeApi.submitDupChoice(target.id, actions)
    message.success(d.message)
    await queue.submitted(d.job_id)
    await reload()
  } catch (e) {
    toastError(e, '提交选择失败')
  } finally {
    acting.value = 0
  }
}

// ---- 指定 TMDB 条目：已整理的走「重新整理」，待确认的走「按指定条目入库」 ----
const pickShow = ref(false)
const pickTarget = ref<OrganizeRecord | null>(null)
const pickMode = computed(() => (pickTarget.value?.status === 'awaiting' ? 'confirm' : 'redo'))

function openPick(r: OrganizeRecord) {
  pickTarget.value = r
  pickShow.value = true
}

async function doPick(pick: TmdbCandidate) {
  const target = pickTarget.value
  if (!target) return
  pickShow.value = false
  acting.value = target.id
  const confirming = target.status === 'awaiting'
  const label = pick.year ? `${pick.title} (${pick.year})` : pick.title
  try {
    const d = confirming
      ? await organizeApi.confirmRecord(target.id, { tmdbId: pick.id, mediaType: pick.media_type, label })
      : await organizeApi.redoRecord(target.id, pick.id, pick.media_type, label)
    message.success(d.message)
    await queue.submitted(d.job_id)
  } catch (e) {
    toastError(e, confirming ? '提交入库失败' : '提交重新整理失败')
  } finally {
    acting.value = 0
  }
}

/**
 * 深度删除：删这条记录整理出来的**网盘源文件**，与下面 removeRecord（只删记录）
 * 完全两回事，所以按钮文案、颜色、确认框都要把差别摆明。
 */
async function deepDeleteRecord(r: OrganizeRecord) {
  acting.value = r.id
  try {
    const d = await organizeApi.deepDeleteRecord(r.id)
    message.success(d.message)
    await queue.submitted(d.job_id)
  } catch (e) {
    toastError(e, '深度删除失败')
  } finally {
    acting.value = 0
  }
}

async function removeRecord(r: OrganizeRecord) {
  try {
    await organizeApi.deleteRecord(r.id)
    await reload()
  } catch (e) {
    toastError(e, '删除失败')
  }
}

const clearHint = computed(() => {
  const label = FILTERS.find((f) => f.key === status.value)?.label ?? '全部'
  const tail =
    status.value === 'awaiting'
      ? '条目仍留在转存/待整理目录里，下次整理会重新识别并再次等待确认。'
      : '只删记录，网盘与本地文件不受影响。'
  return `清空「${label}」下的所有记录？${tail}`
})

async function clearAll() {
  try {
    const d = await organizeApi.clearRecords(status.value)
    message.success(d.message || '已清空')
    page.value = 1
    await reload()
  } catch (e) {
    toastError(e, '清空失败')
  }
}

// 贴链接转存的分享发到 RE0 / 癫影的结果；还没处理的站显示「待分享」
type ShareOutView = Omit<ShareOutResult, 'status'> & { status: ShareOutResult['status'] | 'pending' }
function shareOutsOf(link?: OrganizeRecordLink): ShareOutView[] {
  if (!link?.share_out) return []
  const done = new Map((link.share_outs ?? []).map((o) => [o.site, o]))
  return link.share_out
    .split(',')
    .filter((s): s is ShareOutResult['site'] => s === 're0' || s === 'dian')
    .map((site) => done.get(site) ?? { site, status: 'pending', message: '整理完、认出是哪一部之后分享', points: 0, attempts: 0 })
}
function shareOutText(o: ShareOutView): string {
  const name = o.site === 'dian' ? '癫影' : 'RE0'
  switch (o.status) {
    case 'done':
      return `已分享到${name}${o.points > 0 ? `（+${o.points} 积分）` : ''}`
    case 'skipped':
      return `未分享到${name}`
    case 'failed':
      return `分享到${name}失败`
  }
  return `待分享到${name}`
}
</script>

<template>
  <div class="stack">
    <SectionCard v-if="route.name==='manual-processing'" title="手动处理" hint="人工确认、未识别及洗版待确认在此处理"><div style="overflow:auto"><table style="width:100%;text-align:left"><thead><tr><th>影片名称</th><th>TMDB ID</th><th>类别</th><th>处理说明</th><th>操作</th></tr></thead><tbody><tr v-for="r in rows" :key="r.id"><td>{{ r.title||r.source }}</td><td>{{ r.tmdb_id||'待指定' }}</td><td>{{ r.media_type==='movie'?'电影':r.media_type==='tv'?'剧集':'待识别' }}</td><td>{{ r.message }}</td><td><HButton @click="openManual(r)">手动处理</HButton></td></tr></tbody></table></div><HPagination v-model:page="page" :page-size="size" :total="total" @update:page="load"/></SectionCard>
    <SectionCard v-else title="整理记录" hint="每次整理的留痕；待确认的条目在这里确认或改指定后入库">
      <HAlert
        v-if="(recordStats.awaiting || 0) > 0 && status !== 'awaiting'"
        status="warning"
        class="banner"
        :title="`有 ${recordStats.awaiting} 项等你确认后入库`"
      >
        识别已经完成，文件还留在转存/待整理目录里，确认之前不会搬动。
        <template #actions>
          <HButton size="sm" variant="primary" @click="pickStatus('awaiting')">去确认</HButton>
        </template>
      </HAlert>

      <HTabs
        :model-value="status"
        :items="filterTabs"
        class="filters"
        @update:model-value="pickStatus"
      />

      <div v-if="jobFilter" class="job-filter">
        <span>只看任务 #{{ jobFilter }} 涉及的记录</span>
        <button type="button" class="job-link" @click="emit('openJob', jobFilter)">任务详情</button>
        <HButton size="sm" variant="ghost" icon-only aria-label="取消任务筛选" @click="clearJobFilter">
          <X :size="14" />
        </HButton>
      </div>
      <div v-if="dirFilter" class="job-filter">
        <span>只看片目「{{ dirFilter }}」的记录</span>
        <HButton size="sm" variant="ghost" icon-only aria-label="取消片目筛选" @click="clearDirFilter">
          <X :size="14" />
        </HButton>
      </div>
      <div v-if="linkFilter" class="job-filter">
        <span>只看订阅提交的这条资源（来源链接 #{{ linkFilter }}）整理出的记录</span>
        <HButton size="sm" variant="ghost" icon-only aria-label="取消来源筛选" @click="clearLinkFilter">
          <X :size="14" />
        </HButton>
      </div>

      <div class="toolbar">
        <div class="type">
          <HSelect v-model="mediaType" :options="TYPE_OPTIONS" aria-label="媒体类型" @update:model-value="refilter" />
        </div>
        <HSearchField
          v-model="keyword"
          class="kw"
          placeholder="原名 / 片名 / 入库目录 / 来源链接 / TMDB ID"
          @search="refilter"
        />
        <HButton variant="tertiary" class="query-btn" @click="refilter">查询</HButton>
        <HTooltip content="刷新">
          <HButton variant="ghost" icon-only :loading="loading" aria-label="刷新" @click="reload">
            <RefreshCw />
          </HButton>
        </HTooltip>
        <span class="grow" />
        <HButton variant="tertiary" title="找出库里已经并排的同一集几份（两份同名、被 115 改成 xxx(1) 的）" @click="scanShow = true">
          <template #icon><Copy /></template>
          <span class="btn-label">库内同片多份</span>
        </HButton>
        <HPopconfirm danger confirm-text="清空" :disabled="!total" @confirm="clearAll">
          <HButton variant="danger-soft" :disabled="!total">
            <template #icon><Trash2 /></template>
            <span class="btn-label">清空</span>
          </HButton>
          <template #content>{{ clearHint }}</template>
        </HPopconfirm>
      </div>

      <div v-if="confirmable.length" class="batch">
        <HCheckbox :checked="allPicked" :indeterminate="somePicked" @update:checked="toggleAll">
          全选本页可提交的 {{ confirmable.length }} 项
        </HCheckbox>
        <span class="dim batch-hint">「重新整理 / 重新指定」里点「暂存」可以先改好多条，再一起提交</span>
        <span class="grow" />
        <span v-if="selected.size" class="dim">已选 {{ selected.size }} 项</span>
        <HButton
          variant="primary"
          size="sm"
          :disabled="!selected.size || busy"
          :loading="batching"
          @click="submitSelected"
        >
          <template #icon><Check /></template>
          提交到队列
        </HButton>
      </div>

      <div class="list-wrap" :class="{ 'is-loading': loading && rows.length }" :aria-busy="loading">
        <div v-if="loading && !rows.length" class="list">
          <div v-for="i in 4" :key="i" class="row row-skel">
            <HSkeleton width="46px" height="69px" radius="10px" />
            <div class="skel-lines">
              <HSkeleton width="45%" height="14px" radius="999px" />
              <HSkeleton width="80%" height="11px" radius="999px" />
              <HSkeleton width="60%" height="11px" radius="999px" />
            </div>
          </div>
        </div>

        <EmptyState
          v-else-if="!rows.length"
          :text="
            status === 'awaiting'
              ? '没有待确认的条目'
              : status === 'all' && !keyword && mediaType === 'all'
                ? '还没有整理记录，跑一次自动整理就会出现'
                : '当前筛选下没有记录'
          "
        />

        <ul v-else class="list">
          <li
            v-for="r in rows"
            :key="r.id"
            class="row"
            :class="{ 'row-awaiting': r.status === 'awaiting', picked: selected.has(r.id) }"
          >
            <div v-if="r.status === 'awaiting' || r.pending_tmdb_id" class="pick">
              <HCheckbox
                :checked="selected.has(r.id)"
                :disabled="!canSubmit(r)"
                :aria-label="`选择 ${r.title || r.source}`"
                @update:checked="(v: boolean) => toggleSelect(r.id, v)"
              />
            </div>

            <PosterImage
              class="poster"
              :src="r.poster_path ? resourcesApi.tmdbImageUrl(r.poster_path, 'w92') : null"
              :alt="r.title"
              :icon="r.source_kind === 'dir' ? Folder : FileIcon"
              :icon-size="18"
            />

            <div class="main">
              <div class="head">
                <HChip :color="chipColor(STATUS_META[r.status]?.type)">
                  {{ statusText(r) }}
                </HChip>
                <HChip v-if="queuedJob(r)?.status === 'running'" color="accent">执行中</HChip>
                <HChip v-else-if="queuedJob(r)" :title="queuedJob(r)?.title">排队中 · 第 {{ queuedJob(r)?.position }} 位</HChip>
                <b v-if="r.title" class="title">{{ r.title }}</b>
                <b v-else class="title untitled">未识别</b>
                <span v-if="r.year" class="dim">{{ r.year }}</span>
                <MediaTypeChip :type="r.media_type" />
                <a
                  v-if="r.tmdb_id"
                  class="dim link"
                  :href="`https://www.themoviedb.org/${r.media_type}/${r.tmdb_id}`"
                  target="_blank"
                  rel="noopener"
                  >tmdb={{ r.tmdb_id }}</a
                >
                <HChip v-if="r.stage === 'moved'" color="warning" :title="r.message">已移出媒体库</HChip>
                <HChip v-if="r.hold_dup" color="warning">同片多份</HChip>
                <HChip v-if="r.hold_wash && r.status === 'awaiting'" color="warning">洗版待确认</HChip>
                <HChip v-if="r.hold_twin && r.status === 'awaiting'" color="warning">同名待确认</HChip>
                <HChip v-if="r.manual_tmdb" color="success">手动指定</HChip>
                <template v-else-if="r.recog_via">
                  <HTooltip v-if="r.ai_note" :content="r.ai_note">
                    <span tabindex="0" class="chip-trigger">
                      <HChip :color="(r.ai_score ?? 0) >= 80 ? 'accent' : 'warning'">
                        {{ r.recog_via === 'ai_pick' ? 'AI 选定' : 'AI 识别' }} {{ r.ai_score ?? 0 }} 分
                      </HChip>
                    </span>
                  </HTooltip>
                  <HChip v-else :color="(r.ai_score ?? 0) >= 80 ? 'accent' : 'warning'">
                    {{ r.recog_via === 'ai_pick' ? 'AI 选定' : 'AI 识别' }} {{ r.ai_score ?? 0 }} 分
                  </HChip>
                </template>
                <span v-if="r.stage && r.stage !== 'wash' && r.status !== 'success' && r.status !== 'awaiting'" class="dim">
                  {{ STAGE_TEXT[r.stage] ?? r.stage }}
                </span>
              </div>

              <div class="src" :title="r.source">
                <Folder v-if="r.source_kind === 'dir'" :size="13" class="src-icon" />
                <FileIcon v-else :size="13" class="src-icon" />
                <span class="src-text">{{ r.source }}</span>
              </div>
              <SourceLink v-if="r.link" class="from" :link="r.link.url" :kind="r.link.kind" />

              <!-- 待确认：最要紧的是「会被整理成什么、放到哪」，单独一行突出 -->
              <div
                v-if="r.status === 'awaiting'"
                class="plan"
                :class="{ 'plan-miss': !r.tmdb_id || needsDupPick(r) || needsWashPick(r) }"
              >
                <template v-if="r.hold_dup">{{ r.message }}</template>
                <template v-else-if="r.hold_wash">
                  {{ r.wash_choice ? `已选「${r.wash_choice === 'force' ? '强制洗版' : '不洗版'}」，排队中` : r.message }}
                </template>
                <template v-else-if="r.tmdb_id">
                  <span class="plan-label">将入库到</span>
                  <code class="plan-dir">{{ r.target_dir ? libDir(r) : '（确认时按模板生成）' }}</code>
                </template>
                <template v-else>{{ r.message || '未能自动识别，请重新指定 TMDB 条目' }}</template>
              </div>
              <!-- 同名停下：列出几部同名、各自的 tmdb 编号，用户据此判断是不是暂定的那部 -->
              <div v-if="r.status === 'awaiting' && r.hold_twin && r.tmdb_id" class="plan plan-miss">{{ r.message }}</div>

              <!-- 洗版待确认：新来的 / 库里的逐个列出，用户据此决定换不换 -->
              <ul v-if="r.status === 'awaiting' && r.hold_wash && r.wash_list?.length" class="wash-list">
                <li v-for="w in r.wash_list.slice(0, 5)" :key="w.fid">
                  <div class="wash-row"><span class="wash-tag">新</span><span class="wash-name" :title="w.name">{{ w.name }}</span></div>
                  <div v-if="w.old" class="wash-row">
                    <span class="wash-tag old">库里</span><span class="wash-name" :title="w.old">{{ w.old }}</span>
                  </div>
                  <div v-if="w.why" class="wash-why">{{ w.why }}</div>
                </li>
                <li v-if="r.wash_list.length > 5" class="wash-why">…另有 {{ r.wash_list.length - 5 }} 个</li>
              </ul>

              <!-- 重新整理撞名停下的已整理条目：选完按选择再整理一次 -->
              <div v-if="r.hold_dup && r.status !== 'awaiting'" class="plan plan-miss">{{ dupNote(r) }}</div>

              <div v-if="r.pending_tmdb_id && !r.hold_dup" class="plan plan-staged">
                <span class="plan-label">已指定，待提交</span>
                <b>{{ r.pending_label || `${r.pending_media_type}/${r.pending_tmdb_id}` }}</b>
                <button type="button" class="link-btn" @click="unstage(r)">撤销</button>
              </div>

              <div class="meta">
                <!-- 精确时间放 title：触屏没有 hover，长按也能看到 -->
                <span :title="fullTime(r.created_at)">{{ relTime(r.created_at) }}</span>
                <span v-if="r.target_dir && r.status !== 'awaiting'" class="meta-dir" :title="libDir(r)">
                  → {{ libDir(r) }}
                </span>
                <span v-if="r.category">{{ r.category }}</span>
                <span v-if="r.video_count">视频 {{ r.video_count }}</span>
                <span v-if="r.strm_created">STRM {{ r.strm_created }}</span>
                <span v-if="r.total_size">{{ humanSize(r.total_size) }}</span>
                <span v-if="r.redo_count">重做 {{ r.redo_count }} 次</span>
                <span v-if="r.link?.source">经 {{ r.link.source }} 提交</span>
                <span
                  v-for="o in shareOutsOf(r.link)"
                  :key="o.site"
                  class="share-out"
                  :class="o.status"
                  :title="o.message || undefined"
                  >{{ shareOutText(o) }}</span
                >
                <button
                  v-if="r.job_id"
                  type="button"
                  class="job-link"
                  title="最近一次处理这条记录的任务"
                  @click="emit('openJob', r.job_id)"
                >
                  任务 #{{ r.job_id }}
                </button>
                <button
                  v-if="r.file_list?.length"
                  type="button"
                  class="files-toggle"
                  :class="{ open: expanded.has(r.id) }"
                  :aria-expanded="expanded.has(r.id)"
                  @click="toggleFiles(r.id)"
                >
                  文件 {{ r.file_list.length }}<ChevronDown :size="13" />
                </button>
              </div>

              <p v-if="showMsg(r)" class="msg" :class="`msg-${r.status}`">
                {{ r.message }}
              </p>

              <ul v-if="expanded.has(r.id)" class="files">
                <li v-for="f in r.file_list" :key="f.fid" class="file">
                  <span class="file-kind" :class="`k-${f.kind}`">{{ KIND_TEXT[f.kind] ?? f.kind }}</span>
                  <span class="file-name" :title="f.name">
                    {{ f.name }}
                    <span v-if="f.orig" class="file-orig" :title="f.orig">← {{ f.orig }}</span>
                  </span>
                  <span v-if="f.size" class="file-size">{{ humanSize(f.size) }}</span>
                </li>
              </ul>
            </div>

            <div class="ops">
              <template v-if="r.status === 'awaiting'">
                <HButton
                  v-if="r.hold_dup"
                  size="sm"
                  variant="primary"
                  :disabled="busy || queuedJob(r)?.status === 'running'"
                  :loading="acting === r.id"
                  @click="openDup(r)"
                >
                  <template #icon><Copy /></template>
                  {{ needsDupPick(r) ? '选择保留' : '改选' }}
                </HButton>
                <template v-else-if="r.hold_wash">
                  <HPopconfirm
                    danger
                    confirm-text="强制洗版"
                    :disabled="busy || queuedJob(r)?.status === 'running'"
                    @confirm="doWash(r, 'force')"
                  >
                    <HButton
                      size="sm"
                      variant="primary"
                      :disabled="busy || queuedJob(r)?.status === 'running'"
                      :loading="acting === r.id"
                    >
                      <template #icon><Zap /></template>
                      强制洗版
                    </HButton>
                    <template #content>
                      不看洗版策略：库里同一部电影 / 同一集原有的版本移到 115 回收站（可还原），这次的入库。
                    </template>
                  </HPopconfirm>
                  <HButton
                    size="sm"
                    variant="tertiary"
                    :disabled="busy || queuedJob(r)?.status === 'running'"
                    title="库里的不动，这次的移到「已存在」文件夹"
                    @click="doWash(r, 'skip')"
                  >
                    <template #icon><Check /></template>
                    不洗版
                  </HButton>
                </template>
                <HButton
                  v-else
                  size="sm"
                  variant="primary"
                  :disabled="!r.tmdb_id || busy || !!queuedJob(r)"
                  :loading="acting === r.id"
                  :title="r.tmdb_id ? undefined : '没有识别结果，请先「重新指定」'"
                  @click="confirmOne(r)"
                >
                  <template #icon><Check /></template>
                  确认入库
                </HButton>
                <HButton
                  v-if="!r.hold_dup"
                  size="sm"
                  variant="tertiary"
                  :disabled="busy || queuedJob(r)?.status === 'running'"
                  @click="openPick(r)"
                >
                  <template #icon><PencilLine /></template>
                  重新指定
                </HButton>
                <HPopconfirm confirm-text="忽略" :disabled="busy || !!queuedJob(r)" @confirm="ignoreOne(r)">
                  <HButton size="sm" variant="ghost" :disabled="busy || !!queuedJob(r)">
                    <template #icon><Ban /></template>
                    忽略
                  </HButton>
                  <template #content>
                    不整理这一项：移到冗余目录，记录改为「未识别」。<br />之后仍可在记录上重新整理捞回来。
                  </template>
                </HPopconfirm>
              </template>

              <template v-else>
                <HButton
                  v-if="r.hold_dup"
                  size="sm"
                  variant="primary"
                  :disabled="busy || queuedJob(r)?.status === 'running'"
                  :loading="acting === r.id"
                  @click="openDup(r)"
                >
                  <template #icon><Copy /></template>
                  {{ needsDupPick(r) ? '选择保留' : '改选' }}
                </HButton>
                <HButton
                  v-if="r.file_list?.length"
                  size="sm"
                  variant="tertiary"
                  :disabled="busy || queuedJob(r)?.status === 'running'"
                  :loading="acting === r.id"
                  :title="`指定正确的 TMDB 条目，把这 ${r.file_list.length} 个文件从当前位置改名并搬到正确目录`"
                  @click="openPick(r)"
                >
                  <template #icon><RotateCcw /></template>
                  重新整理
                </HButton>
                <!-- 两个删除按钮差别极大，必须让人一眼分清：
                     这个删网盘真文件（红色实底 + 文字），下面那个只删记录（弱化的图标） -->
                <HPopconfirm
                  v-if="r.deep_deletable"
                  danger
                  confirm-text="深度删除"
                  :disabled="busy || !!queuedJob(r)"
                  @confirm="deepDeleteRecord(r)"
                >
                  <HButton size="sm" variant="danger-soft" :disabled="busy || !!queuedJob(r)">
                    <template #icon><Trash2 /></template>
                    深度删除
                  </HButton>
                  <template #content>
                    连同 <b>115 网盘上的源文件</b>一起删掉《{{ r.title || r.source }}》的
                    {{ r.file_list.length }} 个文件，本地 STRM 与台账一并清理。<br />
                    文件进入 115 回收站，可以还原。
                  </template>
                </HPopconfirm>
              </template>

              <HPopconfirm confirm-text="删除记录" :disabled="acting === r.id" @confirm="removeRecord(r)">
                <HButton
                  size="sm"
                  variant="ghost"
                  icon-only
                  class="rm-record"
                  :disabled="acting === r.id"
                  aria-label="删除这条记录"
                  title="只删记录"
                >
                  <Trash2 />
                </HButton>
                <template #content>
                  删除这条记录？只删记录，网盘与本地文件不受影响。
                  <template v-if="r.status === 'awaiting'">
                    <br />条目仍在转存/待整理目录里，下次整理会重新识别。
                  </template>
                </template>
              </HPopconfirm>
            </div>
          </li>
        </ul>
      </div>

      <HPagination
        v-if="total > 0"
        :page="page"
        :page-size="size"
        class="pager"
        :total="total"
        :page-sizes="SIZE_OPTIONS"
        @update:page="onPageChange"
        @update:page-size="onSizeChange"
      />
    </SectionCard>

    <HModal v-model:show="manualShow" title="手动处理"><template v-if="manualTarget"><p>{{ manualTarget.title||manualTarget.source }}</p><p>{{ manualTarget.message }}</p><ul v-if="needsWashPick(manualTarget)"><li v-for="w in manualTarget.wash_list" :key="w.fid">新：{{ w.name }}<br/>库内：{{ w.old }}<br/>{{ w.why }}</li></ul><div class="actions"><template v-if="needsWashPick(manualTarget)"><HButton @click="doWash(manualTarget,'force');manualShow=false">确认洗版</HButton><HButton @click="doWash(manualTarget,'skip');manualShow=false">不洗版</HButton></template><HButton v-else-if="needsDupPick(manualTarget)" @click="openDup(manualTarget);manualShow=false">选择保留版本</HButton><HButton v-else-if="canAssignCategory(manualTarget)" @click="openCategory(manualTarget)">指定分类</HButton><HButton v-else-if="manualTarget.tmdb_id" @click="confirmOne(manualTarget);manualShow=false">确认此影片并整理</HButton><HButton @click="openPick(manualTarget);manualShow=false">搜索片名 / 指定 TMDB ID</HButton></div></template></HModal>
    <HModal v-model:show="categoryShow" title="指定分类"><p>仅对当前未匹配分类条目生效，不改变自动整理策略。</p><HSelect v-model="categoryValue" :options="categoryOptions" placeholder="选择分类目录"/><p v-if="!categoryOptions.length">原媒体库暂无适用分类，请先配置整理策略。</p><template #footer><HButton @click="categoryShow=false">取消</HButton><HButton variant="primary" :loading="categoryBusy" :disabled="!categoryValue" @click="submitCategory">指定并整理</HButton></template></HModal>
    <RedoDialog v-model:show="pickShow" :record="pickTarget" :mode="pickMode" @confirm="doPick" @stage="doStage" />
    <DupChoiceDialog v-model:show="dupShow" :record="dupTarget" @submit="doDup" />
    <DupScanDialog v-model:show="scanShow" />
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.banner {
  margin-bottom: 14px;
}

.filters {
  margin-bottom: 12px;
}

.toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}
.type {
  width: 124px;
}
.kw {
  width: 300px;
  max-width: 100%;
}
.grow {
  flex: 1;
}

.batch {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 14px;
  margin-bottom: 12px;
  border-radius: 16px;
  background: var(--warning-soft);
}

/* ---- 列表 ---- */
.list-wrap {
  transition: opacity 150ms ease;
}
/* 翻页/筛选时保留旧列表淡出，而不是闪成骨架：页面高度不跳 */
.list-wrap.is-loading {
  opacity: 0.55;
  pointer-events: none;
}
.list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.row {
  display: flex;
  gap: 14px;
  padding: 12px;
  border-radius: 20px;
  background: var(--surface-secondary);
  transition: background-color 150ms ease;
}
@media (hover: hover) {
  .row:hover {
    background: color-mix(in oklab, var(--surface-secondary) 70%, var(--surface-tertiary));
  }
}
/* 待确认：左侧一道警示色，列表里一眼能挑出来 */
.row-awaiting {
  box-shadow: inset 3px 0 0 var(--warning);
}
.row.picked {
  background: var(--accent-soft);
}
.row-skel {
  align-items: center;
}
.skel-lines {
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.pick {
  display: flex;
  align-items: flex-start;
  padding-top: 4px;
}
.poster {
  width: 46px;
  height: 69px;
  border-radius: 10px;
}

.main {
  flex: 1;
  min-width: 0;
}
.head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.chip-trigger {
  display: inline-flex;
  border-radius: 999px;
  outline: none;
}
.chip-trigger:focus-visible {
  box-shadow: 0 0 0 2px var(--focus);
}
.title {
  font-size: 14px;
  font-weight: 600;
  color: var(--foreground);
}
.untitled {
  color: var(--muted);
  font-weight: normal;
}
.dim {
  font-size: 12px;
  color: var(--muted);
}
.share-out {
  color: var(--muted);
}
.share-out.done {
  color: var(--success);
}
.share-out.failed {
  color: var(--danger);
}
.link {
  text-decoration: none;
}
.link:hover {
  color: var(--accent);
}
.from {
  margin-top: 4px;
  max-width: 560px;
}
.src {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 12.5px;
  color: color-mix(in oklab, var(--foreground) 70%, var(--muted));
  min-width: 0;
}
.src-icon {
  flex: none;
  color: var(--muted);
}
.src-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.plan {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12.5px;
  color: color-mix(in oklab, var(--foreground) 70%, var(--muted));
}
.plan-label {
  color: var(--muted);
}
.plan-staged b {
  color: var(--accent-soft-foreground);
  font-weight: 500;
}
.link-btn {
  all: unset;
  cursor: pointer;
  font-size: 12px;
  color: var(--accent);
}
.link-btn:hover {
  text-decoration: underline;
}
.link-btn:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 2px;
  border-radius: 4px;
}
.batch-hint {
  font-size: 12px;
}
.plan-dir {
  padding: 2px 8px;
  border-radius: 8px;
  background: var(--surface);
  color: var(--foreground);
  font-size: 12px;
  word-break: break-all;
}
.plan-miss {
  color: var(--warning-soft-foreground);
}
.wash-list {
  margin: 6px 0 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}
.wash-row {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
}
.wash-tag {
  flex: none;
  padding: 0 6px;
  border-radius: var(--r-sm);
  background: var(--accent-soft);
  color: var(--accent-soft-foreground);
  font-size: 11px;
}
.wash-tag.old {
  background: var(--surface-secondary);
  color: var(--muted);
}
.wash-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--foreground);
}
.wash-why {
  color: var(--muted);
}

.meta {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 4px 12px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--muted);
}
.meta-dir {
  max-width: 420px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.job-link {
  all: unset;
  cursor: pointer;
  color: var(--accent);
}
.job-link:hover {
  text-decoration: underline;
}
.job-filter {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 6px 6px 6px 14px;
  margin-bottom: 12px;
  border-radius: 16px;
  background: var(--accent-soft);
  font-size: 13px;
  color: var(--foreground);
}
.files-toggle {
  all: unset;
  display: inline-flex;
  align-items: center;
  gap: 2px;
  cursor: pointer;
  color: var(--accent);
  font-weight: 500;
}
.files-toggle :deep(svg) {
  transition: transform 0.15s;
}
.files-toggle.open :deep(svg) {
  transform: rotate(180deg);
}
.files-toggle:focus-visible {
  border-radius: 4px;
  box-shadow: 0 0 0 2px var(--focus);
}

.msg {
  margin: 6px 0 0;
  font-size: 12.5px;
  color: color-mix(in oklab, var(--foreground) 70%, var(--muted));
  word-break: break-all;
}
.msg-failed {
  color: var(--danger-soft-foreground);
}
.msg-unrecognized {
  color: var(--warning-soft-foreground);
}

.files {
  list-style: none;
  margin: 10px 0 0;
  padding: 6px 12px;
  border-radius: 14px;
  background: var(--surface);
  max-height: 260px;
  overflow-y: auto;
}
.file {
  display: flex;
  align-items: baseline;
  gap: 8px;
  padding: 5px 0;
  font-size: 12px;
  color: color-mix(in oklab, var(--foreground) 70%, var(--muted));
}
.file + .file {
  border-top: 1px solid var(--separator);
}
.file-kind {
  flex: none;
  width: 42px;
  color: var(--muted);
}
.k-video {
  color: var(--accent);
}
.file-name {
  flex: 1;
  min-width: 0;
  word-break: break-all;
}
.file-orig {
  display: block;
  color: var(--muted);
}
.file-size {
  flex: none;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}

.ops {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  flex: none;
  flex-wrap: wrap;
  justify-content: flex-end;
  max-width: 380px;
}
.rm-record {
  color: var(--muted);
}
@media (hover: hover) {
  .rm-record:hover {
    color: var(--danger);
  }
}

.pager {
  margin-top: 16px;
}

@media (max-width: 720px) {
  /* 手机上：搜索框独占第一行，类型 / 刷新 / 清空排第二行 */
  .kw {
    order: -1;
    flex: 1 1 100%;
    width: auto;
  }
  .type {
    width: 116px;
  }
  .query-btn {
    display: none;
  }
  .btn-label {
    display: none;
  }

  .row {
    position: relative;
    flex-wrap: wrap;
    gap: 12px;
    padding: 12px;
    border-radius: 18px;
  }
  .main {
    flex-basis: calc(100% - 70px);
  }
  .row-awaiting .main {
    flex-basis: calc(100% - 100px);
  }
  /* 「只删记录」挪到卡片右上角：操作行留给真正的动作，三个按钮一排放得下 */
  .head {
    padding-right: 28px;
  }
  .rm-record {
    position: absolute;
    top: 6px;
    right: 6px;
  }
  .meta-dir {
    max-width: 100%;
  }
  .ops {
    max-width: none;
    width: 100%;
    justify-content: flex-start;
    padding-top: 10px;
    border-top: 1px solid var(--separator);
  }
}
</style>
