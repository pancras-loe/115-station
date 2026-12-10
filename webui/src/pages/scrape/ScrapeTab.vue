<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { ChevronRight, HardDrive, Info, TriangleAlert, Upload } from '@lucide/vue'
import HAlert from '@/components/hero/HAlert.vue'
import HButton from '@/components/hero/HButton.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HSelect from '@/components/hero/HSelect.vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import { libraryApi } from '@/api'
import type { MediaLib } from '@/api/library'
import { useFullSetting } from '@/pages/strm/fullSetting'
import SaveBar from './SaveBar.vue'
import { useScrapeConfig } from './scrapeConfig'
import { useScrapeProvider } from '@/composables/scrapeProvider'
import { toastError, useFeedback } from '@/composables/useFeedback'

/**
 * 影视刮削配置。2026-10-04 从「自动整理」里拎出来成了独立页面的第一个页签；
 * 「轨道探测」管的是 Emby 提前探测、不是刮削，挪去了「媒体信息」页签。
 * 自动整理那边留一个只读概览（organize/ScrapeSummary.vue），要改跳到这里。
 */
const media = useFullSetting()
// 上传开关在每个库上（库弹窗「上传到 115」），这里只报开着的是哪几个
const libs = ref<MediaLib[]>([])
const uploadLibs = computed(() => libs.value.filter((l) => l.upload).map((l) => l.name))
async function loadLibs() {
  try {
    libs.value = (await libraryApi.getMediaLibs()).libs
  } catch {
    libs.value = []
  }
}
const { cfg, saving, dirty, load, save } = useScrapeConfig()
// 刮削方式为 Emby：整页置灰（inert：点不了、Tab 也进不去），后端同样不认这些设置
const { embyScrapes } = useScrapeProvider()

const MAKE_SKIP = [
  { label: '生成', value: true },
  { label: '跳过', value: false },
]

// 批量把 Emby 里已有媒体库的元数据保存器改成只开 VICETK NFO（2026-12 需求：新建库默认只开它，
// 老库一次改过来）。只动保存器两项，其余选项原样回写；已经是目标状态的库跳过，可以安心连点
const { message } = useFeedback()
const fixingSavers = ref(false)
async function fixSavers() {
  if (fixingSavers.value) return
  fixingSavers.value = true
  try {
    const r = await libraryApi.embyLibFixMetadataSavers()
    if (r.failed.length) message.warning(r.message)
    else message.success(r.message)
  } catch (e) {
    toastError(e, '批量改元数据保存器失败')
  } finally {
    fixingSavers.value = false
  }
}

onMounted(() => {
  load()
  loadLibs()
})
</script>

<template>
  <div class="stack">
    <HAlert v-if="embyScrapes" status="accent">
      所有媒体库都设成了「不刮（交给 Emby）」，以下设置不生效：本站不写 NFO 与图片。要改，到「账号与媒体库 → 媒体库」给库选刮削。
    </HAlert>
    <div class="grid" :class="{ off: embyScrapes }" :inert="embyScrapes">
      <!-- ==== 左：刮什么 ==== -->
      <SectionCard title="刮削内容" hint="按 TMDB 生成标准 NFO 与海报，写进本地媒体库的片目目录">
        <!-- 「整理后 / 同步后自动刮削」两个开关 2026-10-15 起改成每个库在库卡片上选（LIBRARY-ROLES-PLAN.md 阶段 2），这里只说去哪改 -->
        <!-- VICETK（2026-11-28 需求）：触发时机下拉。每库「做不做」仍在库卡片上，这里管「什么时候自动触发」 -->
        <FieldRow
          label="什么时候刮"
          tip="自动刮削的触发时机：都触发 = 自动整理与增量同步进来/写出 STRM 的新片目都刮；生成Strm后 = 只刮增量同步写出新 STRM 的片目；自动整理后 = 只刮整理任务收尾时本轮入库的片目。只在对应时机的新片目上触发，手动刮削随时可用。"
        >
          <HSelect
            v-model="cfg.scrape_when"
            :options="[
              { label: '都触发', value: 'both' },
              { label: '生成Strm后', value: 'strm' },
              { label: '自动整理后', value: 'organize' },
            ]"
          />
        </FieldRow>

        <FieldRow
          label="NFO 元数据"
          tip="电影生成与视频同名的 NFO（口径与 Emby 自己刮削一致）；剧集生成 tvshow.nfo、season.nfo 与逐集同名 NFO。"
        >
          <HSegmented v-model="cfg.write_nfo" :options="MAKE_SKIP" class="seg-gen" />
        </FieldRow>

        <FieldRow label="图片海报" tip="海报、背景图、季海报与集剧照。">
          <HSegmented v-model="cfg.write_images" :options="MAKE_SKIP" class="seg-gen" />
        </FieldRow>

        <FieldRow label="覆盖模式" tip="只补缺失 = 已有的文件不动；强制覆盖 = 按 TMDB 重新生成一遍。">
          <HSegmented v-model="cfg.force" :options="[{ label: '只补缺失', value: false }, { label: '强制覆盖', value: true }]" class="seg-gen" />
        </FieldRow>

        <FieldRow
          label="占位剧照"
          tip="综艺常见同一季几十集挂同一张剧照。同一季里 3 集以上共用一张（或内容完全相同）时判为占位图，这些集不写集剧照，Emby 会改用剧的背景图。只在同一季内比较，别的季用过同一张图不算。"
          hint="同一季 3 集以上共用的剧照不写"
        >
          <HSegmented v-model="cfg.skip_shared_stills" :options="[{ label: '不写', value: true }, { label: '照写', value: false }]" class="seg-gen" />
        </FieldRow>

        <!-- VICETK：演员角色中文数据源（豆瓣 / IMDb） -->
        <FieldRow
          label="演员与角色 · 豆瓣源"
          tip="刮削时按 IMDb 编号反查豆瓣演职员表（frodo 接口），拿现成的中文角色名（如「苏见明」）回填 NFO，比 AI 翻译更准且零 Token。豆瓣有速率限制（1.5s 冷却），每部片只查一次并缓存。"
          hint="豆瓣中文角色名优先于 AI 翻译"
        >
          <HSegmented v-model="cfg.douban_cast" :options="[{ label: '启用', value: true }, { label: '关闭', value: false }]" />
        </FieldRow>
        <FieldRow
          label="NFO 兼容 Kodi"
          tip="开启 = NFO 写入导演/编剧元素（Kodi/Jellyfin 需要）。注意：Emby 的 NFO 导入器会把导演插到演职员列表最前（压掉主演顺序）；用 Emby 观影保持关闭，导演信息由「演职人员补全」单独写入 Emby。"
          hint="默认关：Emby 演职员按演员出场序"
        >
          <HSegmented v-model="cfg.omit_director_emby" :options="[{ label: '不写（Emby 推荐）', value: true }, { label: '写入（Kodi 用）', value: false }]" class="seg-gen" />
        </FieldRow>
        <FieldRow
          label="演员与角色 · IMDb 源"
          tip="IMDb 官方接口收费，这里走的是豆瓣 frodo 的 IMDb 编号反查链路（tt 编号是入参）：开 = 允许用 IMDb 编号关联演员数据。与豆瓣源独立开关，任一开都会按 IMDb 编号查。"
          hint="IMDb 编号反查（与豆瓣同链路）"
        >
          <HSegmented v-model="cfg.imdb_cast" :options="[{ label: '启用', value: true }, { label: '关闭', value: false }]" />
        </FieldRow>
      </SectionCard>

      <!-- ==== 右：写到哪、要注意什么 ==== -->
      <SectionCard title="去向与注意事项" hint="刮削结果先写本地，按需回传 115">
        <div class="facts">
          <div class="fact">
            <span class="fact-icon"><HardDrive :size="15" /></span>
            <div class="fact-body">
              <div class="fact-label">写到本地</div>
              <div class="fact-value mono" :class="{ 'is-empty': !media.model.value.local_path }">
                {{ media.model.value.local_path || '未配置' }}
              </div>
            </div>
            <RouterLink :to="{ name: 'accounts', query: { tab: 'library' } }" class="fact-link">修改<ChevronRight :size="13" /></RouterLink>
          </div>
          <div class="fact">
            <span class="fact-icon"><Upload :size="15" /></span>
            <div class="fact-body">
              <div class="fact-label">上传到 115</div>
              <div class="fact-value" :class="{ 'is-on': uploadLibs.length }">
                {{ uploadLibs.length ? `回传：${uploadLibs.join('、')}` : '都不上传（默认）' }}
              </div>
            </div>
            <RouterLink :to="{ name: 'accounts', query: { tab: 'library' } }" class="fact-link">按库设置<ChevronRight :size="13" /></RouterLink>
          </div>
        </div>

        <p class="note">
          <Info :size="14" />
          <span>
            手动刮削在「<RouterLink :to="{ name: 'local' }">海报墙</RouterLink>」页勾选片目后点「刮削」，只处理已入库的片目；弹窗里的选项默认取左边这几项，可以只为那一次改。
            未识别、整理失败的文件还在网盘里、本地没有 STRM，要先到「<RouterLink :to="{ name: 'tasks', query: { tab: 'records', status: 'problem' } }">整理记录</RouterLink>」重新整理，入库时会自动刮削。
          </span>
        </p>

        <!-- Emby 默认开着联网刮削：不关的话它照样去 TMDB 拉一遍、下一遍图，本站写的 NFO / 海报会被它的结果盖掉，流量白花。
             一次性设置，默认折起；标题用警告色，免得被当成可有可无的说明 -->
        <details class="emby">
          <summary>
            <TriangleAlert :size="14" />
            用本站刮削时，Emby 媒体库要这样设
            <ChevronRight :size="14" class="emby-chev" />
          </summary>
          <div class="emby-body">
            <p>这是<b>可选优化</b>，不是必须——按你的使用习惯取舍：</p>
            <table class="emby-tradeoff">
              <tr><th></th><th>下载器保持开启（Emby 默认）</th><th>关掉 TMDB 下载器</th></tr>
              <tr>
                <td>好处</td>
                <td>手动更换海报/背景/Logo 有图可取；「重新识别」能取到新信息；Emby 正常工作</td>
                <td>零重复请求：本站写什么 Emby 读什么，不联网重刮</td>
              </tr>
              <tr>
                <td>代价</td>
                <td>本站自动刮削后 Emby 刷新会再联网拉一遍（TMDB 请求 + 流量）；个别字段可能被 Emby 的结果覆盖</td>
                <td><b>手动换图没有来源、重新识别取不到新信息</b>（只能读本站 NFO）</td>
              </tr>
            </table>
            <p>折中方案（多数人适用）：下载器保持开启，元数据读取器只勾 <b>Nfo</b>、元数据存储方式选 <b>Nfo</b>——
              Emby 优先读本站 NFO，只在缺什么时才联网补。想要零联网再考虑全关下载器。</p>
            <p>
              <b>切回 Emby 自己刮削</b>：页面顶部「刮削方式」选「Emby 刮削」，下载器保持开启即可。
              本站已写好的 NFO 与海报不会浪费：Nfo 读取器勾选时 Emby 先读现成的，只联网补缺。
              想让 Emby 完全按自己的重刮，对媒体库「刷新元数据」并选「替换所有元数据 / 图像」。
            </p>
          </div>
        </details>
      </SectionCard>
    </div>

    <!-- 元数据保存器（2026-12 需求）：新建库默认只开 VICETK NFO（后端 buildEmbyLibOptionsEx 定的），
         已经建好的库用这个按钮一次改过来。放在 grid 外面：不管刮削方式选哪种都点得到 -->
    <div class="saver-fix">
      <div class="saver-fix-body">
        <div class="saver-fix-title">Emby 元数据保存器</div>
        <p class="saver-fix-tip">
          新建媒体库默认只勾 <b>VICETK NFO</b>（本站插件的写入器），不再勾 Emby 自带的 <b>Nfo</b>——后者按 Emby 自己的口径把本站写好的 NFO 整份重写。
          已经建好的库点右边按钮一次改过来：只动保存器这两项，其它选项原样保留；已经是目标状态的库会跳过。
        </p>
      </div>
      <HButton size="sm" variant="secondary" :loading="fixingSavers" @click="fixSavers">批量改成只开 VICETK NFO</HButton>
    </div>

    <SaveBar
      v-if="!embyScrapes"
      :dirty="dirty"
      :saving="saving"
      note="进度见顶栏任务队列；逐个文件的去向见实时日志（搜「[影视刮削]」）"
      @save="save(media.model.value.local_path)"
    />
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.grid.off {
  opacity: 0.5;
  filter: grayscale(0.6);
}
.grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
  align-items: start;
}

/* ---- 去向：两行事实 ---- */
.facts {
  display: flex;
  flex-direction: column;
  border-radius: var(--r-lg);
  background: var(--surface-secondary);
}
.fact {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
}
.fact + .fact {
  border-top: 1px solid var(--separator);
}
.fact-icon {
  width: 30px;
  height: 30px;
  flex-shrink: 0;
  border-radius: 9px;
  display: grid;
  place-items: center;
  background: var(--accent-soft);
  color: var(--accent);
}
.fact-body {
  flex: 1;
  min-width: 0;
}
.fact-label {
  font-size: 12px;
  color: var(--muted);
}
.fact-value {
  font-size: 13px;
  color: var(--foreground);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.fact-value.mono {
  font-family: var(--font-mono);
  font-size: 12.5px;
}
.fact-value.is-empty {
  font-family: inherit;
  color: var(--warning);
}
.fact-value.is-on {
  color: var(--success);
}
.fact-link {
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
  font-size: 12.5px;
  color: var(--muted);
  text-decoration: none;
}
.fact-link:hover {
  color: var(--accent);
}
.lib-link {
  font-size: 13px;
  color: var(--accent);
  text-decoration: none;
}

/* ---- 元数据保存器：一句话说明 + 一个批量按钮 ---- */
.saver-fix {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  padding: 12px 14px;
  border-radius: var(--r-lg);
  background: var(--surface-secondary);
}
.saver-fix-body {
  flex: 1;
  min-width: 220px;
}
.saver-fix-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--foreground);
}
.saver-fix-tip {
  margin: 4px 0 0;
  font-size: 12.5px;
  line-height: 1.7;
  color: var(--muted);
}

.note {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin: 14px 0 0;
  font-size: 12.5px;
  line-height: 1.7;
  color: var(--muted);
}
.note :deep(svg) {
  flex-shrink: 0;
  margin-top: 4px;
}
.note a,
.emby a {
  color: var(--accent);
  text-decoration: none;
}
.note a:hover {
  text-decoration: underline;
}

/* ---- Emby 设置步骤（默认折起） ---- */
.emby {
  margin-top: 14px;
  border-radius: var(--r-lg);
  box-shadow: inset 0 0 0 1px color-mix(in oklab, var(--warning) 40%, transparent);
  background: color-mix(in oklab, var(--warning) 6%, transparent);
}
.emby summary {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 10px 12px;
  list-style: none;
  cursor: pointer;
  font-size: 13px;
  font-weight: 500;
  color: var(--warning-soft-foreground);
}
.emby summary::-webkit-details-marker {
  display: none;
}
.emby-chev {
  margin-left: auto;
  transition: transform 150ms ease;
}
.emby[open] .emby-chev {
  transform: rotate(90deg);
}
.emby-body {
  padding: 0 14px 12px;
  font-size: 12.5px;
  line-height: 1.75;
  color: var(--foreground);
}
.emby-body p {
  margin: 6px 0;
}
.emby-body ol {
  margin: 4px 0;
  padding-left: 20px;
}

@media (max-width: 1280px) {
  .grid {
    grid-template-columns: 1fr;
  }
}

/* VICETK：刮削内容里的「生成/跳过」选中态 —— 选中为 #F7893D 背景 + 黑字 */
:deep(.seg-gen .h-seg-item[data-selected]) {
  background: #f7893d;
  color: #000;
  border-color: #f7893d;
}
:deep(.seg-gen .h-seg-item[data-selected]:hover) {
  background: #f7893d;
  color: #000;
}
.emby-tradeoff {
      width: 100%;
      border-collapse: collapse;
      margin: 8px 0;
      font-size: 12.5px;
    }
    .emby-tradeoff th,
    .emby-tradeoff td {
      border: 1px solid var(--border, #ddd);
      padding: 6px 10px;
      text-align: left;
      vertical-align: top;
    }
    .emby-tradeoff th:first-child {
      width: 3.5em;
      white-space: nowrap;
    }
  </style>
