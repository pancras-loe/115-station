<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import HColorInput from '@/components/hero/HColorInput.vue'
import HCheckbox from '@/components/hero/HCheckbox.vue'
import HSlider from '@/components/hero/HSlider.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import HButton from '@/components/hero/HButton.vue'
import HSpinner from '@/components/hero/HSpinner.vue'
import HTabs from '@/components/hero/HTabs.vue'
import HNumberInput from '@/components/hero/HNumberInput.vue'
import HPopconfirm from '@/components/hero/HPopconfirm.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HSelect from '@/components/hero/HSelect.vue'
import { ImageUp, RefreshCw } from '@lucide/vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import SchedulePicker from '@/components/ui/SchedulePicker.vue'
import PluginLogPanel from './PluginLogPanel.vue'
import { pluginsApi } from '@/api'
import type { CoverGenConfig } from '@/api/plugins'
import { toastError, useFeedback } from '@/composables/useFeedback'

const { message } = useFeedback()

const DEFAULTS: CoverGenConfig = {
  enabled: true,
  cron: '0 0 * * *',
  style: 'editorial_c',
  strategy: 'added',
  include: '',
  blacklist: '',
  titles: '',
  resolution: '720p',
  poster_count: 6,
  background: 'auto',
  custom_color: '#263445',
  blur: 36,
  color_ratio: 0.72,
  use_primary: true,
  // VICETK（ETK 并入）：数字角标默认关（ETK 同款默认），徽章样式、12% 大小
  show_item_count: false,
  badge_style: 'badge',
  badge_size_ratio: 0.12,
  exclude_libraries: [],
}

const form = ref<CoverGenConfig>({ ...DEFAULTS })
const tab = ref('style')
const thumbsEl = ref<HTMLElement | null>(null)
const saving = ref(false)

// ---- 上传字体（分类名称 / 角标数字）----
const fonts = ref<string[]>([])
const uploading = ref(false)
const fontInput = ref<HTMLInputElement | null>(null)
const titleFontOptions = computed(() => [
  { label: '默认（霞鹜文楷）', value: '' },
  ...fonts.value.map((f) => ({ label: f, value: f })),
])
const badgeFontOptions = computed(() => [
  { label: '默认（WDCH 黑体）', value: '' },
  ...fonts.value.map((f) => ({ label: f, value: f })),
])
async function loadFonts() {
  try {
    fonts.value = (await pluginsApi.coverGenFonts()).fonts ?? []
  } catch {
    fonts.value = []
  }
}
function pickFont() {
  fontInput.value?.click()
}
async function onFontChange(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  uploading.value = true
  try {
    await pluginsApi.uploadCoverFont(file)
    message.success('字体已上传')
    await loadFonts()
  } catch (err) {
    toastError(err, '字体上传失败')
  } finally {
    uploading.value = false
    input.value = ''
  }
}

const STYLES = [
  { v: 'editorial_a', label: 'A · 电影档案馆', desc: '宋体标题 · 阶梯海报' },
  // VICETK: 幻彩叠影（ETK 单图1），排 B；原 B 起顺延
  { v: 'vicetk_kaleido', label: 'B · 幻彩叠影', desc: '单图主视觉 · 马卡龙叠影（ETK 单图1）' },
  { v: 'editorial_b', label: 'C · 美术馆画册', desc: '浅色海报底纹 · 四宫格' },
  { v: 'editorial_c', label: 'D · 流媒体主视觉', desc: '四海报拼贴' },
  { v: 'editorial_d', label: 'E · 主海报标题栏', desc: '单张主视觉 · 深蓝标题' },
  { v: 'editorial_e', label: 'F · 胶片序列', desc: '五格画面 · 胶片齿孔' },
  { v: 'editorial_f', label: 'G · 倾斜海报墙', desc: '错位海报墙 · 左侧标题' },
  { v: 'editorial_g', label: 'H · 拍立得', desc: '散落相片 · 模糊背景' },
  { v: 'editorial_h', label: 'I · 大字海报', desc: '巨型标题压图 · 竖排英文' },
  { v: 'editorial_i', label: 'J · 封面流', desc: '居中放大 · 地面倒影' },
]

const STRATEGIES = [
  { label: '按加入日期，取最新的', value: 'added' },
  { label: '按发行日期，取最新的', value: 'release' },
  { label: '按标题排序，取前面的', value: 'title' },
  { label: '按评分，取最高的', value: 'rating' },
]

const BACKGROUNDS = [
  { label: '按媒体库稳定配色', value: 'auto' },
  { label: '提取主海报颜色', value: 'poster' },
  { label: '使用自定义颜色', value: 'custom' },
]

const SWATCHES = ['#263445', '#3a2d4f', '#1f4a45', '#5a2b36', '#6b4a24', '#2b3a67', '#111418']

// ============ 预览 ============
// 缩略图用后端合成的占位海报画，打开弹窗即有；「真实海报」按需开，按当前未保存的配置出图。
const samples = ref<Record<string, string>>({})
const samplesLoading = ref(false)
const liveOn = ref(false)
const liveImage = ref('')
const liveLib = ref<string | null>(null)
const liveLibs = ref<string[]>([])
const librariesLoading = ref(false)
const librariesError = ref('')
async function loadLibraries() {
  librariesLoading.value = true
  librariesError.value = ''
  try {
    liveLibs.value = (await pluginsApi.coverGenLibraries()).libraries ?? []
  } catch (e) {
    librariesError.value = e instanceof Error ? e.message : '媒体库列表加载失败'
  } finally {
    librariesLoading.value = false
  }
}

/** VICETK（ETK 并入）：勾选忽略的库（exclude_libraries） */
function toggleExcludeLib(lib: string, on: boolean) {
  const cur = form.value.exclude_libraries ?? []
  form.value.exclude_libraries = on ? [...cur, lib] : cur.filter((x) => x !== lib)
}
const activeLibs = computed(() => liveLibs.value.filter((l) => !(form.value.exclude_libraries ?? []).includes(l)))
const liveLoading = ref(false)
const liveErr = ref('')

// 滑块拖动、连续改色会连发请求；只认最后一次的响应，旧的晚到也丢掉。
let sampleSeq = 0
let liveSeq = 0

async function loadSamples() {
  const seq = ++sampleSeq
  samplesLoading.value = true
  try {
    const d = await pluginsApi.coverGenSample({ config: form.value, live: false, library: liveLib.value ?? '' })
    if (seq === sampleSeq) samples.value = d.samples ?? {}
  } catch (e) {
    if (seq === sampleSeq) toastError(e, '预览生成失败')
  } finally {
    if (seq === sampleSeq) samplesLoading.value = false
  }
}

async function loadLive() {
  const seq = ++liveSeq
  liveLoading.value = true
  liveErr.value = ''
  try {
    const d = await pluginsApi.coverGenSample({ config: form.value, live: true, library: liveLib.value ?? '' })
    if (seq !== liveSeq) return
    liveImage.value = d.image ?? ''
    liveLib.value = d.library ?? liveLib.value
  } catch (e) {
    if (seq !== liveSeq) return
    liveImage.value = ''
    liveErr.value = e instanceof Error ? e.message : '预览失败'
  } finally {
    if (seq === liveSeq) liveLoading.value = false
  }
}

function toggleLive() {
  liveOn.value = !liveOn.value
  if (liveOn.value) void loadLive()
}

let timer: ReturnType<typeof setTimeout> | undefined
function schedule(fn: () => void) {
  clearTimeout(timer)
  timer = setTimeout(fn, 350)
}

// 影响画面的字段：缩略图与真实预览都要重画（选中的库名也是缩略图上的标题）
watch(
  () => [form.value.background, form.value.custom_color, form.value.color_ratio, form.value.blur, form.value.titles, liveLib.value],
  () => {
    schedule(() => {
      void loadSamples()
      if (liveOn.value) void loadLive()
    })
  },
)
// 只影响真实预览的字段：换样式（缩略图五张都有了）、换取图范围
watch(
  () => [form.value.style, form.value.strategy, form.value.poster_count, form.value.include, form.value.blacklist],
  () => {
    if (liveOn.value) schedule(() => void loadLive())
  },
)

const stageSrc = computed(() => {
  if (liveOn.value) return liveImage.value
  return samples.value[form.value.style] ?? ''
})
const stageBusy = computed(() => (liveOn.value ? liveLoading.value : samplesLoading.value && !stageSrc.value))
const showBlur = computed(() => form.value.style === 'editorial_c')
// A、F–I 的底色、压暗和点缀色都跟随「背景」配置，B–E 是固定配色。
const showBackground = computed(() =>
  ['editorial_a', 'editorial_f', 'editorial_g', 'editorial_h', 'editorial_i'].includes(form.value.style),
)

// ============ 已生成 ============
const covers = ref<{ name: string; time?: string }[]>([])
const coverStamp = ref(Date.now())

async function loadCovers() {
  try {
    covers.value = (await pluginsApi.coverGenList()).data ?? []
  } catch {
    covers.value = []
  }
  coverStamp.value = Date.now()
}

async function clean() {
  try {
    const d = await pluginsApi.cleanCoverGen()
    message.success(d.message || '缓存已清理')
    await loadCovers()
  } catch (e) {
    toastError(e, '清理失败')
  }
}

// ============ 打开 / 保存 ============
onMounted(async () => {
  tab.value = 'style'
  liveOn.value = false
  liveImage.value = ''
  liveErr.value = ''
  void loadLibraries()
  try {
    const d = await pluginsApi.coverGenConfig()
    const c = d.data ?? {}
    form.value = { ...DEFAULTS, ...Object.fromEntries(Object.entries(c).filter(([, x]) => x !== null && x !== '')) }
  } catch {
    form.value = { ...DEFAULTS }
  }
  void loadSamples()
  void loadCovers()
  // 上传字体列表（分类名称 / 角标数字可选字体）
  void loadFonts()
  // 已选样式可能排在列表后面，打开时把它滚进可视区。
  await nextTick()
  thumbsEl.value?.querySelector('.thumb.on')?.scrollIntoView({ block: 'nearest' })
})

async function save(): Promise<boolean> {
  saving.value = true
  try {
    await pluginsApi.saveCoverGen({ ...form.value, cron: form.value.cron.trim() })
    message.success('配置已保存')
    return true
  } catch (e) {
    toastError(e, '保存失败')
    return false
  } finally {
    saving.value = false
  }
}

// 「立即生成」先保存当前所选样式/数字/字体，再触发生成——否则生成用的是上次已保存
// 的旧配置，用户改了样式没点「保存」就会「选 B 却生成 A」。
async function runNow() {
  if (!(await save())) return
  emit('run')
}

defineProps<{ running?: boolean }>()
const emit = defineEmits<{ run: [] }>()
defineExpose({ loadCovers })
</script>

<template>
  <div class="cg-page">
    <header class="cg-head">
      <div>
        <h2 class="cg-title">媒体库海报</h2>
        <p class="cg-desc">从 Emby 媒体库选海报合成带库名的封面并推送；支持定时。改完配置点保存，点「立即生成」马上出图。</p>
      </div>
      <div class="cg-actions">
        <HButton variant="tertiary" :disabled="saving" @click="save">保存</HButton>
        <HButton variant="primary" :loading="running" @click="runNow">立即生成</HButton>
      </div>
    </header>
    <div class="h-tabs-page">
<HTabs v-model="tab" :items="[{ value: 'style', label: '封面样式' }, { value: 'title', label: '标题与范围' }, { value: 'run', label: '生成与定时' }, { value: 'gallery', label: '已生成', count: covers.length }, { value: 'log', label: '日志' }]" />
<template v-if="tab === 'style'">
        <!-- 预览固定在左边、样式列表在右边独立滚动：之前列表排在预览下方，
             往下翻着挑样式时预览已经滚出视野，选完还得再翻回去看效果。 -->
        <div class="pane pane-style">
          <div class="studio">
            <div class="stage">
              <img v-if="stageSrc" :src="stageSrc" alt="封面预览" />
              <div v-else-if="liveErr" class="stage-msg err">{{ liveErr }}</div>
              <div v-if="stageBusy" class="stage-mask"><HSpinner size="sm" /></div>
              <span class="stage-tag">
                <template v-if="liveOn">真实海报{{ liveLib ? ` · ${liveLib}` : '' }}</template>
                <template v-else>示意海报</template>
              </span>
            </div>
            <div class="stage-bar">
              <HButton size="sm" :variant="liveOn ? 'secondary' : 'tertiary'" @click="toggleLive">
                <template #icon><ImageUp :size="14" /></template>
                {{ liveOn ? '切回示意图' : '用真实海报预览' }}
              </HButton>
              <HSelect v-if="liveOn && liveLibs.length" v-model="liveLib" class="lib-select" :options="liveLibs.map((x) => ({ label: x, value: x }))" />
              <HButton variant="ghost" size="sm" v-if="liveOn" :loading="liveLoading" @click="loadLive">
                <template #icon><RefreshCw :size="14" /></template>
              </HButton>
              <span class="bar-hint">预览不保存、不推送 Emby</span>
            </div>

            <div v-if="showBackground || showBlur" class="knobs">
              <div v-if="showBackground" class="knob">
                <div class="knob-label">强调色取色</div>
                <HSelect v-model="form.background" :options="BACKGROUNDS" />
              </div>
              <div v-if="showBackground" class="knob">
                <div class="knob-label">
                  强调色浓度 <span class="knob-val">{{ Math.round(form.color_ratio * 100) }}%</span>
                </div>
                <HSlider v-model="form.color_ratio" :min="0" :max="1" :step="0.01" aria-label="取色比例" />
              </div>
              <div v-if="showBackground && form.background === 'custom'" class="knob">
                <div class="knob-label">自定义颜色</div>
                <HColorInput v-model="form.custom_color" :swatches="SWATCHES" />
              </div>
              <div v-if="showBlur" class="knob">
                <div class="knob-label">
                  遮罩浓度 <span class="knob-val">{{ form.blur }}</span>
                </div>
                <HSlider v-model="form.blur" :min="0" :max="95" :step="1" aria-label="遮罩浓度" />
                <div class="knob-hint">越大海报越暗、标题越清楚</div>
              </div>
            </div>

            <!-- VICETK（ETK 媒体库封面并入）：数字角标（所有样式显示） -->
            <div class="knobs">
              <div class="knob">
                <label class="count-toggle">
                  <HSwitch v-model="form.show_item_count" aria-label="显示媒体数量" />
                  <span>显示媒体数量</span>
                </label>
              </div>
              <template v-if="form.show_item_count">
                <div class="knob">
                  <div class="knob-label">数字样式</div>
                  <HSegmented
                    :model-value="form.badge_style || 'badge'"
                    :options="[{ label: '徽章', value: 'badge' }, { label: '缎带', value: 'ribbon' }]"
                    size="sm"
                    @update:model-value="(v) => (form.badge_style = String(v))"
                  />
                </div>
                <div class="knob">
                  <div class="knob-label">
                    数字大小 <span class="knob-val">{{ Math.round((form.badge_size_ratio ?? 0.12) * 100) }}%</span>
                  </div>
                  <HSlider v-model="form.badge_size_ratio" :min="0.08" :max="0.20" :step="0.01" aria-label="数字大小" />
                </div>
              </template>
            </div>

            <!-- VICETK：上传字体（分类名称 / 角标数字） -->
            <div class="knobs">
              <div class="knob">
                <div class="knob-label">字体</div>
                <div class="font-row">
                  <HSelect v-model="form.title_font" :options="titleFontOptions" aria-label="分类名称字体" />
                  <HSelect v-model="form.badge_font" :options="badgeFontOptions" aria-label="角标数字字体" />
                  <HButton size="sm" variant="secondary" :loading="uploading" @click="pickFont">上传字体</HButton>
                </div>
                <div class="knob-hint">分类名称默认霞鹜文楷、角标数字默认 WDCH 黑体；上传 .ttf/.otf 后可选用</div>
              </div>
              <input ref="fontInput" type="file" accept=".ttf,.otf" style="display: none" @change="onFontChange" />
            </div>
          </div>

          <div ref="thumbsEl" class="thumbs" role="listbox" aria-label="封面样式">
            <button
              v-for="s in STYLES"
              :key="s.v"
              type="button"
              role="option"
              class="thumb"
              :class="{ on: form.style === s.v }"
              :aria-selected="form.style === s.v"
              @click="form.style = s.v"
            >
              <span class="thumb-img">
                <img v-if="samples[s.v]" :src="samples[s.v]" :alt="s.label" />
              </span>
              <span class="thumb-cap"><b>{{ s.label }}</b><span>{{ s.desc }}</span></span>
            </button>
          </div>
        </div>
</template>
<template v-if="tab === 'title'">
        <div class="pane">
          <!-- VICETK（ETK 并入）：标题映射/仅生成/排除 三个文本框移除，改 ETK
               「选择要【忽略】的媒体库」勾选框；标题自动生成（中文=库名，英文后端推断） -->
          <FieldRow label="选择要【忽略】的媒体库" wide hint="勾选的库不生成封面；不勾 = 全部生成。标题自动按库名生成（中文 = 库名，英文自动推断）。">
            <div class="lib-checks">
              <!-- HCheckbox 根元素本身就是 label：外层再套一层 label 会把一次点击
                   派发两次切换（开了又关），看起来就是「点不动」。外层用 div -->
              <div v-for="lib in liveLibs" :key="lib" class="lib-check">
                <HCheckbox
                  :checked="(form.exclude_libraries ?? []).includes(lib)"
                  :aria-label="`忽略 ${lib}`"
                  @update:checked="(v: boolean) => toggleExcludeLib(lib, Boolean(v))"
                />
                <span>{{ lib }}</span>
              </div>
              <p v-if="librariesLoading" class="muted">正在读取媒体库列表…</p>
              <template v-else-if="librariesError">
                <span class="muted">{{ librariesError }}</span>
                <HButton size="sm" variant="ghost" @click="loadLibraries">重试</HButton>
              </template>
              <p v-else-if="!liveLibs.length" class="muted">暂无媒体库，请先配置 Emby 或同步媒体库。</p>
            </div>
          </FieldRow>
          <p class="muted libs">将生成：{{ activeLibs.join('、') || '（无）' }}</p>
        </div>
</template>
<template v-if="tab === 'run'">
        <div class="pane">
          <FieldRow label="定时生成" wide tip="到点重新生成全部封面并推送 Emby。关闭只停止定时重绘；新媒体库仍按保存样式自动补齐首次封面，也可手动生成。">
            <SchedulePicker v-model="form.cron" v-model:enabled="form.enabled" toggle placeholder="0 0 * * *" />
          </FieldRow>
          <FieldRow label="海报选取策略">
            <HSelect v-model="form.strategy" :options="STRATEGIES" />
          </FieldRow>
          <FieldRow label="取图数量" tip="每个媒体库按选取策略取 1–12 张海报；A 用前 3 张，B/C 用前 4 张，D 用首张，E 用前 5 张。">
            <HNumberInput v-model="form.poster_count" :min="1" :max="12" />
          </FieldRow>
          <FieldRow label="输出分辨率">
            <HSegmented v-model="form.resolution" size="sm" :options="[{ label: '480p', value: '480p' }, { label: '720p', value: '720p' }, { label: '1080p', value: '1080p' }]" />
          </FieldRow>
        </div>
</template>
<template v-if="tab === 'gallery'">
        <div class="pane">
          <div class="gallery-head">
            <span class="muted">本地缓存的最近一次生成结果，点击在新标签打开原图。</span>
            <HButton variant="ghost" size="sm" @click="loadCovers">
              <template #icon><RefreshCw :size="14" /></template>
              刷新
            </HButton>
            <HPopconfirm @confirm="clean" danger :disabled="!covers.length">
<HButton variant="danger-soft" size="sm" :disabled="!covers.length">清理缓存</HButton>
<template #content>只删除本地生成缓存，不会删除 Emby 当前海报。继续？</template>
</HPopconfirm>
          </div>
          <!-- 点缩略图在新标签打开原图（替代 NImage 的灯箱预览：手机上新标签页能双指缩放，比灯箱顺手） -->
          <template v-if="covers.length">
            <div class="gallery">
              <figure v-for="c in covers" :key="c.name" class="cover">
                <a :href="`${pluginsApi.coverPreviewUrl(c.name)}&s=${coverStamp}`" target="_blank" rel="noopener">
                  <img
                    :src="`${pluginsApi.coverPreviewUrl(c.name)}&s=${coverStamp}`"
                    :alt="c.name"
                    loading="lazy"
                    class="cover-img"
                  />
                </a>
                <figcaption>{{ c.name }}<span>{{ c.time }}</span></figcaption>
              </figure>
            </div>
          </template>
          <p v-else class="muted empty">还没有生成过封面，保存配置后在插件卡片上点「立即生成」。</p>
        </div>
</template>
<PluginLogPanel v-if="tab === 'log'" plugin-key="covergen" class="pane" />
</div>
  </div>
</template>

<style scoped>
/* 各页签等高：切页签时弹窗不跳；内容超出时只在页签内部滚 */
.pane {
  height: min(512px, calc(100vh - 240px));
  overflow-y: auto;
  padding: 4px 2px 2px;
}

.pane-style {
  display: grid;
  /* VICETK：右侧样式列表加宽（236→320），预览区相应收窄 */
  grid-template-columns: minmax(0, 1fr) 320px;
  gap: 16px;
  overflow: hidden;
}
.studio {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
}
.stage {
  position: relative;
  /* VICETK：预览框限宽居中，不再撑满整个左栏 */
  max-width: 560px;
  width: 100%;
  margin: 0 auto;
  /* 关键：作为 flex 列成员默认 flex-shrink:1，设置项变多时会把预览框从 315px 压到
     100px 出头，封面被裁成一条横带（「比例不对、没显示完整」）。禁止收缩，保持 16:9，
     下方设置项在 .studio 内滚动。 */
  flex-shrink: 0;
  aspect-ratio: 16 / 9;
  object-fit: cover;
  border-radius: 12px;
  border-radius: var(--radius);
  overflow: hidden;
  background: var(--c-bg-raised);
  border: 1px solid var(--c-border);
}
.stage img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}
.stage-mask {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  background: color-mix(in srgb, var(--c-bg-elevated) 45%, transparent);
}
.stage-msg {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  padding: 24px;
  text-align: center;
  font-size: 13px;
}
.stage-msg.err {
  color: var(--c-danger);
}
.stage-tag {
  position: absolute;
  left: 8px;
  bottom: 8px;
  padding: 2px 8px;
  border-radius: var(--r-sm);
  font-size: 11px;
  color: var(--c-text-inverse);
  background: color-mix(in srgb, var(--c-bg-inverse) 72%, transparent);
}
.stage-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 10px;
}
.lib-select {
  width: 160px;
}
.bar-hint {
  margin-left: auto;
  font-size: 11.5px;
  color: var(--c-text-4);
}

.knobs {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px 20px;
  margin-top: 14px;
  padding-top: 14px;
  border-top: 1px solid var(--c-border);
}
.knob-label {
  display: flex;
  justify-content: space-between;
  margin-bottom: 6px;
  font-size: 12.5px;
  color: var(--c-text-2);
}
/* VICETK（ETK 并入）：数字角标开关行 + 忽略库勾选列表 */
.count-toggle {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  font-size: 13px;
  color: var(--c-text-1);
  cursor: pointer;
}
.lib-checks {
  display: flex;
  flex-wrap: wrap;
  gap: 10px 24px;
  padding: 4px 0;
}
.lib-check {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-size: 13px;
  cursor: pointer;
}
.knob-val {
  color: var(--c-text-3);
  font-variant-numeric: tabular-nums;
}
.knob-hint {
  margin-top: 4px;
  font-size: 11.5px;
  color: var(--c-text-3);
}
/* VICETK：上传字体选择行 */
.font-row {
  display: flex;
  align-items: center;
  gap: 10px;
}
.font-row :deep(.h-select) {
  flex: 1;
  min-width: 0;
}

.thumbs {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-height: 0;
  overflow-y: auto;
  padding: 2px 6px 2px 2px;
}
.thumb {
  all: unset;
  cursor: pointer;
  flex: none;
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  align-items: center;
  gap: 10px;
  padding: 5px;
  border: 1.5px solid var(--c-border);
  border-radius: var(--radius);
  transition: border-color 0.15s, box-shadow 0.15s;
}
.thumb:hover {
  border-color: var(--c-border-strong);
}
.thumb:focus-visible {
  outline: 2px solid var(--c-primary);
  outline-offset: 2px;
}
.thumb.on {
  border-color: var(--c-primary);
  box-shadow: 0 0 0 2px var(--c-primary-soft);
}
.thumb-img {
  aspect-ratio: 16 / 9;
  object-fit: cover;
  border-radius: 12px;
  border-radius: var(--r-sm);
  overflow: hidden;
  background: var(--c-bg-raised);
}
.thumb-img img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}
.thumb-cap {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  font-size: 11px;
  line-height: 1.35;
  color: var(--c-text-3);
}
.thumb-cap > * {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.thumb-cap b {
  font-weight: 600;
  font-size: 12px;
  color: var(--c-text-1);
}
.thumb.on .thumb-cap b {
  color: var(--c-primary);
}

.libs {
  margin: 4px 0 0;
}
.muted {
  color: var(--c-text-3);
  font-size: 12px;
}

.gallery-head {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 10px;
}
.gallery-head .muted {
  flex: 1;
}
.gallery {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}
.cover {
  margin: 0;
  border: 1px solid var(--c-border);
  border-radius: var(--radius);
  overflow: hidden;
}
.cover-img {
  display: block;
  width: 100%;
  aspect-ratio: 16 / 9;
  object-fit: cover;
  border-radius: 12px;
}
.cover-img :deep(img) {
  width: 100%;
  height: 100%;
}
.cover figcaption {
  display: flex;
  justify-content: space-between;
  gap: 6px;
  padding: 4px 8px;
  font-size: 11.5px;
  color: var(--c-text-2);
}
.cover figcaption span {
  color: var(--c-text-3);
}
.empty {
  padding: 60px 0;
  text-align: center;
}

.foot {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

@media (max-width: 720px) {
  .pane {
    height: auto;
    max-height: calc(100vh - 220px);
  }
  /* 窄屏上下排：样式改成预览上方的一条横向滑条，点选后效果就在正下方 */
  .pane-style {
    display: flex;
    flex-direction: column;
    overflow-y: auto;
  }
  .studio {
    overflow: visible;
  }
  .thumbs {
    order: -1;
    flex-direction: row;
    overflow: auto hidden;
    padding: 2px 2px 6px;
  }
  .thumb {
    grid-template-columns: 1fr;
    width: 132px;
    gap: 4px;
  }
  .knobs {
    grid-template-columns: 1fr;
  }
  .gallery {
    grid-template-columns: 1fr 1fr;
  }
  .bar-hint {
    display: none;
  }
}
</style>
