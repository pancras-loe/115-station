import { http } from './client'
import type { QueuedReply } from './tasks'
import type { LibScrape } from './organize'
import type { FullLastScan } from './sync'

/**
 * 移出配置的媒体库的本地残留（后端 libleft.go）：台账第一段既不是配置中的库名、也不是分类目录。
 * 清理只删本地 STRM / 附属与台账行，网盘不动；入任务队列执行
 */
export interface LibLeftover {
  name: string
  files: number
  videos: number
  /** 本地目录还在 */
  local: boolean
}

export const getLeftovers = () => http.get<{ data: LibLeftover[]; error?: string }>('/library/leftovers')
export const cleanLeftover = (name: string) => http.post<QueuedReply>('/library/leftovers/clean', { name })

// ---- 媒体库卡片（后端 libraries.go / librariessave.go） ----

/** 一条分类规则（只读显示；改去二级分类） */
export interface RuleLibRef {
  media_type: 'movie' | 'tv'
  name: string
  /** 认不出的库时带上 YAML 里写的原值 */
  library?: string
}

/** 绑定到这个库的转存子目录 */
export interface LibInbox {
  cid: string
  name: string
  lib: string
  lib_name?: string
  problem?: string
}

/** 这个库在 Emby 里有没有被覆盖 */
export interface LibEmbyState {
  covered: boolean
  partial: boolean
  /** 按分类建 Emby 库时还没进 Emby 的分类目录（能换算时是 Emby 路径） */
  missing?: string[]
  /** 路径映射的本地一侧不包含这个库 */
  unmapped: boolean
  /** 应在 Emby 里添加的路径 */
  suggest?: string
}

export interface LibraryView {
  cid: string
  /** 本地目录名（STRM 第一层，规则 library 认的就是它）；没定过时是 115 目录名；认不出为空 */
  name: string
  path: string
  local: string
  /** 115 上现在的目录名；和 name 不同时界面提示一句（115 上改过名不影响本地） */
  pan_name: string
  /** 台账里已经有这个库的内容：本地目录名不能再改 */
  local_locked: boolean
  /** 附加账号的库（后端 acctlibs.go）：账号 id（主号 0）、账号名；cid 是 a{账号}:{cid}，raw_cid 是它在那个账号里的目录 id */
  account: number
  account_name?: string
  raw_cid?: string
  /** 上一次全量里这个库的结果（后端 libsyncstat.go）；没同步过没有这个字段 */
  last_sync?: LibSyncStat
  /** 「默认放这里」的库：二级分类里没写 library 的规则落进它（阶段 3 起不一定是首个库） */
  default: boolean
  /** 首个媒体库（full.cid）：115 目录在「媒体库位置」里改、不能移除 */
  first: boolean
  /** 谁来整理：organize 本站整理 / self 我自己整理（后端 libopts.go） */
  mode: LibMode
  /** 自己整理的库：片目在库下第几层（1–3） */
  depth: number
  /** 刮不刮：auto 自动刮新片 / manual 只手动刮 / off 不刮（交给 Emby） */
  scrape: LibScrape
  rules: RuleLibRef[]
  inboxes: LibInbox[]
  emby?: LibEmbyState
}

/** 一个库上一次全量的结果 */
export interface LibSyncStat {
  /** 结束时间（unix 秒） */
  at: number
  ok: boolean
  error?: string
  /** fast / normal */
  mode?: string
  seconds: number
  videos: number
  created: number
  failed: number
  assets: number
  orphans: number
  complete: boolean
  /** 上一次完整扫描用的后缀，后续失败时仍保留 */
  last_scan?: FullLastScan
}

export type LibMode = 'organize' | 'self'

/** 一个库让本站做什么；不在 opts 里的库按本站整理 */
export interface LibOpt {
  mode: LibMode
  depth?: number
  scrape?: LibScrape
}

export interface LibRenameFix {
  from: string
  to: string
  lib: string
}

export interface LibrariesView {
  libs: LibraryView[]
  orphan_rules: RuleLibRef[]
  rename_fixes: LibRenameFix[]
  /** 各库名字都认得出；认不全时不报「认不出的库」 */
  names_known: boolean
  staging_root: string
  local_root: string
  emby_configured: boolean
  emby_error?: string
}

/** 一个转存入口：cid 是已有子目录；cid 为空 = 按 name 在转存目录下新建（同名已存在就复用） */
export interface LibInboxReq {
  cid?: string
  name: string
  lib: string
  /** 同名子目录已存在且不空时，用户确认过 */
  confirm?: boolean
}

export interface LibSaveReq {
  extra_libs: { cid: string; path: string }[]
  inboxes: LibInboxReq[]
  /** 这次移除的库里要同时清本地的（库 cid） */
  clean_local?: string[]
  /** 每个库的整理方式（库 cid → 选项），整份替换 */
  opts: Record<string, LibOpt>
  /** 「默认放这里」的库 cid；空 = 交给后端挑第一个本站整理的库 */
  fallback?: string
  /** 要设的本地目录名（库 cid → 名字），只带用户改过的；新库不带就用 115 目录名 */
  locals?: Record<string, string>
  /** 附加账号的库，整份替换；不带 = 沿用 */
  acct_libs?: { account: number; cid: string; path: string; local: string }[]
}

/** 409：转存目录里已有同名子目录、里面有东西，要用户确认 */
export interface LibInboxConfirm {
  name: string
  lib: string
  items: number
}

export const getLibraries = () => http.get<LibrariesView>('/libraries')

/** 自己整理的库按某个层级认出来的片目（后端 libpreview.go，只读台账） */
export interface LibPreviewTitle {
  key: string
  title: string
  media_type: 'movie' | 'tv'
  videos: number
  /** 看着不像一部片的原因 */
  odd?: string
}
export interface LibPreview {
  lib: string
  depth: number
  total: number
  titles: LibPreviewTitle[]
  odd: number
  /** 比片目层还浅、不属于任何片目的视频数 */
  loose: number
}
/** name：新加、还没保存的库按它查台账 */
export const previewLibrary = (cid: string, depth: number, name?: string) =>
  http.get<LibPreview>('/libraries/preview', { params: { cid, depth, name } })
export const saveLibraries = (req: LibSaveReq) =>
  http.put<{ message: string; jobs?: number[]; subs_moved: number; data: LibrariesView }>('/libraries', req)
/** 库在 115 上改了名：把分类规则里写的旧名换成新名（新名由后端认，只传旧名） */
export const fixRename = (from: string) =>
  http.post<{ message: string; data: LibrariesView }>('/libraries/fix-rename', { from })

// ---- 媒体库页面（V2：一个库一条，后端 libapiv2.go / catschemeapi.go） ----

/** 一张库卡片 */
export interface MediaLib {
  kind?: 'local' | 'strm'
  id: number
  name: string
  account: number
  account_name: string
  cid: string
  path: string
  /** 媒体根下的相对路径 */
  local: string
  /** 媒体根 + 本地目录 */
  local_abs: string
  local_paths?: string
  local_pending?: string
  local_unrecognized?: string
  monitor_extensions?: string
  unrecognized_cid?: string
  unrecognized_path?: string
  staging_cid: string
  staging_path: string
  /** 0 = 不分类 */
  scheme_id: number
  scheme_name: string
  /** 只同步、不分类的库：片目在第几层 */
  depth: number
  scrape: LibScrape
  /** 本地新产生的 NFO / 图片回传这个库的 115 目录（监控上传，每库一个开关） */
  upload: boolean
  /** 探测模式：strm302 = 传统 302（探测走网盘直链）；dual = 网盘+挂载双源（探测走挂载 ffprobe） */
  sync_mode: string
  /** dual 模式挂载根（绝对路径） */
  mount_root: string
  /** dual 且挂载可读 */
  mount_ok: boolean
  /** 台账里已经有这个库的内容：本地目录不能再改 */
  local_locked: boolean
  last_sync?: LibSyncStat
  problem?: string
  /** 设了转存文件夹：本站往里整理 */
  organize: boolean
  emby?: LibEmbyState
}

export interface SchemeView {
  id: number
  name: string
  used_by: string[]
  movie: number
  tv: number
}

export interface AcctOption {
  id: number
  name: string
  main: boolean
}

export interface MediaLibsView {
  media_root: string
  libs: MediaLib[]
  schemes: SchemeView[]
  accounts: AcctOption[]
  notice: string[]
  emby_configured: boolean
  emby_error?: string
  root_problem?: string
}

/** 新建 / 修改一个库 */
export interface MediaLibReq {
  name: string
  account: number
  cid: string
  path: string
  local: string
  local_paths?: string
  local_pending?: string
  local_unrecognized?: string
  monitor_extensions?: string
  unrecognized_cid?: string
  unrecognized_path?: string
  staging_cid: string
  staging_path: string
  scheme_id: number
  depth: number
  scrape: LibScrape
  /** 不带 = 不改 */
  upload?: boolean
  /** 不带 = 不改 */
  sync_mode?: string
  /** 不带 = 不改 */
  mount_root?: string
}

export const getMediaLibs = () => http.get<MediaLibsView>('/media-libs')
export const createMediaLib = (req: MediaLibReq) => http.post<MediaLibsView>('/media-libs', req)
/** 一次建几个库：只给 staging_path 的转存文件夹由后端按路径找、没有就建；全成或全不成 */
export const createMediaLibsBatch = (libs: MediaLibReq[]) => http.post<MediaLibsView>('/media-libs/batch', { libs })
export const updateMediaLib = (id: number, req: MediaLibReq) => http.put<MediaLibsView>(`/media-libs/${id}`, req)
export const deleteMediaLib = (id: number) => http.del<MediaLibsView>(`/media-libs/${id}`)
export const dismissMediaLibNotice = () => http.post<{ ok: boolean }>('/media-libs/notice/dismiss', {})

/** 二级分类简单模式的一条分类（后端 catsimple.go；条件值是原样的逗号串） */
export interface CatSimpleRule {
  name: string
  genre_ids: string
  origin_country: string
  original_language: string
  production_countries: string
  release_year: string
  custom_regex: string
  ext: string
  /** 片名关键词（子串，含别名 / 译名） */
  keywords: string
  /** TMDB 标签（子串） */
  include_keywords: string
  /** 命中时在分类下加「X系列」子目录 */
  series_keywords: string
  series_actors: string
  series_directors: string
}
export interface CatSimpleForm {
  movie: CatSimpleRule[]
  tv: CatSimpleRule[]
  /** 「其余都放这里」：固定在每个媒体类型最后 */
  fallback: { movie: string; tv: string }
}
export interface SchemeDetail {
  id: number
  name: string
  yaml: string
  /** 简单模式的表单；认不回来时为 null，原因在 simple_why */
  simple: CatSimpleForm | null
  simple_why: string[]
  /** 存着的 YAML 里有注释（简单模式保存会去掉） */
  comments: boolean
  /** 还没有任何分类规则 */
  empty: boolean
}
/** 删掉 / 改了名的分类，原来那个目录里已经有片（保存时 409 带回来） */
export interface CatDirChange {
  media_type: 'movie' | 'tv'
  name: string
  titles: number
}
export interface CatTryResult {
  dest: string
  /** 命中第几条（0 起），-1 = 进了「其余都放这里」 */
  index: number
  skips: { index: number; name: string; reason: string }[]
}
export interface CatTryMedia {
  title: string
  year: string
  media_type: 'movie' | 'tv'
  genre_ids: number[]
  original_language: string
  origin_country: string[] | null
  production_countries: string[] | null
  /** 别名 / 译名（keywords 也看它们） */
  names?: string[] | null
  /** TMDB 标签（include_keywords） */
  keywords?: string[] | null
  /** 前 6 位演员 / 导演（series_actors / series_directors） */
  cast?: string[] | null
  directors?: string[] | null
}

export const getScheme = (id: number) => http.get<SchemeDetail>(`/category/schemes/${id}`)
/** 纯计算：给 simple 返回生成的 YAML；带 tmdb_id 时按这份（未保存的）规则算这部片进哪个目录 */
export const previewScheme = (body: { simple?: CatSimpleForm; yaml?: string; tmdb_id?: number; media_type?: string }) =>
  http.post<{ yaml?: string; try?: CatTryResult; media?: CatTryMedia }>('/category/schemes/preview', body)
export const createScheme = (name: string, copyFrom: number) =>
  http.post<{ id: number; schemes: SchemeView[] }>('/category/schemes', { name, copy_from: copyFrom })
export const updateScheme = (
  id: number,
  body: { name?: string; yaml?: string; simple?: CatSimpleForm; confirm_cat_change?: boolean },
) =>
  http.put<{ message: string; schemes: SchemeView[]; moved_fallback?: boolean; yaml?: string; cat_move?: number }>(
    `/category/schemes/${id}`,
    body,
  )
export const deleteScheme = (id: number) => http.del<{ schemes: SchemeView[] }>(`/category/schemes/${id}`)

// ---- 改过分类方案之后，网盘上还在旧分类目录里的片目按新方案搬（后端 catmove.go） ----

export interface CatMoveGroup {
  lib_name: string
  media_type: 'movie' | 'tv'
  old_cat: string
  titles: number
}

export interface CatMoveItem {
  key: string
  lib_id: number
  lib_name: string
  tmdb_id: number
  media_type: 'movie' | 'tv'
  title: string
  year: string
  old_cat: string
  title_dir: string
  videos: number
  new_cat?: string
  move: boolean
  reason?: string
}

/** 只读整理记录与台账，零 115 / TMDB 请求；scheme 不传 = 所有库 */
export const catMoveStatus = (scheme?: number) =>
  http.get<{ count: number; groups: CatMoveGroup[] }>('/category/move/status', { params: { scheme_id: scheme } })
/** 每部一次 TMDB 详情，不碰 115 */
export const catMovePreview = (scheme?: number) =>
  http.post<{ items: CatMoveItem[]; moves: number }>('/category/move/preview', { scheme_id: scheme || 0 }, { timeoutMs: 300_000 })
export const catMoveApply = (body: { scheme_id?: number; keys?: string[] }) => http.post<QueuedReply>('/category/move', body)

// ---- 在 Emby 里批量建媒体库（后端 embylibcreate.go） ----

export type EmbyLibType = 'movies' | 'tvshows' | 'mixed'

export interface EmbyLibPath {
  local: string
  emby: string
  lib: string
  /** new 新加 / covered 已在 Emby / conflict Emby 有库在它下面 / unmapped 路径映射换算不出 */
  state: 'new' | 'covered' | 'conflict' | 'unmapped'
  note?: string
}

export interface EmbyLibCand {
  key: string
  name: string
  type: EmbyLibType
  /** 类型来自分类规则，不能改 */
  type_fixed: boolean
  /** off = 交给 Emby 刮；station = 本站刮 */
  scrape: 'off' | 'station'
  libs: string[]
  paths: EmbyLibPath[]
  /** create 新建 / add 给 Emby 里同名的库加路径 / skip 不动 */
  action: 'create' | 'add' | 'skip' | 'repair'
  target?: string
  why?: string
  note?: string
}

export interface EmbyLibOverride {
  key: string
  name?: string
  type?: EmbyLibType
}

export interface EmbyLibPlan {
  configured: boolean
  error?: string
  warnings: string[]
  cands: EmbyLibCand[]
}

export interface EmbyLibResult {
  key: string
  name: string
  action: string
  ok: boolean
  error?: string
  warns?: string[]
  paths: string[]
}

export interface EmbyLibCreateReq {
  overrides: EmbyLibOverride[]
  keys: string[]
  refresh: boolean
  realtime: boolean
  save_nfo: boolean
}

export const embyLibPlan = (overrides: EmbyLibOverride[] = []) => http.post<EmbyLibPlan>('/emby/libraries/plan', { overrides })
export const embyLibCreate = (req: EmbyLibCreateReq) =>
  // 几十个库、每个三四个请求：不用默认的 60 秒超时
  http.post<{ results: EmbyLibResult[]; ok: number; failed: number; message: string }>('/emby/libraries/create', req, { timeoutMs: 600_000 })

/** 批量改元数据保存器的结果（后端 embymetadatafix.go） */
export interface EmbySaverFixResult {
  /** 改成了几个 */
  ok: number
  failed: { name: string; error: string }[]
  /** 没动的库：已经是对的、合集之类没有保存器的、Emby 没给选项的 */
  skipped: { name: string; reason: string }[]
  message: string
}

/**
 * 把 Emby 里现有媒体库的元数据保存器统一改成只开 VICETK NFO。
 * 只动保存器两项，其余选项原样回写；已经是目标状态的库跳过，重复点也安全
 */
export const embyLibFixMetadataSavers = () =>
  http.post<EmbySaverFixResult>('/emby/libraries/fix-metadata-savers', {}, { timeoutMs: 120_000 })
