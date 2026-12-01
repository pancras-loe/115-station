<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useQueueStore } from '@/stores/queue'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import HCheckbox from '@/components/hero/HCheckbox.vue'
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
function toggleStage(id: string, on: boolean) {
  const cur = chainCfg.value.sequence
  if (on) {
    // 勾选时按固定顺序插入（保持 ①→⑨ 的次序，不按点击顺序）
    chainCfg.value.sequence = STAGE_ORDER.map((x) => x.id).filter((x) => cur.includes(x) || x === id)
  } else {
    chainCfg.value.sequence = cur.filter((x) => x !== id)
  }
}
async function saveChainCfg() {
  cfgSaving.value = true
  try {
    await saveSetting('pipeline', { ...chainCfg.value })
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
    await saveSetting('pipeline', { ...chainCfg.value })
    await pluginsApi.runPipeline()
    message.success('维护任务链已入队，进度看「进行中」')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    chainRunning2.value = false
  }
}

const chainRunning = ref(false)
async function runChain() {
  chainRunning.value = true
  try {
    // pipeline 任务本身编排了完整链路（strm 禁用时自动跳过网盘侧）；
    // 这里直接触发它——阶段日志会如实显示每一步
    await pluginsApi.runPipeline()
    message.success('增量同步已入队：增量 strm → 刮削/翻译/入库 → 同步媒体数据 → 媒体库封面')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    chainRunning.value = false
  }
}

/** 同步媒体数据：Emby 已入库的影片/剧集文本元数据拉回库内（图片/媒体文件不下载） */
const metaSyncRunning = ref(false)
async function runMediaSync() {
  metaSyncRunning.value = true
  try {
    await pluginsApi.runEmbyMetaSync()
    message.success('同步媒体数据已入队：拉 Emby 条目文本落库，海报墙/统计/补全改读库内数据')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    metaSyncRunning.value = false
  }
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

const incrRunning = ref(false)
async function runIncr() {
  incrRunning.value = true
  try {
    await syncApi.runIncremental({} as Parameters<typeof syncApi.runIncremental>[0])
    message.success('扫描监控目录（增量同步）已入队')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    incrRunning.value = false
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
      <!-- 任务链配置：定时执行（cron）、最大运行时长、任务序列 -->
      <div class="chain-cfg">
        <div class="chain-row">
          <FieldRow
            label="定时执行 (CRON)"
            tip="开启后按 cron 定时跑任务序列。标准 5 字段（分 时 日 月 周），如 0 4 * * * = 每天凌晨 4 点"
          >
            <div class="cfg-inline">
              <HSwitch v-model="chainCfg.enabled" aria-label="定时执行" />
              <HInput v-model="chainCfg.cron" placeholder="0 4 * * *" class="cron-input" mono />
            </div>
          </FieldRow>
          <FieldRow
            label="最大运行时长 (分钟)"
            tip="防止夜间任务链无休止运行：超过时长后当前阶段跑完即停，后续阶段跳过。0 = 不限制"
          >
            <HNumberInput v-model="chainCfg.max_run_minutes" :min="0" :max="1440" class="time-input" />
          </FieldRow>
        </div>
        <FieldRow label="任务序列" tip="勾选维护链要执行的步骤并按 ①→⑨ 顺序执行；全不勾 = 默认全部执行">
          <div class="stage-checks">
            <label v-for="st in STAGE_ORDER" :key="st.id" class="stage-check">
              <HCheckbox
                :checked="chainCfg.sequence.includes(st.id)"
                @update:checked="(v) => toggleStage(st.id, v)"
              >{{ st.label }}</HCheckbox>
            </label>
          </div>
        </FieldRow>
        <div class="chain-actions">
          <HButton class="manual-btn" :loading="cfgSaving" :disabled="cfgVisible" @click="saveChainCfg">配置</HButton>
          <HButton class="manual-btn chain-run" :loading="chainRunning2" :disabled="busy && !chainRunning2" @click="runChainTasks">
            执行任务
          </HButton>
        </div>
      </div>

      <div class="btn-grid">
        <div class="task-btn">
          <HButton class="manual-btn" :loading="metaSyncRunning" :disabled="busy && !metaSyncRunning" @click="runMediaSync">
            同步媒体数据
          </HButton>
          <p class="hint">Emby 已入库影片/剧集的文本元数据（编号/演员/简介/类型）拉回库内；图片与媒体文件不下载。同步后海报墙/统计/元数据补全直接读库，不再逐次对账</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="fullRunning" :disabled="strmDisabled || (busy && !fullRunning)" @click="runFull">
            全量复查
          </HButton>
          <p class="hint">
            {{ strmDisabled ? 'Strm 管理模块已禁用，网盘侧全量跳过' : '整库扫描：补齐 STRM、标记失效（Strm 管理的全量同步）' }}
          </p>
        </div>
      </div>
    </SectionCard>

    <SectionCard
      title="手动任务"
      hint="临时任务：单项动作，按需触发（各功能的细节开关在各自页面配置）"
    >
      <div class="btn-grid">
        <div class="task-btn">
          <HButton class="manual-btn" :loading="chainRunning" :disabled="busy && !chainRunning" @click="runChain">
            增量同步
          </HButton>
          <p class="hint">增量生成 strm → 新 strm 刮削 / 翻译 / 入库 → 同步媒体数据 → 生成媒体库封面</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="orgRunning" :disabled="busy && !orgRunning" @click="runOrganize">
            自动整理
          </HButton>
          <p class="hint">识别 → 搬移 → 写 strm（只处理网盘待整理目录里的新内容）</p>
        </div>
        <div class="task-btn">
          <HButton class="manual-btn" :loading="incrRunning" :disabled="strmDisabled || (busy && !incrRunning)" @click="runIncr">
            扫描监控目录
          </HButton>
          <p class="hint">
            {{ strmDisabled ? 'Strm 管理模块已禁用（只监控本地目录）' : '增量同步：补 115 端外部变更（手机上传/离线下载/网页端删改）' }}
          </p>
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
.cfg-inline {
  display: flex;
  align-items: center;
  gap: 10px;
}
.cron-input {
  width: 170px;
}
.time-input {
  width: 110px;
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
