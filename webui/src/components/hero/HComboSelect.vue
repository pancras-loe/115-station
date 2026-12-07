<script setup lang="ts" generic="V extends string | number">
import { computed, ref, watch } from 'vue'
import {
  ComboboxAnchor,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxItemIndicator,
  ComboboxPortal,
  ComboboxRoot,
  ComboboxViewport,
} from 'reka-ui'
import { Check, ChevronDown } from '@lucide/vue'

/**
 * 单选组合框（下拉选择 + 手动输入双线）：
 * 点开是下拉列表，直接键入可以按文字过滤选项；
 * 输入的值不在列表里时按 creatable 规则处理——开启则建一个新值，否则仅过滤。
 * 外观复用 HeroUI 的 select 触发器样式（select__trigger / list-box-item）。
 */
export interface ComboOption<V> {
  label: string
  value: V
  hint?: string
  disabled?: boolean
}

const props = withDefaults(
  defineProps<{
    options: ComboOption<V>[]
    placeholder?: string
    disabled?: boolean
    /** 允许输入列表外的值：回车（或失焦）时用它当新值（比如手写 17 时） */
    creatable?: boolean
    ariaLabel?: string
    /** 输入框为空时显示的当前值标签（关闭态即触发器内容） */
    emptyLabel?: string
  }>(),
  { placeholder: '输入或选择…' },
)
const model = defineModel<V | null>()

const search = ref('')
const open = ref(false)

const labelOf = (v: V | null | undefined) =>
  v === null || v === undefined ? '' : (props.options.find((o) => o.value === v)?.label ?? String(v))

/** 关闭态的触发器文本：当前值标签（列表外的新值直接显示原样） */
const shown = computed(() => (search.value.trim() !== '' ? search.value : labelOf(model.value)))

const filtered = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return props.options
  return props.options.filter(
    (o) => o.label.toLowerCase().includes(q) || String(o.value).toLowerCase().includes(q),
  )
})

/** 自由输入的数能不能当值：数字型直接转；creatable 开着才收 */
function freeValue(): V | null {
  const raw = search.value.trim()
  if (raw === '') return null
  // 先在既有选项里按 label 精确对上（输入「17 分」选中它）
  const hit = props.options.find((o) => o.label === raw)
  if (hit) return hit.value
  if (!props.creatable) return null
  const n = Number(raw)
  if (Number.isFinite(n) && raw !== '') return n as V
  return raw as V
}

function pick(v: V) {
  model.value = v
  search.value = ''
}

watch(open, (o) => {
  if (o) search.value = ''
  else {
    // 关闭时输入框里还有字：能对上/建出来就当选择，否则丢弃
    const v = freeValue()
    if (v !== null) model.value = v
    search.value = ''
  }
})
</script>

<template>
  <ComboboxRoot v-model="model" :disabled="disabled" :open="open" @update:open="(o) => (open = o)">
    <ComboboxAnchor class="select select--secondary combo-anchor">
      <div class="select__trigger combo-trigger">
        <ComboboxInput
          v-model="search"
          class="combo-input"
          :placeholder="shown || placeholder"
          :aria-label="ariaLabel"
          @keydown.enter.prevent
        />
        <ComboboxContent as-child>
          <span class="combo-caret"><ChevronDown :size="16" /></span>
        </ComboboxContent>
      </div>
    </ComboboxAnchor>
    <ComboboxPortal>
      <ComboboxContent class="list-box combo-content" :side-offset="4">
        <ComboboxViewport class="combo-viewport">
          <ComboboxEmpty v-if="filtered.length === 0" class="combo-empty">
            {{ creatable ? '回车采用输入值' : '无匹配项' }}
          </ComboboxEmpty>
          <ComboboxItem
            v-for="o in filtered"
            :key="String(o.value)"
            :value="o.value"
            class="list-box-item"
            @select="pick(o.value)"
          >
            <span data-slot="label">{{ o.label }}</span>
            <span v-if="o.hint" class="combo-hint">{{ o.hint }}</span>
            <ComboboxItemIndicator class="list-box-item__indicator">
              <Check :size="14" :stroke-width="2.5" />
            </ComboboxItemIndicator>
          </ComboboxItem>
        </ComboboxViewport>
      </ComboboxContent>
    </ComboboxPortal>
  </ComboboxRoot>
</template>

<style scoped>
.combo-anchor {
  width: 100%;
}
.combo-trigger {
  width: 100%;
  gap: 6px;
  cursor: text;
}
.combo-input {
  flex: 1;
  min-width: 0;
  border: none;
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: left;
  outline: none;
}
.combo-caret {
  display: inline-flex;
  color: var(--muted);
  flex: none;
}
.combo-hint {
  color: var(--muted);
  font-size: 0.85em;
  font-variant-numeric: tabular-nums;
  margin-left: auto;
}
</style>

<style>
/* 弹层在 Portal 里，scoped 选不中 */
.combo-content {
  z-index: 60;
  max-height: 260px;
  overflow: auto;
}
.combo-empty {
  padding: 8px 12px;
  color: var(--muted);
  font-size: 13px;
}
</style>
