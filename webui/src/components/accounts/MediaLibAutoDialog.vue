<script setup lang="ts">
/**
 * VICETK: 从网盘目录自动建库（vicetkautolib.go 的界面）
 *
 * 选一个网盘目录（如 /ESrtm），后端扫描两层结构：
 * 第一层 = 库、第二层 = 分类；自动建库 + 分类方案 + 本地目录镜像。
 * 转存目录全局统一（vicetk.shared_pending，整理设置里配）。
 */
import { computed, ref, watch } from 'vue'
import { Wand2 } from '@lucide/vue'
import HModal from '@/components/hero/HModal.vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HAlert from '@/components/hero/HAlert.vue'
import Cid115Input, { type CidValue } from '@/components/Cid115Input.vue'
import { http } from '@/api/client'
import { toastError } from '@/composables/useFeedback'

const props = defineProps<{ show: boolean }>()
const emit = defineEmits<{ (e: 'update:show', v: boolean): void; (e: 'saved'): void }>()

const dir = ref<CidValue>({ cid: '', path: '' })
const localRoot = ref('') // VICETK: 本地目录模式（local 库：视频在本地磁盘，不走 302）
const plans = ref<LibPlan[]>([])
const scanning = ref(false)
const importing = ref(false)
const result = ref<{ created: number; skipped: number; problems: string[] } | null>(null)

interface LibPlan {
  name: string
  cid: string
  cats: string[]
  title_dirs: number
}

watch(
  () => props.show,
  (v) => {
    if (v) {
      dir.value = { cid: '', path: '' }
      localRoot.value = ''
      plans.value = []
      result.value = null
    }
  },
)

// 网盘模式：选了 115 目录；本地模式：填了本地路径
const isLocalMode = computed(() => !dir.value.cid && !!localRoot.value.trim())
const canScan = computed(() => !!dir.value.cid || isLocalMode.value)

async function scan() {
  scanning.value = true
  plans.value = []
  result.value = null
  try {
    const body: Record<string, unknown> = isLocalMode.value
      ? { local_root: localRoot.value.trim(), preview: true }
      : { cid: dir.value.cid, preview: true }
    const data = await http.post<{ plans: LibPlan[] }>('/media-libs/auto-import', body)
    plans.value = data.plans ?? []
    if (!plans.value.length) toastError('这个目录下没有可建库的子目录')
  } catch (e: any) {
    toastError(e?.message ?? '扫描失败')
  } finally {
    scanning.value = false
  }
}

async function run() {
  importing.value = true
  try {
    const body: Record<string, unknown> = isLocalMode.value
      ? { local_root: localRoot.value.trim() }
      : { cid: dir.value.cid }
    const data = await http.post<{ created: number; skipped: number; problems: string[] }>(
      '/media-libs/auto-import',
      body,
    )
    result.value = data
    emit('saved')
  } catch (e: any) {
    toastError(e?.message ?? '导入失败')
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <HModal :show="show" title="从网盘目录自动建库" width="680px" persistent @update:show="emit('update:show', $event)">
    <div class="form">
      <p class="intro">
        两种模式：<b>网盘目录</b>建 302 直链库（视频在 115，本地生成 .strm）；
        <b>本地目录</b>建本地影视库（视频在本地磁盘/内网存储，不走 302）。
        第一层子目录自动建为媒体库，第二层自动成为分类（层数上限 3，按目录内内容判断：
        目录里有视频文件即为片目层，不再往下当分类）。刮削、翻译两种库都生效。
      </p>
      <div class="row">
        <Cid115Input v-model="dir" placeholder="网盘模式：如 /ESrtm（选媒体根目录）" />
      </div>
      <div class="row">
        <span class="or">或</span>
        <HInput v-model="localRoot" placeholder="本地模式：如 /media（本地影视库根目录）" :input-attrs="{ 'aria-label': '本地目录' }" />
      </div>
      <div class="row">
        <HButton size="sm" :disabled="!canScan || scanning" @click="scan">
          <Wand2 :size="14" />{{ scanning ? '扫描中…' : isLocalMode ? '扫描本地目录' : '扫描网盘目录' }}
        </HButton>
        <span v-if="isLocalMode" class="mode-tag">本地库模式</span>
      </div>

      <div v-if="plans.length" class="plans">
        <p class="plan-count">将创建 {{ plans.length }} 个媒体库：</p>
        <div v-for="p in plans" :key="p.cid" class="plan">
          <span class="plan-name">{{ p.name }}</span>
          <span v-if="p.cats.length" class="plan-cats">{{ p.cats.join(' / ') }}</span>
          <span v-else class="plan-flat">不分类（片目平铺）</span>
        </div>
      </div>

      <HAlert v-if="result" status="success">
        已创建 {{ result.created }} 个库<template v-if="result.skipped">，跳过 {{ result.skipped }} 个已存在</template>。
        <div v-for="p in result.problems" :key="p" class="problem">{{ p }}</div>
      </HAlert>
    </div>

    <template #footer>
      <HButton variant="secondary" @click="emit('update:show', false)">关闭</HButton>
      <HButton variant="primary" :disabled="!plans.length || importing" @click="run">
        {{ importing ? '导入中…' : `创建 ${plans.length} 个库` }}
      </HButton>
    </template>
  </HModal>
</template>

<style scoped>
.intro {
  margin: 0 0 12px;
  color: var(--tx-2);
  font-size: 13px;
  line-height: 1.6;
}
.row {
  display: flex;
  gap: 8px;
  align-items: center;
}
.or {
  color: var(--tx-3);
  font-size: 12px;
}
.mode-tag {
  color: var(--accent, #d9480f);
  font-size: 12px;
  font-weight: 600;
}
.plans {
  margin-top: 12px;
  max-height: 320px;
  overflow: auto;
  border: 1px solid var(--bd-1);
  border-radius: 8px;
  padding: 10px 12px;
}
.plan-count {
  margin: 0 0 8px;
  font-size: 13px;
  font-weight: 600;
}
.plan {
  display: flex;
  gap: 10px;
  align-items: baseline;
  padding: 4px 0;
  font-size: 13px;
  border-bottom: 1px dashed var(--bd-1);
}
.plan:last-child {
  border-bottom: none;
}
.plan-name {
  font-weight: 600;
  white-space: nowrap;
}
.plan-cats {
  color: var(--tx-2);
}
.plan-flat {
  color: var(--tx-3);
  font-style: italic;
}
.problem {
  margin-top: 4px;
  font-size: 12px;
}
</style>
