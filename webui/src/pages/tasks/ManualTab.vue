<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useQueueStore } from '@/stores/queue'
import SectionCard from '@/components/ui/SectionCard.vue'
import HButton from '@/components/hero/HButton.vue'
import { useFeedback } from '@/composables/useFeedback'
import { pluginsApi, organizeApi, syncApi } from '@/api'
import { getSetting } from '@/api/config'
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
onMounted(loadStrmState)

const chainRunning = ref(false)
async function runChain() {
  chainRunning.value = true
  try {
    await pluginsApi.runPipeline()
    message.success('同步媒体库（一条龙）已入队，进度看「进行中」')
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
      hint="低频维护任务链：跑一遍完整流程（夜间/闲时执行合适），进度在「进行中」页签看"
    >
      <div class="btn-grid">
        <div class="task-btn">
          <HButton variant="primary" :loading="metaSyncRunning" :disabled="busy && !metaSyncRunning" @click="runMediaSync">
            同步媒体数据
          </HButton>
          <p class="hint">Emby 已入库影片/剧集的文本元数据（编号/演员/简介/类型）拉回库内；图片与媒体文件不下载。同步后海报墙/统计/元数据补全直接读库，不再逐次对账</p>
        </div>
        <div class="task-btn">
          <HButton :loading="chainRunning" :disabled="busy && !chainRunning" @click="runChain">
            同步媒体库（一条龙）
          </HButton>
          <p class="hint">整理（可跳过）→ strm → 刮削 → 翻译 → 复查 → Emby → 媒体库海报 → 海报墙</p>
        </div>
        <div class="task-btn">
          <HButton :loading="fullRunning" :disabled="strmDisabled || (busy && !fullRunning)" @click="runFull">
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
          <HButton :loading="orgRunning" :disabled="busy && !orgRunning" @click="runOrganize">
            自动整理
          </HButton>
          <p class="hint">识别 → 搬移 → 写 strm（只处理网盘待整理目录里的新内容）</p>
        </div>
        <div class="task-btn">
          <HButton :loading="incrRunning" :disabled="strmDisabled || (busy && !incrRunning)" @click="runIncr">
            扫描监控目录
          </HButton>
          <p class="hint">
            {{ strmDisabled ? 'Strm 管理模块已禁用（只监控本地目录）' : '增量同步：补 115 端外部变更（手机上传/离线下载/网页端删改）' }}
          </p>
        </div>
        <div class="task-btn">
          <HButton :loading="metaRunning" :disabled="busy && !metaRunning" @click="runMeta">
            补齐媒体元数据
          </HButton>
          <p class="hint">媒体信息补全：只补「自动刮新片」库里缺失的 NFO / 图片</p>
        </div>
        <div class="task-btn">
          <HButton :loading="personRunning" :disabled="busy && !personRunning" @click="runPerson">
            演员数据补充
          </HButton>
          <p class="hint">演职人员补全：头像、中文名（TMDB 缺时按开关走 AI）</p>
        </div>
        <div class="task-btn">
          <HButton :loading="personRunning" :disabled="busy && !personRunning" @click="runTranslate">
            演职中文化
          </HButton>
          <p class="hint">演员中文名 / 角色名 / 简介的翻译（zh_name_ai / role_translate 开关控制）</p>
        </div>
      </div>
    </SectionCard>
  </div>
</template>

<style scoped>
.manual {
  display: flex;
  flex-direction: column;
  gap: 16px;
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
