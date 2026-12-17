<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import type { RouteLocationRaw } from 'vue-router'
import HSwitch from '@/components/hero/HSwitch.vue'
import { ArrowRight } from '@lucide/vue'
import { useSetting } from '@/composables/useSetting'
const {model:flags,save:saveFlags,load:loadFlags}=useSetting('org-steps',{recognize:true,wash:true,probe:true,classify:true,rename:true,move:true,strm:true,scrape:true,emby:true,translate:true,cover:true,wall:true,notify:true})
onMounted(()=>{void loadFlags()})
const stepKey:Record<string,keyof typeof flags.value>={'洗版':'wash','重命名':'rename'}
import { configApi, organizeApi } from '@/api'
import type { LibScrape, LibScrapeView } from '@/api/organize'

/**
 * 整理流水线，每一步下面一行小字写当前怎么设的，点了跳到改它的地方（2026-10-20，参考 LitePan 的流程预览）。
 * 原来是一行写死的「识别 → … → 刷新 Emby」，可这些设置散在四五处（AI 页签、洗版页签、库卡片、影视刮削、Emby），
 * 新用户拼不出整条链路。
 *
 * **只读、只放跳转**：这里多一个开关就多一处整存整取的编辑入口（incr.cron 那种互相覆盖的坑），
 * 人工确认是例外 —— 它就在本页下面，由 BasicTab 传进来。
 * 各项读不到就不写那行小字，不影响别的。
 */
const props = defineProps<{ manualConfirm: boolean }>()
const router = useRouter()

const aiOn = ref<boolean | null>(null)
const washMode = ref('')
const libs = ref<LibScrapeView[] | null>(null)
const probe = ref<boolean | null>(null)
const emby = ref<{ on: boolean; refresh: boolean } | null>(null)

onMounted(() => {
  void configApi
    .getSetting<{ enabled: boolean }>('org-gpt', { enabled: false })
    .then((v) => (aiOn.value = !!v.enabled))
    .catch(() => {})
  void organizeApi
    .getWash()
    .then((d) => {
      // 只认第一条 mode（全局那条）；按分类分开写的不细说，点进去看
      const m = /^\s*mode:\s*([a-z_]+)/m.exec(d.config ?? '')
      washMode.value = m ? m[1] : (d.config ?? '').trim() ? 'custom' : 'none'
    })
    .catch(() => {})
  void organizeApi
    .getScrapeConfig()
    .then((d) => {
      libs.value = (d.libs ?? []).filter((l) => l.mode !== 'self')
      probe.value = !!d.cfg?.probe_streams
    })
    .catch(() => {})
  void configApi
    .getSetting<{ server_url: string; refresh_enabled: boolean }>('emby', { server_url: '', refresh_enabled: true })
    .then((v) => (emby.value = { on: !!v.server_url?.trim(), refresh: v.refresh_enabled !== false }))
    .catch(() => {})
})

const WASH_TEXT: Record<string, string> = {
  replace: '更优的替换旧版',
  max_size: '更优的替换旧版',
  min_size: '更优的替换旧版',
  skip: '已有就跳过',
  coexist: '多版本共存',
  custom: '已配置',
  none: '未配置，只按文件去重',
}
const SCRAPE_TEXT: Record<LibScrape, string> = { auto: '自动刮', manual: '只手动刮', off: '交给 Emby' }

/** 刮削：一个库直接写方式，几个库写「自动 2 · 交给 Emby 1」 */
const scrapeNote = computed(() => {
  const ls = libs.value
  if (!ls?.length) return ''
  if (ls.length === 1) return SCRAPE_TEXT[ls[0].scrape]
  const n: Partial<Record<LibScrape, number>> = {}
  for (const l of ls) n[l.scrape] = (n[l.scrape] ?? 0) + 1
  return (['auto', 'manual', 'off'] as LibScrape[])
    .filter((k) => n[k])
    .map((k) => `${SCRAPE_TEXT[k]} ${n[k]}`)
    .join(' · ')
})

interface Step {
  name: string
  note?: string
  /** 小字要不要上警告色（「Emby 未配置」这种） */
  warn?: boolean
  to?: RouteLocationRaw
  /** 停在这一步（人工确认） */
  stop?: boolean
}
const tab = (t: string): RouteLocationRaw => ({ name: 'organize', query: { tab: t } })

const steps = computed<Step[]>(() => {
  const e = emby.value
  return [
    {
      name: '识别',
      note: aiOn.value === null ? undefined : aiOn.value ? '含 AI 增强' : 'TMDB 搜索',
      to: tab('ai'),
      stop: props.manualConfirm,
    },
    { name:'媒体信息',note:'按配置读取，挂载直探在入库后' },
    { name: '整理策略', note: '按分类规则', to: tab('category') },
    { name: '洗版', note: washMode.value ? (WASH_TEXT[washMode.value] ?? washMode.value) : undefined, to: tab('wash') },
    { name: '重命名', note: '按命名模板', to: tab('rename') },
    { name: '搬入媒体库' },
    { name: '写 STRM' },
    { name: '刮削', note: scrapeNote.value || undefined, to: { name: 'scrape' } },
    {
      name: '刷新 Emby',
      note: !e ? undefined : !e.on ? '未配置 Emby' : !e.refresh ? '已关闭' : probe.value ? '并提前探测' : '只刷新',
      warn: !!e && !e.on,
      to: e && !e.on ? { name: 'settings', query: { tab: 'emby' } } : probe.value === null ? undefined : { name: 'scrape', query: { tab: 'media' } },
    },
    {name:'翻译与人物补全',note:'刮削后按原功能配置执行'},
    {name:'媒体库海报',note:'合并本轮变动后定向更新'},
    {name:'海报墙更新',note:'刷新本地片目索引'},
    {name:'入库通知',note:'整理成功通知，可单独关闭'},
  ]
})
</script>

<template>
  <ol class="pipe" aria-label="整理流水线">
    <li v-for="(s, i) in steps" :key="s.name" class="step" :class="{ 'is-disabled': stepKey[s.name] && !flags[stepKey[s.name]!] }">
      <div class="step-body">
        <div class="step-head">
          <span class="step-index">{{ String(i + 1).padStart(2, '0') }}</span>
          <span class="step-name" :class="{ 'is-stop': s.stop }">{{ s.name }}</span>
          <HSwitch v-if="stepKey[s.name]" v-model="flags[stepKey[s.name]!]" :aria-label="`${s.name}开关`" size="sm" @update:model-value="()=>saveFlags()"/>
        </div>
      </div>
      <div class="step-caption">
        <button
          v-if="s.note && s.to"
          type="button"
          class="step-note link"
          :class="{ warn: s.warn }"
          :title="`去改：${s.name}`"
          @click="router.push(s.to)"
        >
          {{ s.note }}
        </button>
        <span v-else-if="s.note" class="step-note" :class="{ warn: s.warn }">{{ s.note }}</span>
        <span v-if="stepKey[s.name] && !flags[stepKey[s.name]!]" class="step-mode">跳过此步骤</span>
      </div>
      <ArrowRight v-if="i < steps.length - 1" class="flow-arrow" :size="15" aria-hidden="true" />
    </li>
  </ol>
</template>

<style scoped>
.pipe {
  display: flex;
  flex-wrap: wrap;
  align-items: stretch;
  gap: 10px 22px;
  margin: 0 0 14px;
  padding: 10px 12px;
  border-radius: var(--r-lg);
  background: var(--surface-secondary);
  list-style: none;
}
.step { min-width: 0; position: relative; flex: 0 0 160px; width: 160px; }
.flow-arrow { position: absolute; right: -19px; top: 15px; color: var(--muted); }
.step-caption { display: flex; flex-direction: column; gap: 2px; padding: 5px 3px 0; }
.step-mode { font-size: 10px; color: var(--muted); }
.step-body {
  display: flex;
  flex-direction: column;
  gap: 3px;
  height: 44px;
  justify-content: center;
  box-sizing: border-box;
  padding: 7px 9px;
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  background: var(--surface);
}
.step-head { display: flex; align-items: center; gap: 7px; min-width: 0; }
.step-head :deep(.switch) { margin-left: auto; }
.step-index { font-size: 10px; font-variant-numeric: tabular-nums; color: var(--muted); }
.is-disabled .step-name, .is-disabled .step-note { opacity: .55; }
@media (max-width: 760px) { .pipe { padding: 8px; } }
@media (max-width: 440px) { .step { flex-basis: 140px; width: 140px; } .step-head { gap: 4px; } }
.step-name {
  font-size: 12.5px;
  color: var(--foreground);
  white-space: nowrap;
}
.step-name.is-stop {
  padding: 1px 8px;
  border-radius: 999px;
  background: var(--warning-soft);
  color: var(--warning-soft-foreground);
  font-weight: 500;
}
.step-note {
  padding: 0;
  border: 0;
  background: none;
  font: inherit;
  font-size: 11px;
  color: var(--muted);
  white-space: normal;
  text-align: left;
  line-height: 1.5;
  min-height: 17px;
}
.step-note.link {
  cursor: pointer;
}
.step-note.link:hover {
  color: var(--accent);
  text-decoration: underline;
}
.step-note.warn {
  color: var(--warning-soft-foreground);
}
.pipe-arrow {
  margin-top: 4px;
  color: var(--muted);
}
</style>
