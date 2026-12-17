<script setup lang="ts">
/**
 * 新建 / 修改一个媒体库（MULTI-ACCOUNT-V2-PLAN.md §10.1）：
 * 名称 → 115 网盘目录（连同账号）→ 本地目录（媒体根下）→ 转存/待整理文件夹 → 分类方案 → 刮削 → 上传到 115。
 * 存一次只动这一个库，校验在后端（libapiv2.go，整组互不包含）。
 *
 * VICETK（2026-11-26）：「子目录自动建库」并入本窗口——勾上后保存时走
 * /media-libs/auto-import（一级子目录批量建库、二级目录自动成分类、本地目录留空
 * 跟随网盘目录名），原「从网盘目录自动建库」独立弹窗移除（功能重复）。
 */
import { computed, ref, watch } from 'vue'
import { FolderOpen } from '@lucide/vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HModal from '@/components/hero/HModal.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HSelect from '@/components/hero/HSelect.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import Cid115Input, { type CidValue } from '@/components/Cid115Input.vue'
import DirPickerModal from '@/components/DirPickerModal.vue' // VICETK: 本地目录树选择（local 模式）
import { libraryApi } from '@/api'
import type { MediaLib, MediaLibReq, MediaLibsView } from '@/api/library'
import type { LibScrape } from '@/api/organize'
import { toastError, useFeedback } from '@/composables/useFeedback'

const props = defineProps<{ view: MediaLibsView; lib: MediaLib | null }>()
const show = defineModel<boolean>('show', { default: false })
const emit = defineEmits<{ saved: [MediaLibsView] }>()
const { message } = useFeedback()

/** VICETK: 子目录自动建库（仅新建时可用；修改老库隐藏） */

const form = ref<MediaLibReq>(blank())
const dir = ref<CidValue>({ cid: '', path: '' })
const unrecognized = ref<CidValue>({cid:'',path:''})
const unrecognizedInput=ref<InstanceType<typeof Cid115Input>|null>(null)
const staging = ref<CidValue>({ cid: '', path: '' })
const saving = ref(false)
const dirInput = ref<InstanceType<typeof Cid115Input> | null>(null)
const stagingInput = ref<InstanceType<typeof Cid115Input> | null>(null)

function blank(): MediaLibReq {
  return { name: '', account: 0, cid: '', path: '', local: '', staging_cid: '', staging_path: '', scheme_id: 0, depth: 1, scrape: 'manual', upload: false, sync_mode: 'strm302', mount_root: '' }
}

watch(show, (v) => {
  if (!v) return
  // VICETK: 弹窗打开时重置自动建库状态（仅新建态可用）
  const l = props.lib
  form.value = l
    ? {
        name: l.name,
        account: l.account,
        cid: l.cid,
        path: l.path,
        local: l.local,
        staging_cid: l.staging_cid,
        staging_path: l.staging_path,
        scheme_id: l.scheme_id,
        depth: l.depth || 1,
        scrape: l.scrape || 'manual',
        upload: !!l.upload,
        sync_mode: l.sync_mode || 'strm302',
        mount_root: l.mount_root || '',
      }
    : { ...blank(), scheme_id: props.view.schemes[0]?.id ?? 0 }
  dir.value = { cid: form.value.cid, path: form.value.path || form.value.cid }
  unrecognized.value={cid:props.lib?.unrecognized_cid??'',path:props.lib?.unrecognized_path??''}
  staging.value = { cid: form.value.staging_cid, path: form.value.staging_path || form.value.staging_cid }
})

const rootPicker=ref(false)
const rootTarget=ref<number|'pending'|'unknown'>(0)
function pickRoot(v:{path:string}){if(rootTarget.value==='pending')localPending.value=v.path;else if(rootTarget.value==='unknown')localUnknown.value=v.path;else localRoots.value[rootTarget.value]=v.path}
const localRoots=ref<string[]>([''])
const localPending=ref('')
const localUnknown=ref('')
const localExtensions=ref('.mp4 .mkv .avi .mov .iso .ts .strm .m2ts .flv .wmv')
const isLocal=computed(()=>form.value.sync_mode==='local')
watch(()=>show.value,(v)=>{if(v){localRoots.value=props.lib?.local_paths?.split('\n').filter(Boolean)||[''];localPending.value=props.lib?.local_pending||'';localUnknown.value=props.lib?.local_unrecognized||'';localExtensions.value=props.lib?.monitor_extensions||'.mp4 .mkv .avi .mov .iso .ts .strm .m2ts .flv .wmv'}})
const isNew = computed(() => !props.lib)
const localLocked = computed(() => !!props.lib?.local_locked)
const accountOpts = computed(() => props.view.accounts.map((a) => ({ label: a.main ? `${a.name}（主账号）` : a.name, value: a.id })))
/** 只有一个账号时不显示；已经是别的账号的库照常显示 */
const showAccount = computed(() => props.view.accounts.length > 1 || form.value.account !== 0)
// VICETK: 二级分类选择已从表单移除（schemeOpts 不再需要），保留 form.scheme_id 的
// 读写以兼容已有库的编辑回显——保存时沿用原值，不丢配置
const SYNC_MODE_OPTS = [
  { label: '网盘>Strm库（传统 302）', value: 'strm302' },
  { label: '网盘+挂载双库', value: 'dual' },
  { label:'本地目录',value:'local' },
]
const SCRAPE_OPTS = [
  { label: '自动刮新片', value: 'auto' },
  { label: '只手动刮', value: 'manual' },
  { label: '不刮', value: 'off' },
]
const UPLOAD_OPTS = [
  { label: '回传', value: true },
  { label: '不传（推荐）', value: false },
]

/** 选了目录、名称还空着：拿目录名当默认名称；本地目录按 VICETK 约定留空 = 跟随网盘目录名 */
watch(
  () => dir.value.path,
  (p) => {
    const base = (p || '').split('/').filter(Boolean).pop() || ''
    if (!base || /^\d+$/.test(base)) return
    if (!form.value.name.trim()) form.value.name = base
    // VICETK: 本地目录不再预填——留空即「网盘目录名直接成为本地第一层」
    // （/ESrtm/电影 → /media/电影）。想自定义才手填。
  },
)

function setAccount(v: number) {
  if (v === form.value.account) return
  form.value.account = v
  // 换了账号：目录都是那个账号里的，原来选的作废
  dir.value = { cid: '', path: '' }
  unrecognized.value={cid:'',path:''}
  staging.value = { cid: '', path: '' }
}

/** VICETK: 本地目录树选择器（DirPickerModal local 模式，与选择 115 目录同款） */
const localPickerShow = ref(false)
/** VICETK: 挂载库目录选择器（DirPickerModal local 模式；挂载根是绝对路径，原样存） */
const mountPickerShow = ref(false)
const mountPickerInitial = computed(() => (form.value.mount_root || '').trim() || '/mnt')
function onPickMountDir(v: { path: string }) {
  const p = (v.path || '').replace(/\\/g, '/').replace(/\/+$/, '')
  if (p) form.value.mount_root = p
}
const localPickerInitial = computed(() => {
  const root = (props.view.media_root || '/media').replace(/\/+$/, '')
  const l = form.value.local.trim().replace(/^\/+|\/+$/g, '')
  return l ? `${root}/${l}` : root
})
function onPickLocalDir(v: { path: string }) {
  const root = (props.view.media_root || '/media').replace(/\/+$/, '')
  let p = (v.path || '').replace(/\\/g, '/').replace(/\/+$/, '')
  // 剥掉媒体根前缀存相对路径（表单口径）；不在根下时原样存（后端 stripMediaRoot 再兜一道）
  if (p === root) {
    p = ''
  } else if (p.startsWith(root + '/')) {
    p = p.slice(root.length + 1)
  }
  form.value.local = p
}

const localPreview = computed(() => {
  const l = form.value.local.trim().replace(/\\/g, '/').replace(/^\/+|\/+$/g, '')
  return l ? `${props.view.media_root}/${l}` : ''
})

async function submit() {
 if(isLocal.value){saving.value=true;try{const req={...form.value,sync_mode:'local',kind:'local',cid:'',path:'',local:form.value.name,staging_cid:'',staging_path:'',unrecognized_cid:'',unrecognized_path:'',local_paths:localRoots.value.filter(s=>s.trim()).join('\n'),local_pending:localPending.value,local_unrecognized:localUnknown.value,monitor_extensions:localExtensions.value};const v=props.lib?await libraryApi.updateMediaLib(props.lib.id,req):await libraryApi.createMediaLib(req);emit('saved',v);show.value=false;message.success('本地媒体库已保存')}catch(e){toastError(e,'保存失败')}finally{saving.value=false};return}
  const cid = (await dirInput.value?.ensureCid()) ?? dir.value.cid
  if (!cid || cid === '0') {
    message.error('选一个具体的 115 目录（不能是网盘根）')
    return
  }
  let stagingCid = ''
  if (staging.value.path.trim()) {
    stagingCid = (await stagingInput.value?.ensureCid()) ?? staging.value.cid
    if (!stagingCid) {
      message.error('转存/待整理文件夹的路径认不出来：点「选择目录」重新选')
      return
    }
  }
  const req: MediaLibReq = {
    ...form.value,
    cid,
    path: /^\d+$/.test(dir.value.path) ? '' : dir.value.path,
    unrecognized_cid:unrecognized.value.path.trim()?((await unrecognizedInput.value?.ensureCid())??unrecognized.value.cid):'',
    unrecognized_path:unrecognized.value.path,
    staging_cid: stagingCid,
    staging_path: stagingCid && !/^\d+$/.test(staging.value.path) ? staging.value.path : '',
    depth: form.value.scheme_id ? 0 : form.value.depth,
  }
  saving.value = true
  try {
    const v = props.lib ? await libraryApi.updateMediaLib(props.lib.id, req) : await libraryApi.createMediaLib(req)
    message.success(props.lib ? '已保存' : `已添加媒体库「${req.name}」：跑一次全量同步就能把它的 STRM 生成出来`)
    emit('saved', v)
    show.value = false
  } catch (e) {
    toastError(e, '保存失败')
  } finally {
    saving.value = false
  }
}

</script>

<template>
  <HModal v-model:show="show" :title="isNew ? '添加媒体库' : `修改「${lib?.name}」`" width="640px" persistent>
    <div class="form">
      <FieldRow v-if="showAccount && !isLocal" label="网盘账号" tip="选择此媒体库所属的网盘账号；媒体库目录和转存目录均从该账号选择。">
        <HSelect
          :model-value="form.account"
          :options="accountOpts"
          :disabled="localLocked"
          aria-label="账号"
          @update:model-value="(v) => setAccount(Number(v))"
        />
      </FieldRow>

      <FieldRow label="同步模式" required tip="网盘>Strm库：传统 302，媒体信息与播放都走网盘直连。网盘+挂载双库：播放走 Strm 302 直链，媒体信息由挂载目录快速探测（需 CD2/rclone 挂载）。">
        <HSegmented v-model="form.sync_mode" :options="SYNC_MODE_OPTS.filter(o=>isNew||(lib?.sync_mode==='local'?o.value==='local':o.value!=='local'))" aria-label="同步模式" />
      </FieldRow>

      <template v-if="isLocal"><FieldRow label="媒体库名称" required><HInput v-model="form.name"/></FieldRow><FieldRow label="本地媒体目录" required tip="存放实体视频文件的本地目录；全量同步会扫描这些目录并更新媒体台账。"><div v-for="(_,i) in localRoots" :key="i" class="local-row"><HInput v-model="localRoots[i]" placeholder="服务端绝对路径"/><HButton @click="rootTarget=i;rootPicker=true">选择目录</HButton><HButton @click="localRoots.splice(i,1)">移除</HButton></div><HButton @click="localRoots.push('')">添加目录</HButton></FieldRow><FieldRow label="待整理目录"><HInput v-model="localPending"/><HButton @click="rootTarget='pending';rootPicker=true">选择目录</HButton></FieldRow><FieldRow label="未识别目录"><HInput v-model="localUnknown"/><HButton @click="rootTarget='unknown';rootPicker=true">选择目录</HButton></FieldRow><FieldRow label="刮削" tip="自动刮新片：实时检测增减；只手动刮：增量同步任务检测并刮削"><HSegmented v-model="form.scrape" :options="SCRAPE_OPTS.filter(o=>o.value!=='off')"/></FieldRow><FieldRow label="监控扩展名"><HInput v-model="localExtensions"/></FieldRow></template>
      <template v-else>
      <FieldRow
        label="115 网盘目录"
        required
        tip="同步这个目录生成 STRM；本站整理的片也放进这里。和别的库不能互相包含。全量/增量同步会自动按这个目录的层级在本地建目录与 strm。"
      >
        <Cid115Input :key="`dir-${form.account}`" ref="dirInput" v-model="dir" :account="form.account || undefined" placeholder="如 /影视/电影" />
      </FieldRow>

      <FieldRow
        v-if="form.sync_mode === 'dual'"
        label="挂载库根目录"
        required
        :hint="view.media_root && form.mount_root ? (form.mount_root.startsWith('/') ? '' : '建议绝对路径') : 'CD2/rclone 把网盘挂到本机的只读目录'"
        tip="挂载目录须与网盘媒体库为同一目录树的镜像（如 CD2 挂 /CloudNAS 后填 /CloudNAS/ESrtm）。探测读挂载内同名视频文件（.strm 基名一致）。"
      >
        <div class="local-row">
          <HInput v-model="form.mount_root" placeholder="如 /mnt/cloudnas/115open/ESrtm" :input-attrs="{ 'aria-label': '挂载库根目录' }" />
          <HButton variant="tertiary" class="pick-btn" aria-label="选择挂载目录" @click="mountPickerShow = true">
            <template #icon><FolderOpen :size="14" /></template>
            <span class="pick-label">选择目录</span>
          </HButton>
        </div>
      </FieldRow>

      <FieldRow label="名称" required tip="给人看的名字，各库不能重名。">
        <HInput v-model="form.name" placeholder="如 电影" :input-attrs="{ 'aria-label': '媒体库名称' }" />
      </FieldRow>

      <FieldRow
        label="本地 Strm 目录"
        :hint="localLocked
          ? '本地已经有同步的内容，不能再改'
          : localPreview
            ? `STRM 生成在 ${localPreview}`
            : `留空：网盘目录名直接成为本地目录（${view.media_root}/网盘目录名）`"
        tip="用于存放同步生成的 STRM 文件和目录结构，不存放实体视频。留空时按网盘目录结构在媒体根目录下生成；也可填写自定义目录。"
      >
        <div class="local-row">
          <span class="root mono">{{ view.media_root }}/</span>
          <HInput v-model="form.local" :disabled="localLocked" placeholder="留空 = 跟随网盘目录名，如 电影" :input-attrs="{ 'aria-label': '本地 Strm 目录' }" />
          <HButton v-if="!localLocked" variant="tertiary" class="pick-btn" aria-label="选择本地目录" @click="localPickerShow = true">
            <template #icon><FolderOpen :size="14" /></template>
            <span class="pick-label">选择目录</span>
          </HButton>
        </div>
      </FieldRow>

      <!-- VICETK: 本地目录树选择（与「选择 115 目录」同款 DirPickerModal，local 模式） -->
      <DirPickerModal
        v-model:show="localPickerShow"
        mode="local"
        :initial="localPickerInitial"
        @pick="onPickLocalDir"
      />

      <!-- VICETK: 挂载库目录选择（同款 local 模式；绝对路径不经媒体根剥前缀） -->
      <DirPickerModal
        v-model:show="mountPickerShow"
        mode="local"
        :initial="mountPickerInitial"
        @pick="onPickMountDir"
      />

      <FieldRow
        label="转存/待整理文件夹"
        tip="VICETK：推荐留空走全局统一待整理目录（自动整理 → 基础配置），所有资源丢一个目录自动识别分流。单独设置则只整理这个文件夹的内容。"
        :hint="staging.path ? '' : '留空：走全局统一待整理目录'"
      >
        <Cid115Input
          :key="`staging-${form.account}`"
          ref="stagingInput"
          v-model="staging"
          :account="form.account || undefined"
          placeholder="如 /转存/电影（留空 = 只同步）"
        />
      </FieldRow>

      <!-- VICETK: 二级分类移除 —— 分类由「从网盘目录自动建库」按目录结构自动生成，
           或在「自动整理 → 二级分类」里管理；这里不再手动选（需求 2026-11-25）。 -->

      <FieldRow label="未识别目录" tip="无法识别的影片或剧集移入此目录，在侧栏手动处理中指定 TMDB 条目后继续整理。请选媒体库外的独立目录。"><Cid115Input :key="`unrecognized-${form.account}`" ref="unrecognizedInput" v-model="unrecognized" :account="form.account || undefined" placeholder="选择未识别目录"/></FieldRow>
      <FieldRow label="刮削" tip="自动刮新片：整理进来、同步进来的新片都刮；只手动刮：在海报墙勾选后刮；不刮：交给 Emby。">
        <HSegmented :model-value="form.scrape" :options="SCRAPE_OPTS" size="sm" @update:model-value="(v) => (form.scrape = v as LibScrape)" />
      </FieldRow>

      <FieldRow
        label="上传到 115"
        tip="监控这个库的本地目录，本站或 Emby 新写的 NFO 与标准命名的图片（poster / fanart / seasonXX-poster 等）按相对路径传进这个库的 115 目录，用的是这个库所在账号。上传是 115 风控敏感操作，默认不传。"
        :hint="form.upload ? '每分钟扫一次本地目录，最近 24 小时新产生的文件才传' : '只写本地，不往网盘写'"
      >
        <HSegmented :model-value="form.upload" :options="UPLOAD_OPTS" size="sm" @update:model-value="(v) => (form.upload = v as boolean)" />
      </FieldRow>
      </template>
    </div>
    <DirPickerModal v-model:show="rootPicker" mode="local" :initial="typeof rootTarget==='number' ? localRoots[rootTarget] : rootTarget==='pending' ? localPending : localUnknown" @pick="pickRoot"/>
    <template #footer>
      <HButton variant="tertiary" @click="show = false">取消</HButton>
      <HButton variant="primary" :loading="saving" @click="submit">
        {{ isNew ? '添加' : '保存' }}
      </HButton>
    </template>
  </HModal>
</template>

<style scoped>
.form {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
/* VICETK: 子目录自动建库（原独立弹窗并入） */
.local-row {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 100%;
}
.local-row .root {
  flex-shrink: 0;
  color: var(--muted);
  font-family: var(--font-mono);
  font-size: 13px;
}
/* VICETK: 选择目录胶囊按钮（LocalPathInput 同款，手机上只留图标） */
.local-row .pick-btn {
  flex: none;
}
@media (max-width: 720px) {
  .local-row .pick-label {
    display: none;
  }
  .local-row .pick-btn {
    width: 40px;
    padding: 0;
  }
}
</style>
