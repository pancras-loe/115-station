<script setup lang="ts">
import { ref } from 'vue'
import CoverGenModal from '@/components/plugins/CoverGenModal.vue'
import { pluginsApi } from '@/api'
import { toastError } from '@/composables/useFeedback'

/**
 * 媒体库海报独立页（侧边栏「影视刮削」下方）。
 * 内容即原插件弹窗的配置页；「立即生成」从插件卡片挪到页头。
 */
const modal = ref<InstanceType<typeof CoverGenModal> | null>(null)
const running = ref(false)
async function run() {
  running.value = true
  try {
    const d = await pluginsApi.runCoverGen()
    if (d.warnings?.length) {
      toastError(new Error(d.message || '封面已生成，部分项目未完成'))
    }
    await modal.value?.loadCovers()
  } catch (e) {
    toastError(e, '生成失败')
  } finally {
    running.value = false
  }
}
</script>

<template>
  <CoverGenModal ref="modal" :running="running" @run="run" />
</template>
