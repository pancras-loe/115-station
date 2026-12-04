<script setup lang="ts">
/**
 * VICETK: 部署 Compose 生成弹窗（2026-12-05）
 * 按当前媒体库配置生成 docker-compose.vicetk.yml——每个库一段挂载映射：
 *   strm/本地库：宿主机路径 ↔ /media/<Local>
 *   dual 双库：挂载根 ↔ /mnt/cloudnas/<Local>（ro，探测源）
 * 只生成文本展示/复制/下载，不直接写宿主机文件（部署由用户手动执行）。
 */
import { computed, ref, watch } from 'vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import HModal from '@/components/hero/HModal.vue'
import HButton from '@/components/hero/HButton.vue'
import HAlert from '@/components/hero/HAlert.vue'
import CopyBox from '@/components/ui/CopyBox.vue'
import { libraryApi } from '@/api'
import type { DeployComposeResult } from '@/api/library'
import type { MediaLibsView } from '@/api/library'
import { toastError } from '@/composables/useFeedback'

const props = defineProps<{ view: MediaLibsView | null }>()
const show = defineModel<boolean>('show', { default: false })
const loading = ref(false)
const result = ref<DeployComposeResult | null>(null)

async function load() {
  loading.value = true
  try {
    result.value = await libraryApi.getDeployCompose()
  } catch (e) {
    toastError(e, '生成失败')
  } finally {
    loading.value = false
  }
}

watch(show, (v) => {
  if (v && !result.value) load()
})

const yamlText = computed(() => result.value?.compose_yaml ?? '')

function download() {
  if (!yamlText.value) return
  const blob = new Blob([yamlText.value], { type: 'text/yaml;charset=utf-8' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = 'docker-compose.vicetk.yml'
  a.click()
  URL.revokeObjectURL(a.href)
}
</script>

<template>
  <HModal v-model:show="show" title="生成部署 Compose（按媒体库映射路径）" width="760px">
    <div class="deploy-body">
      <HAlert v-if="result?.notice?.length" tone="warning">
        <ul class="notice-list">
          <li v-for="n in result.notice" :key="n">{{ n }}</li>
        </ul>
      </HAlert>

      <SectionCard
        title="挂载映射清单"
        hint="每库一行：strm/本地库映射到媒体根，双库模式额外挂只读挂载目录（探测源）。冒号左侧的宿主机路径按你的机器改。"
      >
        <table v-if="result?.entries?.length" class="map-table">
          <thead>
            <tr>
              <th>媒体库</th>
              <th>类型 / 模式</th>
              <th>容器内路径</th>
              <th>宿主机路径（建议）</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in result.entries" :key="e.lib_id">
              <td>{{ e.lib_name }}</td>
              <td>
                <span class="tag">{{ e.kind === 'local' ? '本地媒体库' : 'Strm 库' }}</span>
                <span v-if="e.sync_mode === 'dual'" class="tag dual" title="播放走 Strm 302，媒体信息走挂载探测">双库</span>
              </td>
              <td><code>{{ e.ctr_media }}</code><code v-if="e.ctr_mount" class="mount">{{ e.ctr_mount }} (ro)</code></td>
              <td><code class="dim">{{ e.host_media }}</code><code v-if="e.host_mount" class="dim">{{ e.host_mount }}</code></td>
            </tr>
          </tbody>
        </table>
        <p v-else-if="!loading" class="empty-tip">还没有媒体库——先添加媒体库再生成。</p>
      </SectionCard>

      <SectionCard title="docker-compose.vicetk.yml" hint="复制或下载后放到部署目录；宿主机路径核对无误再 up -d。">
        <div v-if="loading" class="loading">生成中…</div>
        <template v-else-if="yamlText">
          <div class="yaml-actions">
            <CopyBox :value="yamlText" tone="neutral" />
            <HButton size="sm" variant="secondary" @click="download">下载 .yml</HButton>
          </div>
          <pre class="yaml">{{ yamlText }}</pre>
        </template>
      </SectionCard>
    </div>
  </HModal>
</template>

<style scoped>
.deploy-body {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.notice-list {
  margin: 0;
  padding-left: 18px;
  font-size: 12.5px;
  line-height: 1.7;
}
.map-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 12.5px;
}
.map-table th,
.map-table td {
  text-align: left;
  padding: 6px 8px;
  border-bottom: 1px solid var(--bd-1, #e3e5e8);
  vertical-align: top;
}
.map-table th {
  font-weight: 600;
  color: var(--c-text-2, #5a6270);
}
.map-table code {
  font-size: 11.5px;
  word-break: break-all;
}
.map-table code.mount {
  display: block;
  margin-top: 2px;
}
.dim {
  opacity: 0.75;
}
.tag {
  display: inline-block;
  border: 1px solid var(--bd-1, #ccc);
  border-radius: 5px;
  padding: 0 6px;
  font-size: 11px;
  margin-right: 4px;
}
.tag.dual {
  border-color: var(--c-primary, #3b82f6);
  color: var(--c-primary, #3b82f6);
}
.empty-tip {
  font-size: 12.5px;
  color: var(--muted, #999);
}
.loading {
  font-size: 12.5px;
  color: var(--muted, #999);
}
.yaml-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 8px;
}
.yaml {
  max-height: 320px;
  overflow: auto;
  background: var(--bg-2, #f6f7f8);
  border: 1px solid var(--bd-1, #e3e5e8);
  border-radius: 8px;
  padding: 10px 12px;
  font-size: 11.5px;
  line-height: 1.55;
  white-space: pre;
}
</style>
