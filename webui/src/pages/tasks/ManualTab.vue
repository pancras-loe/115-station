<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useQueueStore } from '@/stores/queue'
import HModal from '@/components/hero/HModal.vue'
import { getMediaLibs, type MediaLib } from '@/api/library'
import { http } from '@/api/client'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import HButton from '@/components/hero/HButton.vue'
import SchedulePicker from '@/components/ui/SchedulePicker.vue'
import { ArrowRight, Check } from '@lucide/vue'
import HNumberInput from '@/components/hero/HNumberInput.vue'
import { useFeedback } from '@/composables/useFeedback'
import { pluginsApi, organizeApi, syncApi } from '@/api'
import { getSetting, saveSetting } from '@/api/config'
import { toastError } from '@/composables/useFeedback'

/**
 * 任务中心 · 手动任务页签（效仿 ETK 的「临时任务」）：
 * 常用维护动作一排按钮，点了就入队，进度在「进行中」页签看。
 *
 * 两块：
 * - 维护任务（低频维护任务链）：一条龙 + 全量复查这类「跑一遍整条链」的
 * - 手动任务（临时任务）：单项动作（整理 / 增量 / 补元数据 / 演员补充 / 中文化）
 */
const message = useFeedback().message
const queue = useQueueStore()
const busy = computed(() => queue.lock.busy)

// strm 模块开关：禁用时网盘侧任务按钮置灰
const strmDisabled = ref(false)
async function loadStrmState() {
  try {
    // strm 配置里 enabled=false 即模块禁用（默认启用）
    const d = await getSetting<{ enabled?: boolean }>('strm', {})
    strmDisabled.value = d.enabled === false
  } catch {
    strmDisabled.value = false
  }
}
onMounted(() => {
  void loadStrmState()
  void loadChainCfg()
})

/** 增量同步：增量生成 strm → 新 strm 刮削/翻译/入库 → 同步媒体数据 → 生成媒体库封面 */
// ==================== 维护任务链配置（效仿 ETK 低频维护任务链） ====================
// setting "pipeline"：enabled + cron（定时执行）、sequence（任务序列）、max_run_minutes（最大运行时长）
const STAGE_ORDER = [
  { id: 'organize', label: '① 自动整理' },
  { id: 'strm', label: '② STRM 增量' },
  { id: 'scrape', label: '③ 影视刮削' },
  { id: 'people', label: '④ 演职补全（翻译）' },
  { id: 'verify', label: '⑤ 复查' },
  { id: 'ingest', label: '⑥ 通知 Emby 入库' },
  { id: 'synclib', label: '⑦ 同步 Emby 媒体库' },
  { id: 'cover', label: '⑧ 生成媒体库海报' },
  { id: 'poster', label: '⑨ 海报墙刷新' },
]
const chainCfg = ref<{ enabled: boolean; cron: string; sequence: string[]; max_run_minutes: number }>({
  enabled: false,
  cron: '0 4 * * *',
  sequence: STAGE_ORDER.map((x) => x.id),
  max_run_minutes: 0,
})
/** 定时开关：cron 非空 = 开（对齐「自动整理 → 定时整理」的口径，cron 留空就是不定时） */
const chainCronOn = computed({
  get: () => chainCfg.value.cron.trim() !== '',
  set: (v: boolean) => {
    chainCfg.value.cron = v ? chainCfg.value.cron.trim() || '0 4 * * *' : ''
  },
})
/**
 * 流程图节点：按固定顺序 ①→⑨ 展示（执行顺序就是展示顺序），
 * on = 序列里勾着（参与执行），点击节点本身即切换勾选
 */
const flowNodes = computed(() =>
  STAGE_ORDER.map((x) => ({ ...x, on: chainCfg.value.sequence.includes(x.id) })),
)
/** 勾选/去勾一个步骤（执行顺序固定 ①→⑨，勾选只决定参不参与） */
function toggleStage(id: string, on: boolean) {
  const cur = chainCfg.value.sequence
  chainCfg.value.sequence = on ? (cur.includes(id) ? cur : [...cur, id]) : cur.filter((x) => x !== id)
}
const cfgSaving = ref(false)
const cfgVisible = ref(false)
const chainRunning2 = ref(false)

async function loadChainCfg() {
  try {
    const d = await getSetting<{ enabled?: boolean; cron?: string; sequence?: string[]; max_run_minutes?: number }>('pipeline', {})
    const seq = Array.isArray(d.sequence) && d.sequence.length > 0 ? d.sequence : STAGE_ORDER.map((x) => x.id)
    chainCfg.value = {
      enabled: !!d.enabled,
      cron: (d.cron ?? '').trim() || '0 4 * * *',
      sequence: seq,
      max_run_minutes: d.max_run_minutes ?? 0,
    }
  } catch {
    /* 未配置过用默认 */
  }
}

async function saveChainCfg() {
  cfgSaving.value = true
  try {
    // enabled 跟随 cron：留空 = 不定时（对齐「定时整理」），后端字段保持兼容
    await saveSetting('pipeline', { ...chainCfg.value, enabled: chainCronOn.value })
    message.success('维护任务链配置已保存')
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    cfgSaving.value = false
  }
}
/** 执行任务：按当前序列跑一遍维护任务链（先保存配置再入队，改动的序列立即生效） */
async function runChainTasks() {
  chainRunning2.value = true
  try {
    await saveSetting('pipeline', { ...chainCfg.value, enabled: chainCronOn.value })
    await pluginsApi.runPipeline()
    message.success('维护任务链已入队，进度看「进行中」')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    chainRunning2.value = false
  }
}

/**
 * 增量同步：只跑 STRM 增量（拉 115 生活事件，补外部变更 / 清理网盘上已删的本地 STRM）。
 * 整条链（增量→刮削→翻译→入库→媒体库海报）在「维护任务 → 执行任务」，
 * 两者不能混用：此前这个按钮偷偷调的是 /pipeline/run，点了增量同步、
 * 日志里却打出「同步媒体库」九个阶段，对不上账（2026-12-05 现场）。
 */
const chainRunning = ref(false)
async function runChain() {
  chainRunning.value = true
  try {
    await syncApi.runIncremental({} as Parameters<typeof syncApi.runIncremental>[0])
    message.success('增量同步已入队：只处理 115 端外部变更（新增/删除/改名/移动）')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    chainRunning.value = false
  }
}

/** 同步媒体数据：Emby 已入库的影片/剧集文本元数据拉回库内（图片/媒体文件不下载） */
const metaSyncRunning = ref(false)
const mediaSyncShow=ref(false)
const mediaSyncLibs=ref<MediaLib[]>([])
const rebuildConfirm=ref(false)
async function runMediaSync(){try{const d=await getMediaLibs();mediaSyncLibs.value=d.libs;rebuildConfirm.value=false;mediaSyncShow.value=true}catch(e){toastError(e,'加载媒体库失败')}}
async function runMediaOperation(mode:'full'|'incremental'|'rebuild'){
 if(mode==='rebuild'&&!rebuildConfirm.value){rebuildConfirm.value=true;return}
 metaSyncRunning.value=true
 try{if(mode==='incremental'){await syncApi.runIncremental({} as Parameters<typeof syncApi.runIncremental>[0])}else{const cfg=await getSetting<Record<string,unknown>>('full',{});await http.post('/sync/full',{...cfg,repair:true,rebuild:mode==='rebuild',mode:'normal'})};message.success('任务已入队，请在任务中心查看进度');mediaSyncShow.value=false}catch(e){toastError(e,'同步任务提交失败')}finally{metaSyncRunning.value=false}
}

const fullRunning = ref(false)
async function runFull() {
  fullRunning.value = true
  try {
    const d = await getSetting<Record<string, unknown>>('full', {})
    const body: Record<string, unknown> = {
      cid: d.cid,
      local_path: d.local_path,
      video_ext: d.video_ext,
      image_ext: d.image_ext,
      data_ext: d.data_ext,
      mode: d.mode ?? 'fast',
    }
    if (!body.cid) {
      message.error('未配置媒体库 cid：先到「Strm 管理 → 全量同步」配置')
      return
    }
    await syncApi.runFull(body as Parameters<typeof syncApi.runFull>[0])
    message.success('全量同步已入队')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    fullRunning.value = false
  }
}

const orgRunning = ref(false)
async function runOrganize() {
  orgRunning.value = true
  try {
    await organizeApi.runPipeline()
    message.success('自动整理已入队')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    orgRunning.value = false
  }
}

const metaRunning = ref(false)
async function runMeta() {
  metaRunning.value = true
  try {
    const d = await pluginsApi.runMetaFill()
    message.success(d.message || '补齐媒体元数据已入队')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    metaRunning.value = false
  }
}

const personRunning = ref(false)
async function runPerson() {
  personRunning.value = true
  try {
    const d = await pluginsApi.runPersonFill()
    message.success(d.message || '演员数据补充已入队')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    personRunning.value = false
  }
}

/** 演职中文化：演员中文名 + 角色名 + 简介的翻译都挂在演职人员补全上（zh_name_ai / role_translate） */
async function runTranslate() {
  personRunning.value = true
  try {
    const d = await pluginsApi.runPersonFill()
    message.success(d.message || '演职中文化已入队（中文名/角色名/简介翻译按各自开关执行）')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    personRunning.value = false
  }
}
</script>

<template>
  <div class="manual">
    <SectionCard
      title="维护任务"
      hint="低频维护任务链：按配置的序列定时/手动执行，进度在「进行中」页签看"
    >
      <!-- 任务链配置：定时执行（对齐「定时整理」的 SchedulePicker）、最大运行时长、任务序列（可拖动排序） -->
      <div class="chain-cfg">
        <div class="chain-row">
          <FieldRow
            label="定时执行"
            wide
            tip="开启后按计划定时跑任务序列。与「自动整理 → 定时整理」同一套设置方式；关掉只是不定时跑，手动「执行任务」不受影响"
          >
            <SchedulePicker v-model="chainCfg.cron" v-model:enabled="chainCronOn" toggle placeholder="0 4 * * *" />
          </FieldRow>
          <FieldRow
            label="最大运行时长"
            tip="防止夜间任务链无休止运行：超过时长后当前阶段跑完即停，后续阶段跳过。0 = 不限制"
          >
            <div class="cfg-inline">
              <HNumberInput v-model="chainCfg.max_run_minutes" :min="0" :max="1440" class="time-input" aria-label="最大运行时长（分钟）">
                <template #suffix>分钟</template>
              </HNumberInput>
            </div>
          </FieldRow>
        </div>
        <FieldRow
          label="任务序列"
          wide
          tip="流程图从左到右按 ①→⑨ 固定顺序执行；高亮节点 = 参与执行，灰节点 = 跳过。点击节点切换参与/跳过；全部点亮 = 默认九步全执行"
        >
          <div class="flow">
            <template v-for="(n, i) in flowNodes" :key="n.id">
              <button
                type="button"
                class="flow-node"
                :class="{ on: n.on }"
                :title="n.on ? '点击设为跳过' : '点击设为执行'"
                @click="toggleStage(n.id, !n.on)"
              >
                <span class="flow-dot"><Check v-if="n.on" :size="12" /></span>
                <span class="flow-name">{{ n.label }}</span>
              </button>
              <ArrowRight v-if="i < flowNodes.length - 1" :size="14" class="flow-arrow" :class="{ dim: !n.on }" />
            </template>
          </div>
          <p class="flow-legend">
            <span class="legend-item"><span class="flow-dot on" />执行</span>
            <span class="legend-item"><span class="flow-dot" />跳过</span>
            <span class="legend-note">（执行顺序固定 ①→⑨；当前 {{ chainCfg.sequence.length }} 步参与）</span>
          </p>
        </FieldRow>
        <div class="chain-actions">
          <HButton class="manual-btn" :loading="cfgSaving" :disabled="cfgVisible" @click="saveChainCfg">配置</HButton>
          <HButton class="manual-btn chain-run" :loading="chainRunning2" :disabled="busy && !chainRunning2" @click="runChainTasks">
            同步媒体库
          </HButton>
        </div>
      </div>

    </SectionCard>

    <SectionCard
      title="手动任务"
      hint="临时任务：单项动作，按需触发（各功能的细节开关在各自页面配置）"
    >
      <div class="btn-grid">
        <div class="task-btn">
          <HButton class="manual-btn" :loading="chainRunning" :disabled="strmDisabled || (busy && !chainRunning)" @click="runChain">
            增量同步
          </HButton>
          <p class="hint">
            {{ strmDisabled ? 'Strm 管理模块已禁用，网盘侧增量跳过' : '增量同步：补 115 端外部变更（手机上传/离线下载/网页端删改）' }}
          </p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="metaSyncRunning" :disabled="busy && !metaSyncRunning" @click="runMediaSync">
            同步媒体数据
          </HButton>
          <p class="hint">Emby 已入库影片/剧集的文本元数据（编号/演员/简介/类型）拉回库内；图片与媒体文件不下载</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="fullRunning" :disabled="strmDisabled || (busy && !fullRunning)" @click="runFull">
            全量复查
          </HButton>
          <p class="hint">
            {{ strmDisabled ? 'Strm 管理模块已禁用，网盘侧全量跳过' : '整库扫描：补齐 STRM、标记失效（Strm 管理的全量同步）' }}
          </p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="orgRunning" :disabled="busy && !orgRunning" @click="runOrganize">
            自动整理
          </HButton>
          <p class="hint">识别 → 搬移 → 写 strm（只处理网盘待整理目录里的新内容）</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="metaRunning" :disabled="busy && !metaRunning" @click="runMeta">
            补齐媒体元数据
          </HButton>
          <p class="hint">媒体信息补全：只补「自动刮新片」库里缺失的 NFO / 图片</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="personRunning" :disabled="busy && !personRunning" @click="runPerson">
            演员数据补充
          </HButton>
          <p class="hint">演职人员补全：头像、中文名（TMDB 缺时按开关走 AI）</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="personRunning" :disabled="busy && !personRunning" @click="runTranslate">
            演职中文化
          </HButton>
          <p class="hint">演员中文名 / 角色名 / 简介的翻译（zh_name_ai / role_translate 开关控制）</p>
        </div>
      </div>
    </SectionCard>
    <HModal v-model:show="mediaSyncShow" title="同步媒体数据" width="640px">
      <p>全量同步会自动扫描全部已配置的网盘库和本地媒体库，包括本地 Strm 目录及存放实体视频的本地媒体目录，并更新台账。保留有效 NFO／JSON，补齐缺失的媒体元数据和演员素材，按已开启的翻译选项进行演职员中文化；随后更新海报墙并生成 Emby 媒体库封面。确认失效的同步文件移入恢复区。本地文件并发处理，网盘读取按风控限速。</p>
      <p>扫描范围（全部自动包含）：</p>
      <ul><li v-for="lib in mediaSyncLibs" :key="lib.id">{{lib.kind==='local'?'本地媒体库':'网盘库'}}：{{lib.name}} · {{lib.kind==='local'?(lib.local_paths||lib.local_abs):lib.local_abs}}</li></ul>
      <p>增量同步处理所有已配置网盘媒体库的新事件，不执行全量扫描或重建。</p>
      <p v-if="rebuildConfirm"><strong>重建将先把全部已配置库的本地 STRM、NFO、JSON、图片及字幕归档到恢复区，再按最新清单重建台账和 STRM；网盘原文件不变。请确认后继续。</strong></p>
      <template #footer><HButton :disabled="metaSyncRunning" @click="runMediaOperation('full')">全量同步</HButton><HButton :disabled="metaSyncRunning" @click="runMediaOperation('incremental')">增量同步</HButton><HButton :disabled="metaSyncRunning||mediaSyncLibs.length===0" @click="runMediaOperation('rebuild')">{{rebuildConfirm?'确认备份并重建':'重建数据'}}</HButton></template>
    </HModal>
  </div>
</template>

<style scoped>
/* 维护任务链配置区 */
.chain-cfg {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px 14px;
  border: 1px dashed var(--c-border);
  border-radius: 10px;
  margin-bottom: 12px;
  background: var(--c-bg-raised);
}
.chain-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}
.cron-input {
  width: 170px;
}
.time-input {
  width: 150px;
}
.cfg-inline {
  display: flex;
  align-items: center;
  gap: 10px;
}
/* 任务序列流程图：节点横向排列、箭头衔接；点击节点切换执行/跳过 */
.flow {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  max-width: 720px;
  padding: 12px 14px;
  border: 1px dashed var(--c-border);
  border-radius: 10px;
  background: var(--c-bg-raised);
}
.flow-node {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 10px 5px 7px;
  border: 1px solid var(--c-border);
  border-radius: 999px;
  background: var(--c-bg);
  cursor: pointer;
  user-select: none;
  transition: border-color 0.2s ease, color 0.2s ease, background-color 0.2s ease, opacity 0.2s ease;
  color: var(--c-text-4);
  font-size: 12px;
  line-height: 1.2;
}
.flow-node .flow-name {
  white-space: nowrap;
}
.flow-dot {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 14px;
  height: 14px;
  border-radius: 50%;
  border: 1px solid currentColor;
  flex: none;
  color: inherit;
}
.flow-node.on {
  border-color: #ff8000;
  color: #ff8000;
  background: rgba(255, 128, 0, 0.06);
}
.flow-node.on .flow-dot {
  background: #ff8000;
  border-color: #ff8000;
  color: #fff;
}
.flow-node:hover {
  border-color: #16a34a;
  color: #16a34a;
}
.flow-arrow {
  color: var(--c-text-3);
  flex: none;
  margin: 0 1px;
}
.flow-arrow.dim {
  color: var(--c-border);
}
.flow-legend {
  display: flex;
  align-items: center;
  gap: 14px;
  margin: 8px 0 0;
  font-size: 11.5px;
  color: var(--c-text-4);
}
.legend-item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.legend-item .flow-dot {
  width: 10px;
  height: 10px;
}
.legend-item .flow-dot.on {
  background: #ff8000;
  border-color: #ff8000;
}
.legend-note {
  color: var(--c-text-4);
}
.stage-checks {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 14px;
  max-width: 640px;
}
.stage-check {
  display: inline-flex;
}
.chain-actions {
  display: flex;
  gap: 8px;
  margin-top: 6px;
}

/* 手动任务分区按键：小圆角方框、宝石蓝边框与文字；hover 过渡为绿色填充 + 白字 */
.manual {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.manual :deep(.manual-btn) {
  border-radius: 8px;
  border: 1px solid #ff8000;
  color: #ff8000;
  background: transparent;
  transition: background-color 0.25s ease, color 0.25s ease, border-color 0.25s ease;
}
.manual :deep(.manual-btn:hover:not(:disabled)),
.manual :deep(.manual-btn:focus-visible:not(:disabled)) {
  background-color: #16a34a;
  border-color: #16a34a;
  color: #ffffff;
}
.manual :deep(.manual-btn:disabled) {
  opacity: 0.45;
}
.btn-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 12px;
}
.task-btn {
  display: flex;
  flex-direction: column;
  gap: 6px;
  align-items: flex-start;
}
.task-btn .hint {
  margin: 0;
  font-size: 11.5px;
  color: var(--c-text-3);
  line-height: 1.5;
}
@media (max-width: 720px) {
  .btn-grid {
    grid-template-columns: 1fr;
  }
}
</style>
