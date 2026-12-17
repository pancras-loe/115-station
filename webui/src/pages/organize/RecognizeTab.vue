<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { toastError } from '@/composables/useFeedback'
import HButton from '@/components/hero/HButton.vue'
import HCheckbox from '@/components/hero/HCheckbox.vue'
import HChip from '@/components/hero/HChip.vue'
import HInput from '@/components/hero/HInput.vue'
import HModal from '@/components/hero/HModal.vue'
import HNumberInput from '@/components/hero/HNumberInput.vue'
import HSelect from '@/components/hero/HSelect.vue'
import { heroTone } from '@/components/hero/tone'
import { Plus, Trash2, X } from '@lucide/vue'
import { http } from '@/api/client'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import FormActions from '@/components/ui/FormActions.vue'
import RecognizeHelp from './RecognizeHelp.vue'
import RecognizeMemoryCard from '@/components/organize/RecognizeMemoryCard.vue'
import { useSetting } from '@/composables/useSetting'
import {
  PREVIEW_SAMPLE,
  RULE_PRESETS,
  type RecognizeConfig,
  type ReplaceRule,
  normalizeRecognize,
  normalizeReleaseGroup,
  normalizeReleaseGroups,
  previewRules,
  re2Unsupported,
} from './recognize'

/** 默认值做成工厂：数组字段不能和「重置配置」写回的那份共用引用 */
function defaults(): RecognizeConfig {
  return { replace_rules: [], release_groups: [], min_size: 0 }
}

const { model, saving, save, reset } = useSetting<RecognizeConfig>('org-recognize', defaults(), {
  normalize: normalizeRecognize,
})

const MODES = [
  { label: '文本', value: 'text' },
  { label: '正则', value: 'regex' },
]

function addRule(rule?: ReplaceRule) {
  model.value.replace_rules.push(rule ? { ...rule } : { from: '', to: '', regex: false })
}
function removeRule(i: number) {
  model.value.replace_rules.splice(i, 1)
}
/** 上移/下移：规则是按顺序依次套用的，次序本身就是配置的一部分 */
function moveRule(i: number, delta: number) {
  const list = model.value.replace_rules
  const j = i + delta
  if (j < 0 || j >= list.length) return
  ;[list[i], list[j]] = [list[j], list[i]]
}

// ---- 常用规则 ----
const presetVisible = ref(false)
const picked = ref<string[]>([])

/** 已经在列表里的预设不再重复添加（同 from 即视为同一条） */
const existingFroms = computed(() => new Set(model.value.replace_rules.map((r) => r.from)))

function openPresets() {
  picked.value = RULE_PRESETS.filter((p) => !existingFroms.value.has(p.rule.from)).map((p) => p.key)
  presetVisible.value = true
}
function applyPresets() {
  for (const p of RULE_PRESETS) {
    if (picked.value.includes(p.key) && !existingFroms.value.has(p.rule.from)) addRule(p.rule)
  }
  presetVisible.value = false
}

// ---- 效果预览 ----
const sample = ref(PREVIEW_SAMPLE)
const preview = computed(() => previewRules(sample.value, model.value.replace_rules))

/** 前端能跑、后端 RE2 跑不了的规则：整理时会被整条跳过，得当场说 */
const re2Bad = computed(() =>
  model.value.replace_rules
    .map((r, i) => ({ r, i }))
    .filter(({ r }) => r.regex && r.from && re2Unsupported(r.from))
    .map(({ i }) => i + 1),
)

const helpVisible = ref(false)
const learnedGroups = ref<string[]>([])
const editingGroup = ref('')
const editingManual = ref(false)
const groupText = ref('')
const groupSaving = ref(false)
const groupInput = ref<InstanceType<typeof HInput>>()
function editGroup(group: string, manual = false) {
  editingManual.value = manual
  editingGroup.value = group
  groupText.value = group
  void nextTick(() => { groupInput.value?.el?.focus(); groupInput.value?.el?.select() })
}
async function submitGroup() {
  const name = groupText.value.trim()
  if (!name || groupSaving.value) return
  if (!editingGroup.value) {
    const normalized = normalizeReleaseGroup(name)
    if (!model.value.release_groups.some(g => g.toLowerCase() === normalized.toLowerCase())) model.value.release_groups.push(normalized)
    groupText.value = ''
    return
  }
  groupSaving.value = true
  try {
    const old = editingGroup.value
    if (!editingManual.value) learnedGroups.value = (await http.put<{ data: string[] }>(`/organize/release-groups/${encodeURIComponent(old)}`, { name: normalizeReleaseGroup(name) })).data
    model.value.release_groups = normalizeReleaseGroups(model.value.release_groups.map(g => g.toLowerCase() === old.toLowerCase() ? name : g))
    if (editingManual.value && !(await save())) return
    editingGroup.value = ''
    groupText.value = ''
  } catch (e) { toastError(e, '修改发布组失败') }
  finally { groupSaving.value = false }
}
const loadingGroups = ref(false)
async function loadLearnedGroups() {
  loadingGroups.value = true
  try { learnedGroups.value = (await http.get<{ data: string[] }>('/organize/release-groups')).data ?? [] }
  catch (e) { toastError(e, '读取发布组记忆失败') }
  finally { loadingGroups.value = false }
}
async function removeLearnedGroup(group: string) {
  try {
    await http.del(`/organize/release-groups/${encodeURIComponent(group)}`)
    learnedGroups.value = learnedGroups.value.filter(g => g.toLowerCase() !== group.toLowerCase())
    model.value.release_groups = model.value.release_groups.filter(g => g.toLowerCase() !== group.toLowerCase())
  } catch (e) { toastError(e, '移除发布组失败') }
}
onMounted(() => { void loadLearnedGroups() })
</script>

<template>
  <SectionCard title="识别规则" hint="文件名送去识别之前的预处理与过滤">
    <template #extra>
      <HButton variant="ghost" size="sm" @click="helpVisible = true">功能介绍</HButton>
    </template>

    <FieldRow
      label="替换规则"
      tip="识别前先把文件名里的广告、水印、语种标注清掉，TMDB 才搜得中。只影响识别，不改网盘里的文件名。"
      wide
    >
      <div v-if="model.replace_rules.length" class="rules">
        <div v-for="(r, i) in model.replace_rules" :key="i" class="rule">
          <span class="idx">{{ i + 1 }}</span>
          <HSelect :model-value="r.regex ? 'regex' : 'text'" :options="MODES" class="mode" @update:model-value="(v?: string | null) => (r.regex = v === 'regex')" />
          <HInput v-model="r.from" :placeholder="r.regex ? '正则，如 【[^】]*】' : '原文本'" />
          <span class="arrow">→</span>
          <HInput v-model="r.to" placeholder="替换为（留空 = 删掉）" />
          <div class="ops">
            <HButton variant="ghost" size="sm" :disabled="i === 0" title="上移" @click="moveRule(i, -1)">
              ↑
            </HButton>
            <HButton variant="ghost" size="sm" :disabled="i === model.replace_rules.length - 1" title="下移" @click="moveRule(i, 1)">
              ↓
            </HButton>
            <HButton variant="ghost" size="sm" title="删除" @click="removeRule(i)">
              <Trash2 :size="13" />
            </HButton>
          </div>
        </div>
      </div>
      <div v-else class="empty">还没有规则。点「常用规则」挑几条现成的，或者「添加规则」自己写一条。</div>

      <div class="rule-actions">
        <HButton variant="tertiary" size="sm" dashed @click="openPresets()">常用规则</HButton>
        <HButton variant="tertiary" size="sm" dashed @click="addRule()">
          <template #icon><Plus :size="14" /></template>
          添加规则
        </HButton>
      </div>

      <div v-if="preview.invalid.length" class="warn">
        第 {{ preview.invalid.map((i) => i + 1).join('、') }} 条正则写错了，整理时会被跳过。
      </div>
      <div v-else-if="re2Bad.length" class="warn">
        第 {{ re2Bad.join('、') }} 条用了断言或反向引用，后端正则（Go RE2）不支持，整理时会被整条跳过。
      </div>
      <div class="row-note">规则从上往下依次套用，后一条作用在前一条的结果上。</div>
    </FieldRow>

    <FieldRow label="效果预览" tip="只是本地试算，不会动网盘里的任何文件。" wide>
      <HInput v-model="sample" placeholder="粘一个真实文件名试试" />
      <div class="preview">
        <div v-if="!model.replace_rules.length" class="preview-idle">没有规则，文件名原样送去识别。</div>
        <template v-else>
          <div class="preview-line">
            <HChip>结果</HChip>
            <code :class="{ changed: preview.result !== sample }">{{ preview.result || '（空）' }}</code>
          </div>
          <div v-if="!preview.hits.length" class="preview-idle">这个名字一条规则都没命中。</div>
          <ul v-else class="hits">
            <li v-for="h in preview.hits" :key="h.index">
              <span class="hit-idx">第 {{ h.index + 1 }} 条</span>
              <code>{{ h.rule.from }}</code>
              →
              <code>{{ h.rule.to || '（删掉）' }}</code>
            </li>
          </ul>
        </template>
      </div>
    </FieldRow>

    <FieldRow
      label="发布组"
      tip="默认只认「文件名末尾 -GROUP」；把组名填进来，名字里任何位置出现都算命中。用于 {resource_team} 变量和洗版规则。"
      hint="输入后回车添加；点击下方胶囊可修改，回车立即保存修改"
      wide
    >
      <HInput ref="groupInput" v-model="groupText" :disabled="groupSaving" :placeholder="editingGroup ? `正在修改 ${editingGroup}` : 'WiKi，回车添加'" @keydown.enter.prevent="submitGroup" @keydown.esc="editingGroup = ''; groupText = ''" />
      <div v-if="model.release_groups.length" class="learned-groups">
        <span class="learned-title">手动配置</span>
        <span v-for="(group, index) in model.release_groups" :key="group" class="group-pill"><button type="button" class="group-name" @click="editGroup(group, true)">{{ group }}</button><button type="button" :aria-label="`移除 ${group}`" @click="model.release_groups.splice(index, 1)"><X :size="12" /></button></span>
      </div>
      <p v-if="editingGroup" class="learned-title">正在修改 {{ editingGroup }}，回车保存；Esc 取消。</p>
      <div class="learned-groups" aria-label="自动学习的发布组">
        <span class="learned-title">自动记忆 {{ learnedGroups.length }} 个</span>
        <HButton variant="ghost" size="sm" :loading="loadingGroups" @click="loadLearnedGroups">刷新</HButton>
        <span v-if="!learnedGroups.length && !loadingGroups" class="learned-title">库内或新入库文件出现明确发布组后自动记忆</span>
        <span v-for="group in learnedGroups" :key="group" class="group-pill">
          <button type="button" class="group-name" :aria-label="`修改发布组 ${group}`" @click="editGroup(group)">{{ group }}</button>
          <button type="button" :aria-label="`移除 ${group}`" title="移除发布组记忆" @click.stop="void removeLearnedGroup(group)"><X :size="12" /></button>
        </span>
      </div>
    </FieldRow>

    <FieldRow
      label="最小视频大小"
      tip="小于这个体积的视频不识别、不入库，直接移到冗余目录。挡的是预告片、引流视频这类小文件。"
      hint="0 = 不限制；常见取值 50~200 MB"
    >
      <div class="minsize">
        <HNumberInput v-model="model.min_size" :min="0" :step="10" style="width: 160px">
          <template #suffix>MB</template>
        </HNumberInput>
        <HButton v-for="q in [0, 50, 100, 200]" :key="q" size="sm" :variant="model.min_size === q ? 'primary' : 'ghost'" @click="model.min_size = q">
          {{ q === 0 ? '不限制' : `${q}MB` }}
        </HButton>
      </div>
    </FieldRow>

    <FormActions>
      <HButton variant="primary" :loading="saving" @click="save()">保存配置</HButton>
      <HButton variant="tertiary" @click="reset">重置配置</HButton>
    </FormActions>
  </SectionCard>

  <RecognizeMemoryCard class="memory-card" />

  <HModal v-model:show="presetVisible" title="常用规则" width="660px">
    <div class="presets">
      <label v-for="p in RULE_PRESETS" :key="p.key" class="preset">
        <HCheckbox :checked="picked.includes(p.key)" :disabled="existingFroms.has(p.rule.from)" @update:checked="
            (v: boolean) => (picked = v ? [...picked, p.key] : picked.filter((k) => k !== p.key))
          " />
        <div class="preset-body">
          <div class="preset-title">
            {{ p.label }}
            <HChip :color="heroTone(p.rule.regex ? 'info' : 'default')">
              {{ p.rule.regex ? '正则' : '文本' }}
            </HChip>
            <span v-if="existingFroms.has(p.rule.from)" class="preset-added">已添加</span>
          </div>
          <div class="preset-desc">{{ p.desc }}</div>
          <code class="preset-sample">{{ p.sample }}</code>
        </div>
      </label>
    </div>
    <template #footer>
      <div class="modal-actions">
        <HButton variant="tertiary" size="sm" @click="presetVisible = false">取消</HButton>
        <HButton variant="primary" size="sm" @click="applyPresets()">添加所选</HButton>
      </div>
    </template>
  </HModal>

  <HModal v-model:show="helpVisible" title="识别规则是怎么回事" width="860px">
    <RecognizeHelp />
  </HModal>
</template>

<style scoped>
.group-pill button.group-name { color:var(--c-text-1); font:inherit; border-radius:5px; }
.learned-groups { width:100%; box-sizing:border-box; display:flex; flex-wrap:wrap; align-items:center; gap:6px; margin-top:8px; }
.learned-title { font-size:12px; color:var(--c-text-3); margin-right:3px; }
.group-pill { display:inline-flex; align-items:center; gap:5px; border-radius:999px; padding:4px 9px; background:var(--c-primary-soft); color:var(--c-text-1); font-size:12px; border:1px solid var(--c-border); }
.group-pill button { display:inline-flex; align-items:center; justify-content:center; border:0; border-radius:50%; background:transparent; color:var(--c-text-3); cursor:pointer; padding:2px; }
.group-pill button:hover { color:var(--c-danger); background:var(--c-bg-raised); }
.memory-card {
  margin-top: 16px;
}
.rules {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.rule {
  display: flex;
  align-items: center;
  gap: 6px;
}
.idx {
  width: 16px;
  flex-shrink: 0;
  font-size: 11.5px;
  color: var(--c-text-4);
  text-align: right;
}
.mode {
  width: 78px;
  flex-shrink: 0;
}
.arrow {
  flex-shrink: 0;
  color: var(--c-text-4);
}
.ops {
  display: flex;
  flex-shrink: 0;
}
.empty {
  padding: 12px 14px;
  border: 1px dashed var(--c-border);
  border-radius: var(--radius);
  font-size: 12.5px;
  color: var(--c-text-3);
}
.rule-actions {
  display: flex;
  gap: 8px;
  margin-top: 8px;
}
.warn {
  margin-top: 8px;
  font-size: 12px;
  color: var(--c-danger);
}
.row-note {
  margin-top: 6px;
  font-size: 11.5px;
  color: var(--c-text-4);
}

/* ---- 预览 ---- */
.preview {
  margin-top: 8px;
  padding: 10px 12px;
  border: 1px solid var(--c-border);
  border-radius: var(--radius);
  background: var(--c-bg-raised);
}
.preview-idle {
  font-size: 12px;
  color: var(--c-text-4);
}
.preview-line {
  display: flex;
  align-items: baseline;
  gap: 8px;
}
.preview-line code {
  min-width: 0;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--c-text-2);
  word-break: break-all;
}
.preview-line code.changed {
  color: var(--c-primary);
}
.hits {
  margin: 8px 0 0;
  padding-left: 16px;
  font-size: 11.5px;
  line-height: 1.9;
  color: var(--c-text-3);
}
.hits code {
  font-family: var(--font-mono);
  word-break: break-all;
}
.hit-idx {
  margin-right: 6px;
  color: var(--c-text-4);
}

.minsize {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

/* ---- 常用规则弹窗 ---- */
.presets {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.preset {
  display: flex;
  gap: 10px;
  padding: 10px 12px;
  border: 1px solid var(--c-border);
  border-radius: var(--radius);
  cursor: pointer;
}
.preset-body {
  min-width: 0;
}
.preset-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--c-text-1);
}
.preset-added {
  font-size: 11px;
  color: var(--c-text-4);
}
.preset-desc {
  margin-top: 2px;
  font-size: 12px;
  color: var(--c-text-3);
}
.preset-sample {
  display: block;
  margin-top: 5px;
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--c-text-4);
  word-break: break-all;
}
.modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

@media (max-width: 720px) {
  .rule {
    flex-wrap: wrap;
  }
  .arrow {
    display: none;
  }
}
</style>
