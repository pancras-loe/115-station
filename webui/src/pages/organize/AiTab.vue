<script setup lang="ts">
import { computed, ref } from 'vue'
import { Info } from '@lucide/vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HNumberInput from '@/components/hero/HNumberInput.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import SecretInput from '@/components/ui/SecretInput.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import FormActions from '@/components/ui/FormActions.vue'
import TestBanner, { type BannerState } from '@/components/ui/TestBanner.vue'
import { configApi } from '@/api'
import { useSetting } from '@/composables/useSetting'
import { useFeedback } from '@/composables/useFeedback'

const { message } = useFeedback()
// 键名 org-gpt 是历史的（这张卡早年叫「GPT 识别」），改名只会让已填的密钥消失
const { model, saving, save, reset } = useSetting('org-gpt', {
  enabled: false,
  url: 'https://api.deepseek.com',
  key: '',
  model: '',
  /** VICETK：服务商预设 siliconflow / deepseek / openai_compat / 空=自定义 */
  provider: '',
  /** AI 判定出来的结果：off 直接入库 / auto 按分数 / force 一律等人工确认 */
  confirm_mode: 'auto' as 'off' | 'auto' | 'force',
  /** auto 模式下的自动入库线（0-100） */
  min_score: 80,
})

/** VICETK：服务商预设（选即自动填 base_url，仍可手动改） */
const PROVIDERS = [
  { label: '硅基流动', value: 'siliconflow', url: 'https://api.siliconflow.cn/v1' },
  { label: 'DeepSeek', value: 'deepseek', url: 'https://api.deepseek.com/v1' },
  { label: 'OpenAI 兼容', value: 'openai_compat', url: 'https://api.openai.com/v1' },
  { label: '自定义', value: '', url: '' },
]
function onProviderChange(p: string) {
  model.value.provider = p
  const preset = PROVIDERS.find((x) => x.value === p)
  if (preset && preset.url) model.value.url = preset.url
}

/** VICETK：拉取模型列表（下拉选择） */
const modelOptions = ref<string[]>([])
const fetchingModels = ref(false)
async function fetchModels() {
  if (!model.value.key.trim()) {
    message.warning('先填 API 密钥再获取模型')
    return
  }
  fetchingModels.value = true
  try {
    const d = await configApi.listAiModels({ provider: model.value.provider, key: model.value.key, url: model.value.url })
    modelOptions.value = d.models ?? []
    if (!modelOptions.value.length) message.error('没拉到模型列表：检查密钥和服务商地址')
    else message.success(`拉到 ${modelOptions.value.length} 个模型`)
  } catch (e) {
    message.error(e instanceof Error ? e.message : '拉取模型列表失败')
  } finally {
    fetchingModels.value = false
  }
}

const CONFIRM_HINT: Record<string, string> = {
  off: 'AI 判定出来的结果和规则识别的一样，直接走后续整理，不停下来。',
  auto: '分数达到下面的线就直接整理，不够的停在「整理记录 → 待确认」等你点确认或改指定。',
  force: 'AI 判定出来的结果一律停在「整理记录 → 待确认」，由你确认后才入库。',
}

const banner = ref<BannerState | null>(null)
const testing = ref(false)
const checking = ref(false)

/** VICETK：翻译测试结果（人名 + 句子），连上后展示模型翻译质量 + 标准答案对照 */
const translateResult = ref<{ src: string; dst: string; want?: string; exact: boolean }[]>([])

/** 跑一遍后端校验并把结果画到 banner 上；返回是否通过 */
async function runTest(pendingTitle: string): Promise<boolean> {
  banner.value = { status: 'pending', title: pendingTitle }
  try {
    const d = await configApi.testAi({ url: model.value.url, key: model.value.key, model: model.value.model })
    // endpoint 是后端补全后真正请求的地址，地址填错时这一行最省排查时间
    banner.value = d.ok
      ? {
          status: 'ok',
          title: '连接成功 · 翻译测试',
          detail: d.endpoint,
          trailing: d.latency_ms ? `${d.latency_ms}ms` : undefined,
        }
      : { status: 'err', title: '连接失败', detail: [d.endpoint, d.error].filter(Boolean).join(' — ') }
    if (d.ok && d.name_result) {
      translateResult.value = [
        { src: d.name!, dst: d.name_result!, want: d.name_want, exact: true },
        { src: d.sentence!, dst: d.sentence_result!, want: d.sentence_want, exact: false },
      ]
    } else {
      translateResult.value = []
    }
    return !!d.ok
  } catch (e) {
    banner.value = { status: 'err', title: '连接失败', detail: e instanceof Error ? e.message : '' }
    translateResult.value = []
    return false
  }
}

/** 地址能不能解析出主机名（没写协议头按 https 补，和后端同一套规则） */
function parsableUrl(v: string): boolean {
  try {
    return !!new URL(/^[a-z][\w+.-]*:\/\//i.test(v) ? v : `https://${v}`).hostname
  } catch {
    return false
  }
}

/** 三项逐字段校验。开关关着时不校验——配置填一半也允许存着 */
const errors = computed(() => {
  const e = { url: '', key: '', model: '' }
  if (!model.value.enabled) return e
  const url = model.value.url.trim()
  if (!url) e.url = '请填写 API 地址'
  else if (!parsableUrl(url)) e.url = '地址格式不对，应形如 https://api.deepseek.com'
  if (!model.value.key.trim()) e.key = '请填写 API 密钥；本地模型不校验密钥，填个占位串即可'
  const name = model.value.model.trim()
  if (!name) e.model = '请填写模型名称'
  else if (/\s/.test(name)) e.model = '模型名称不该带空格，检查下是不是粘贴多了'
  return e
})
const hasError = computed(() => Object.values(errors.value).some(Boolean))

/** 点过保存/测试之后才亮红，免得一进页面满屏红字 */
const showErrors = ref(false)
const errorOf = (k: 'url' | 'key' | 'model') => (showErrors.value ? errors.value[k] : '')

async function test() {
  if (hasError.value) {
    showErrors.value = true
    message.warning('请先补全标红的项')
    return
  }
  // 开关关着时上面不校验，但测试连接本身要这三项
  if (!model.value.url.trim() || !model.value.model.trim()) {
    message.warning('请先填写 API 地址和模型名称')
    return
  }
  testing.value = true
  try {
    await runTest('正在连接模型接口…')
  } finally {
    testing.value = false
  }
}

/**
 * 开着的时候，保存前先把三项必填查一遍、再跑一次后端连通性校验。
 * 这张卡的配置只在「TMDB 全都搜不到」时才会被用到，存错了当场没有任何反馈，
 * 要等某次整理识别失败、翻日志才发现——所以宁可卡在保存这一步。
 */
async function saveChecked() {
  // 关着就是不启用，配置填一半也允许存着，下次开之前再补
  if (!model.value.enabled) {
    banner.value = null
    await save()
    return
  }
  if (hasError.value) {
    showErrors.value = true
    banner.value = null
    message.error('开启「AI 增强识别」后，标红的项都要填对才能保存')
    return
  }
  checking.value = true
  let ok = false
  try {
    ok = await runTest('正在校验模型接口…')
  } finally {
    checking.value = false
  }
  if (!ok) {
    message.error('模型接口校验未通过，配置未保存——按下方提示改完再保存')
    return
  }
  await save()
}
</script>

<template>
  <SectionCard title="AI 增强识别" hint="TMDB 识别失败时的兜底">
    <!-- 原来是一整块提示框；收成一行，细节进「启用」的问号 -->
    <p class="lead">
      <Info :size="14" />
      <span>规则识别全部落空时才调用大模型（每个条目最多两次），OpenAI 兼容接口都能填：DeepSeek、硅基流动、Ollama、vLLM…</span>
    </p>

    <FieldRow label="启用" tip="规则识别全部落空时的最后一环：先把原始文件名和所在目录交给大模型，让它说出片名、年份、类型和季集再搜 TMDB；还搜不中，就把 TMDB 搜到的几个候选交给它挑。接口按 OpenAI 协议调用：地址即各家文档里给的 base_url，后面追加 /chat/completions。关闭后整理流程完全不碰模型接口，下面填好的配置原样留着。开启时保存会先校验三项必填与接口连通性，通不过不落库。">
      <HSwitch v-model="model.enabled" />
    </FieldRow>
    <FieldRow :required="model.enabled" :error="errorOf('url')" label="AI 服务商" tip="选服务商自动填好 base_url（仍可手动改）；「自定义」给 Ollama / vLLM 等任意 OpenAI 兼容接口用。">
      <HSegmented v-model="model.provider" size="sm" :options="PROVIDERS" @update:model-value="(v) => onProviderChange(String(v))" />
    </FieldRow>
    <FieldRow :required="model.enabled" :error="errorOf('url')" label="API 地址" tip="填各家文档给的 base_url：DeepSeek 是 https://api.deepseek.com，OpenAI 是 https://api.openai.com/v1（/v1 属于地址的一部分，这里不会替你猜）。填整条完整路径也认。">
      <HInput v-model="model.url" :status="errorOf('url') ? 'error' : undefined" placeholder="如 https://api.deepseek.com" />
    </FieldRow>
    <FieldRow :required="model.enabled" :error="errorOf('key')" label="API 密钥" tip="大模型 API 密钥，推荐使用硅基流动等国内平台。本地模型（Ollama / vLLM）不校验密钥，但这里仍需填一个占位串（如 ollama）。">
      <SecretInput
        v-model="model.key"
        :reveal="{ key: 'org-gpt', field: 'key' }"
        :status="errorOf('key') ? 'error' : undefined"
        name="ai-api-key"
        placeholder="sk-xxx"
      />
    </FieldRow>
    <FieldRow :required="model.enabled" :error="errorOf('model')" label="模型名称" tip="填密钥后点「获取模型」拉列表选择，也能直接手填（列表里没有的照样能填）。">
      <div class="model-row">
        <HInput v-model="model.model" :status="errorOf('model') ? 'error' : undefined" placeholder="如 deepseek-chat" :input-attrs="{ list: 'ai-model-list' }" />
        <HButton variant="tertiary" :loading="fetchingModels" @click="fetchModels">获取模型</HButton>
      </div>
      <datalist id="ai-model-list">
        <option v-for="m in modelOptions" :key="m" :value="m" />
      </datalist>
    </FieldRow>

    <FieldRow
      label="AI 判定后"
      tip="AI 判定的结果比规则识别更容易出错，这里决定它们要不要先经你确认。每条 AI 判定都会打一个 0-100 的分：模型自评的把握度，年份、类型、片名对不上时封顶。整理记录里会标出「AI 识别 / AI 选定 N 分」，悬停可以看打分依据。"
      :hint="CONFIRM_HINT[model.confirm_mode]"
    >
      <HSegmented v-model="model.confirm_mode" size="sm" :options="[{ label: '直接整理', value: 'off' }, { label: '按分数', value: 'auto' }, { label: '一律人工确认', value: 'force' }]" />
    </FieldRow>
    <FieldRow
      v-if="model.confirm_mode === 'auto'"
      label="自动整理线"
      tip="分数不低于这条线的 AI 判定直接整理，低于的等人工确认。模型从候选里挑、片名又和文件名对不上的，最高只有 75 分，按默认 80 分的线会停下来。"
      hint="默认 80；调低放行更多，调高更保守"
    >
      <HNumberInput v-model="model.min_score" :min="0" :max="100" :step="5" style="width: 140px">
        <template #suffix>分</template>
      </HNumberInput>
    </FieldRow>
    <p v-if="model.confirm_mode !== 'off'" class="lead lead-sub">
      <Info :size="14" />
      <span>
        「基础配置 → 人工确认」打开时所有识别结果本来就要确认；因 AI 判定停下的条目，关掉那个开关后也不会被自动整理接手，仍然等你处理。
      </span>
    </p>

    <FormActions>
      <HButton variant="primary" :loading="checking || saving" :disabled="testing" @click="saveChecked">
        保存配置
      </HButton>
      <HButton variant="tertiary" :loading="testing" :disabled="checking || saving" @click="test">测试连接</HButton>
      <HButton variant="tertiary" :disabled="checking || saving || testing" @click="reset">重置配置</HButton>
    </FormActions>
    <TestBanner :state="banner" />
    <div v-if="translateResult.length" class="tr-test">
      <p class="tr-title">翻译测试（附标准译法，对照判断模型翻译是否正确）：</p>
      <div v-for="(r, i) in translateResult" :key="i" class="tr-item">
        <div class="tr-src">{{ r.src }}</div>
        <div class="tr-result">
          <span class="tr-arrow">→</span>
          <span class="tr-dst" :class="r.exact && r.want && r.dst !== r.want ? 'tr-wrong' : ''">
            {{ r.dst || '（无输出）' }}
            <span v-if="r.exact && r.want" class="tr-badge" :class="r.dst === r.want ? 'tr-ok' : 'tr-bad'">
              {{ r.dst === r.want ? '✓ 正确' : '✗ 译错' }}
            </span>
          </span>
        </div>
        <div v-if="r.want && r.dst !== r.want" class="tr-want-line">
          <span class="tr-want-label">标准译法</span>
          <span class="tr-want-dst">{{ r.want }}</span>
        </div>
      </div>
    </div>
  </SectionCard>
</template>

<style scoped>
.lead {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin: 0 0 14px;
  font-size: 12.5px;
  line-height: 1.7;
  color: var(--muted);
}
/* VICETK：模型名输入 + 获取模型按钮 */
.model-row {
  display: flex;
  gap: 8px;
  width: 100%;
}
.model-row :deep(.h-input) {
  flex: 1;
}
.lead :deep(svg) {
  flex-shrink: 0;
  margin-top: 4px;
}
.lead-sub {
  margin: -4px 0 8px;
}
/* VICETK：翻译测试结果展示 */
.tr-test {
  margin-top: 12px;
  padding: 10px 12px;
  border: 1px solid var(--c-border);
  border-radius: 8px;
  background: var(--c-bg-raised);
}
.tr-title {
  margin: 0 0 8px;
  font-size: 12.5px;
  color: var(--c-text-3);
}
.tr-item {
  padding: 8px 0;
  border-bottom: 1px dashed var(--c-border);
}
.tr-item:last-child {
  border-bottom: 0;
}
.tr-src {
  color: var(--c-text-3);
  font-size: 12.5px;
  line-height: 1.6;
  word-break: break-word;
}
.tr-result {
  display: flex;
  align-items: baseline;
  gap: 6px;
  margin-top: 3px;
  font-size: 13.5px;
  line-height: 1.7;
}
.tr-arrow {
  color: var(--c-text-3);
  flex-shrink: 0;
}
.tr-dst {
  color: var(--c-text-1);
  font-weight: 600;
  word-break: break-word;
  flex: 1;
  min-width: 0;
}
.tr-dst.tr-wrong {
  color: var(--c-danger);
}
.tr-badge {
  margin-left: 6px;
  font-size: 11px;
  font-weight: 600;
  padding: 1px 6px;
  border-radius: 4px;
  white-space: nowrap;
}
.tr-badge.tr-ok {
  background: var(--c-success-soft);
  color: var(--c-success);
}
.tr-badge.tr-bad {
  background: var(--c-danger-soft);
  color: var(--c-danger);
}
.tr-want-line {
  margin-top: 4px;
  font-size: 12px;
  line-height: 1.6;
  word-break: break-word;
}
.tr-want-label {
  display: inline-block;
  margin-right: 6px;
  padding: 0 5px;
  font-size: 11px;
  color: var(--c-success);
  background: var(--c-success-soft);
  border-radius: 3px;
}
.tr-want-dst {
  color: var(--c-success);
  font-weight: 600;
}
</style>
