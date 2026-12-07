<script setup lang="ts">
import HTabs from '@/components/hero/HTabs.vue'
import TmdbTab from './settings/TmdbTab.vue'
import ProxyTab from './settings/ProxyTab.vue'
import EmbyTab from './settings/EmbyTab.vue'
import UpdateTab from './settings/UpdateTab.vue'
import SecurityTab from './settings/SecurityTab.vue'
import BackupTab from './settings/BackupTab.vue'
import AiTab from './organize/AiTab.vue' // VICETK: AI 增强识别从「自动整理」移入系统配置（代理右侧）
import { useTabQuery } from '@/composables/useTabQuery'

const tab = useTabQuery('tmdb')

const TABS = [
  { value: 'tmdb', label: 'TMDB 配置' },
  { value: 'proxy', label: '代理配置' },
  { value: 'ai', label: 'AI 增强识别' },
  { value: 'emby', label: 'EMBY 管理' },
  { value: 'security', label: '登录安全' },
  { value: 'backup', label: '备份恢复' },
  { value: 'update', label: '版本更新' },
]
</script>

<template>
  <div class="h-tabs-page">
    <HTabs v-model="tab" :items="TABS" />
    <TmdbTab v-if="tab === 'tmdb'" />
    <ProxyTab v-else-if="tab === 'proxy'" />
    <AiTab v-else-if="tab === 'ai'" />
    <EmbyTab v-else-if="tab === 'emby'" />
    <SecurityTab v-else-if="tab === 'security'" />
    <BackupTab v-else-if="tab === 'backup'" />
    <UpdateTab v-else-if="tab === 'update'" />
  </div>
</template>
