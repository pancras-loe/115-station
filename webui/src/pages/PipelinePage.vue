<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { pluginsApi } from '@/api'
import { toastError, useFeedback } from '@/composables/useFeedback'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import { RouterLink } from 'vue-router'

/**
 * 同步媒体库一条龙（VICETK）。
 * 参照 ETK 的同步媒体库思路，把各自独立调度的环节串成一条流水线：
 * 自动整理（可跳过）→ strm → 刮削（NFO/海报/头像）→ 演职补全（翻译）→
 * 复查 → 通知 Emby 入库 → Emby 库级刷新 → 媒体库海报 → 海报墙刷新。
 */
const message = useFeedback().message
const cfg = ref<{ enabled: boolean; cron: string }>({ enabled: false, cron: '0 4 * * *' })
const saving = ref(false)
const running = ref(false)

onMounted(async () => {
  try {
    const d = await pluginsApi.pipelineConfig()
    const c = d.data ?? {}
    cfg.value = {
      enabled: !!c.enabled,
      cron: (c.cron ?? '').trim() || '0 4 * * *',
    }
  } catch {
    /* 未配置过用默认 */
  }
})

async function save() {
  saving.value = true
  try {
    await pluginsApi.savePipelineConfig({ ...cfg.value, cron: cfg.value.cron.trim() })
    message.success('配置已保存')
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    saving.value = false
  }
}

async function run() {
  running.value = true
  try {
    // 一条龙入队后由任务队列后台执行（此前这里只弹了提示、根本没发请求）
    await pluginsApi.runPipeline()
    message.success('同步媒体库已开始（任务中心看各阶段进度）')
  } catch (e) {
    toastError(e, '触发失败')
  } finally {
    running.value = false
  }
}
</script>

<template>
  <div class="pipe-page">
    <header class="pipe-head">
      <div>
        <h2 class="pipe-title">同步媒体库</h2>
        <p class="pipe-desc">
          一条龙：自动整理（关闭则跳过）→ strm 增量 → 刮削（NFO / 海报 / 演员头像）→
          演职人员翻译补全 → 复查 strm 有效性与刮削成果 → 通知 Emby 入库 →
          Emby 媒体库刷新 → 生成媒体库海报 → 海报墙更新。
        </p>
      </div>
      <div class="pipe-actions">
        <HButton variant="primary" :loading="running" @click="run">立即同步</HButton>
        <HButton variant="tertiary" :disabled="saving" @click="save">保存</HButton>
      </div>
    </header>

    <SectionCard title="定时同步" hint="到点自动跑一条完整流程；各环节的开关（整理定时、刮削时机、演职补全）在各自页面配置">
      <FieldRow
        label="定时一条龙"
        tip="开着后按 cron 到点自动执行整条流程。整理环节是否参与取决于「自动整理」页的定时配置：整理定时为空 = 整理功能禁用，流水线自动跳过整理、直接从 strm 同步开始。"
      >
        <HSwitch v-model="cfg.enabled" aria-label="定时一条龙" />
      </FieldRow>
      <FieldRow label="cron 表达式" tip="标准 5 字段（分 时 日 月 周），如 0 4 * * * = 每天凌晨 4 点">
        <HInput v-model="cfg.cron" placeholder="0 4 * * *" class="cron-input" />
      </FieldRow>
    </SectionCard>

    <SectionCard title="流程说明" hint="各阶段复用既有功能，一条龙只做编排">
      <ol class="pipe-stages">
        <li><b>① 自动整理</b>：识别 → 搬移 → 写 strm。自动整理定时未配置（禁用）时自动跳过。</li>
        <li><b>② strm 增量</b>：补 115 端外部变更（手机上传 / 离线下载 / 网页端删改）。</li>
        <li><b>③ 影视刮削</b>：TMDB 元数据 → NFO、海报、演员头像（上传网盘按各库开关）。</li>
        <li><b>④ 演职补全</b>：演员中文名 / 简介翻译 + 头像（即 ETK 的翻译环节）。</li>
        <li><b>⑤ 复查</b>：全量 strm 有效性检查 + 刮削成果核对（失效检测开着时）。</li>
        <li><b>⑥ 通知 Emby 入库</b>：新增路径的条目级定向刷新。</li>
        <li><b>⑦ 同步 Emby 媒体库</b>：库级 Refresh（Recursive 重扫文件结构）。</li>
        <li><b>⑧ 生成媒体库海报</b>：媒体库封面生成并推送（<RouterLink :to="{ name: 'media-poster' }">媒体库海报</RouterLink>页配置样式）。</li>
        <li><b>⑨ 海报墙更新</b>：台账缓存刷新，<RouterLink :to="{ name: 'local' }">海报墙</RouterLink>立即看到最新状态。</li>
      </ol>
    </SectionCard>
  </div>
</template>

<style scoped>
.pipe-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
  max-width: 860px;
}
.pipe-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 16px;
}
.pipe-title {
  margin: 0;
  font-size: 20px;
}
.pipe-desc {
  margin: 6px 0 0;
  font-size: 13px;
  color: var(--c-text-3);
  max-width: 560px;
  line-height: 1.6;
}
.pipe-actions {
  display: flex;
  gap: 8px;
  flex: none;
}
.cron-input {
  width: 180px;
}
.pipe-stages {
  margin: 0;
  padding-left: 20px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 13px;
  color: var(--c-text-2);
  line-height: 1.6;
}
.pipe-stages b {
  color: var(--c-text-1);
}
@media (max-width: 720px) {
  .pipe-head {
    flex-direction: column;
  }
}
</style>
