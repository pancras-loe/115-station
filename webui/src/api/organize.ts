import { http } from './client'
import type { QueuedReply } from './tasks'

export type { QueuedReply }

/**
 * 整理 → 入任务队列立即返回。结果（含待确认条数）在任务结束时由队列带回。
 * 无请求体：整理自带落盘（STRM + 刮削 + 刷 Emby），不再有「整理后是否同步」这个开关。
 */
export const runPipeline = () => http.post<QueuedReply>('/organize/pipeline')

// ---- 二级分类 / 洗版规则（YAML） ----
export const getCategories = () => http.get<{ config?: string }>('/scrape/categories')
/** confirmLibChange：后端 409 说「有分类换了媒体库」、用户确认后再带上 */
export const saveCategories = (yaml: string, opts?: { confirmLibChange?: boolean }) =>
  http.post('/scrape/categories', { yaml, ...(opts?.confirmLibChange ? { confirm_lib_change: true } : {}) })

/** 洗版画质偏好（YAML 策略的 prefer；「简单设置」的 ②–⑤），与后端 washPrefer 一致 */
export interface WashPrefer {
  /** '' 越高越好 / '1080p' 最高 1080p（更高的当作不要） */
  max_pix: '' | '1080p'
  dv: 'prefer' | 'any' | 'avoid'
  /** '' 不看体积 */
  size: '' | 'small' | 'large'
  /** hdtv / cam / dvdrip / le720 */
  avoid: string[]
  avoid_words: string[]
  teams: string[]
}
/** 简单设置：存的时候后端生成 YAML，读的时候从 YAML 认回来（认不回来 = null，只能在专家模式里改） */
export interface WashSimpleForm {
  mode: 'replace' | 'coexist' | 'skip'
  /** coexist 时每个分辨率各留一份 */
  group: boolean
  target: 'redundant' | 'delete'
  /** 剧集单独设置 */
  split: boolean
  movie: WashPrefer
  tv: WashPrefer
}
export const getWash = () =>
  http.get<{ config?: string; default_config?: string; simple: WashSimpleForm | null; default_simple: WashSimpleForm }>(
    '/scrape/wash',
  )
export const saveWash = (yaml: string) => http.post('/scrape/wash', { yaml })
export const saveWashSimple = (form: WashSimpleForm) => http.post<{ config: string }>('/scrape/wash/simple', { form })

export interface WashLadderItem {
  name: string
  labels: string[]
  rank: number
  tie: boolean
  /** 偏好：0 最高分辨率 / 1 其余 / -1 不要；分档规则：命中第几条，-1 没命中 */
  tier: number
  avoid: string
  prefer: boolean
}
export interface WashVerdict {
  kind: 'good' | 'keep' | 'both' | 'info'
  head: string
  text: string
}
export interface WashLintItem {
  strategy: string
  level: 'warn' | 'info'
  text: string
}
export interface WashPreviewFile {
  name: string
  size_gb: number
}
/** 纯计算：草稿二选一（form 或 yaml），不读台账、不碰网盘 */
export const previewWash = (body: {
  form?: WashSimpleForm
  yaml?: string
  media_type: 'movie' | 'tv'
  old?: WashPreviewFile
  new?: WashPreviewFile
}) =>
  http.post<{ strategy: string; ladder: WashLadderItem[]; lint: WashLintItem[]; verdict: WashVerdict | null }>(
    '/scrape/wash/preview',
    body,
  )

// ---- 影视刮削 ----
export interface ScrapeConfig {
  local_root: string
  write_nfo: boolean
  write_images: boolean
  force: boolean
  auto_after_organize: boolean
  /** 增量同步新写出 STRM 后自动刮削那些片目（默认关；目录名没有 TMDB 编号时只认片名完全相等） */
  auto_after_sync: boolean
  /** 入库后让 Emby 提前探测媒体信息（默认关；每个条目一次 115 直链请求，见 embyextract.go） */
  probe_streams: boolean
  /** 同一季多集共用的剧照判为占位图，不写集剧照（默认开） */
  skip_shared_stills: boolean
  /** 阶段 2 之前的全局刮削方式（只读：现在每个库在库卡片上选，后端只拿它给没设过的库换算） */
  provider?: 'station' | 'emby'
  /** VICETK：演员角色名的豆瓣数据源（frodo 按 IMDb 编号反查，中文角色名免 AI 翻译） */
  douban_cast?: boolean
  /** VICETK：演员角色名的 IMDb 数据源（与豆瓣共用 frodo 反查链路，IMDb 编号是入参） */
  imdb_cast?: boolean
  /** VICETK：自动刮削触发时机（下拉）：both=都触发（默认）/ organize=自动整理后 / strm=生成Strm后 */
  scrape_when?: 'both' | 'organize' | 'strm'
  /** VICETK：NFO 不写导演/编剧元素（Emby 会把它们插到演职员最前压掉主演顺序；默认开） */
  omit_director_emby?: boolean
}

/** 一个库刮不刮：auto 自动刮新片 / manual 只手动刮 / off 不刮（交给 Emby）。后端 libopts.go */
export type LibScrape = 'auto' | 'manual' | 'off'

/** GET /scrape/config 带回的各库刮削方式（改在「账号与媒体库 → 媒体库」） */
export interface LibScrapeView {
  cid: string
  /** 认不出为空 */
  name: string
  scrape: LibScrape
  /** 由谁整理（organize / self）、是不是「默认放这里」 */
  mode: 'organize' | 'self'
  default: boolean
}

/** 本地媒体库对应的一个 Emby 媒体库的元数据设置 */
export interface EmbyLibCheck {
  name: string
  collection_type?: string
  meta_fetchers: string[]
  image_fetchers: string[]
  /** 读到了 Movie / Series 的下载器设置；读不到时不对下载器下结论 */
  known: boolean
  nfo_reader: boolean
  /** 用 Emby 刮削时的问题 */
  emby_issues?: string[]
  /** 用本站刮削时的问题 */
  station_issues?: string[]
  /** 这个 Emby 媒体库覆盖到的本站库各是什么刮削方式：含 off 的看 emby_issues，含 auto / manual 的看 station_issues */
  modes: LibScrape[]
}

export interface EmbyCheck {
  configured: boolean
  error?: string
  libraries?: EmbyLibCheck[]
  /** Emby 里有媒体库，但一个都对不上本地媒体库（路径映射没配对） */
  unmatched?: boolean
}

export const embyCheck = () => http.get<EmbyCheck>('/scrape/emby-check')

/** 后端回的是 { cfg, status } 两层结构，不是扁平配置 —— 摊平取会全部读成 undefined */
export const getScrapeConfig = () =>
  http.get<{ cfg?: Partial<ScrapeConfig>; status?: { running?: boolean }; libs?: LibScrapeView[] }>('/scrape/config')
export const saveScrapeConfig = (cfg: ScrapeConfig) => http.post('/scrape/config', cfg)
export const scrapeStatus = () =>
  http.get<{ running?: boolean; progress?: string }>('/scrape/status', { timeoutMs: 15_000 })

// ---- 整理记录 ----
export interface OrganizeRecordFile {
  fid: string
  name: string
  /** 重命名之前的原名（与 name 相同时后端不存） */
  orig?: string
  kind: 'video' | 'subtitle' | 'meta' | 'junk'
  pickcode?: string
  size?: number
  sha1?: string
  /** 同一集几份都保留时的后缀字母（A →「xxx#A.mkv」） */
  variant?: string
}

/** 同集多份（改名后会重名）里的一份 */
export interface DupFile {
  fid: string
  name: string
  size?: number
  /** 和同组其他几份不一样的词（粤语 / 英语）；认不出为空 */
  label?: string
  /** 命中洗版策略优先级第几条（0 最优），-1 没命中 */
  rank: number
  /** 库里已有的那份（新进来的文件改名后和它同名）：只留新的时它移冗余，都留时它不动、新的加 #B */
  in_library?: boolean
}

/** 洗版待确认里判输的一个视频 */
export interface WashAskItem {
  fid: string
  name: string
  /** 库里比下去它的那份 */
  old: string
  /** 为什么没换（「新来的不如库里的（杜比视界：没有 < 有）」） */
  why: string
}

/** 一组改名后会重名的文件 */
export interface DupGroup {
  /** 撞上的落点：库内目录 / 新文件名 */
  target: string
  /** S04E22；电影为空 */
  episode?: string
  files: DupFile[]
  /** 洗版策略分得出高下时最优那份；分不出（多半只差语言）为空 */
  recommend?: string
  reason?: string
}

/** 一组的选择：keep 只留 fid 那份 / keep_all 都留（加 #A #B）/ drop_all 都不要（移冗余） */
export interface DupAction {
  action: 'keep' | 'keep_all' | 'drop_all'
  fid?: string
}

/** 整理记录的来源链接：这批内容是从哪条离线 / 分享链接下来的 */
export interface OrganizeRecordLink {
  id: number
  kind: 'magnet' | 'ed2k' | 'http' | 'ftp' | 'share' | string
  url: string
  name: string
  /** 提交来源：web / 机器人 / 观影 / 影巢（老数据里还有已删除的 TG订阅） */
  source: string
  created_at: string
  /** 整理完要分享到哪些站（re0,dian），空 = 不分享 */
  share_out?: string
  /** 分享出去的结果，一站一条；还没处理的站没有 */
  share_outs?: ShareOutResult[]
}

/** 贴链接转存的分享发到 RE0 / 癫影的结果（后端 shareout.go） */
export interface ShareOutResult {
  site: 're0' | 'dian'
  /** done = 发成了 / skipped = 不发（原因在 message）/ failed = 失败，到时间会重试 */
  status: 'done' | 'skipped' | 'failed'
  message: string
  points: number
  attempts: number
}

/** awaiting = 开了「人工确认」后识别完停下来的条目，文件还在待整理里原地没动 */
export type OrganizeRecordStatus = 'success' | 'exists' | 'failed' | 'unrecognized' | 'awaiting'

export interface OrganizeRecord {
  id: number
  batch_id: string
  source: string
  source_fid: string
  source_kind: 'dir' | 'file'
  source_cid: string
  status: OrganizeRecordStatus
  /** 失败发生在哪一步：recognize / move / strm / scrape / confirm */
  stage: string
  message: string
  tmdb_id: number
  title: string
  year: string
  media_type: string
  poster_path: string
  category: string
  target_dir: string
  target_cid: string
  /** 落点在附加媒体库时那个库的 cid（主库为空） */
  lib_cid?: string
  /** 同上，库目录名（后端从路径缓存取，取不到时是「cid xxx」） */
  lib_name?: string
  video_count: number
  total_size: number
  strm_created: number
  scrape_state: string
  scrape_msg: string
  manual_tmdb: boolean
  /** 识别出处：ai_title（模型改写片名后搜中）/ ai_pick（模型从候选里选中），规则识别的为空 */
  recog_via?: string
  /** AI 判定的分数 0-100 与打分依据 */
  ai_score?: number
  ai_note?: string
  /** 因为 AI 判定停下来等确认（与「人工确认」开关无关） */
  hold_ai?: boolean
  /** TMDB 上同名同分、分不出是哪一部而停下（与「人工确认」开关无关）；确认之后也留着，改指定不写识别记忆 */
  hold_twin?: boolean
  /** 同一次整理里几份不同的文件改出同一个名字，停下来等用户选（与「人工确认」开关无关） */
  hold_dup?: boolean
  dup_list?: DupGroup[]
  /** 已提交的选择：fid → keep / drop / A..Z；没选过为空 */
  dup_picked?: Record<string, string>
  /** 手动提交的不如库里已有的，停下来问要不要强制洗版（「基础配置 → 洗版待确认」，与「人工确认」开关无关） */
  hold_wash?: boolean
  wash_list?: WashAskItem[]
  /** 已提交的回答：force 强制洗版 / skip 不洗版；没答过为空 */
  wash_choice?: string
  /** 暂存的指定（还没提交到任务队列）；0 = 没有 */
  pending_tmdb_id?: number
  pending_media_type?: string
  /** 暂存条目的「片名 (年份)」 */
  pending_label?: string
  redo_count: number
  /** 最近一次处理它的队列任务；0 = 不是队列里跑出来的，或早于这个字段的老记录 */
  job_id?: number
  created_at: string
  file_list: OrganizeRecordFile[]
  /** 记录里有文件还在媒体库台账里，深度删除才有东西可删（已存在 / 失败 / 未识别的没有） */
  deep_deletable?: boolean
  /** 来源链接；不是离线 / 分享提交进来的（手动丢进待整理等）没有 */
  link?: OrganizeRecordLink
}

export interface OrganizeRecordPage {
  data: OrganizeRecord[]
  total: number
  page: number
  size: number
}

/** status 传 'problem' 取「失败 + 未识别」；type 传 movie / tv；q 纯数字时也按 TMDB ID 匹配 */
export const listRecords = (params: {
  status?: string
  type?: string
  q?: string
  /** 只看某个任务涉及的记录（任务中心跳过来） */
  job_id?: number
  /** 只看落在这个片目里的记录（库内相对路径，网盘文件页跳过来） */
  target_dir?: string
  /** 只看这条来源链接认领到的记录（订阅详情跳过来） */
  link_id?: number
  page?: number
  size?: number
}) => http.get<OrganizeRecordPage>('/organize/records', { params })

/** 各状态条数：all / awaiting / problem / success / exists / failed / unrecognized */
export const recordStats = () =>
  http.get<{ data: Record<string, number> }>('/organize/records/stats', { timeoutMs: 15_000 })

/**
 * 确认入库：按识别结果（或改指定的条目）走完后半条流水线。
 * 和整理互斥，一部剧上百集时耗时按分钟计
 */
/** 确认入库 → 入任务队列立即返回。label 是选中条目的「片名 (年份)」，只用于任务标题 */
export const confirmRecord = (id: number, pick?: { tmdbId: number; mediaType: string; label?: string }) =>
  http.post<QueuedReply>(
    `/organize/records/${id}/confirm`,
    pick ? { tmdb_id: pick.tmdbId, media_type: pick.mediaType, label: pick.label } : {},
  )

/** 同集多份：提交每一组的选择 → 入任务队列（走确认入库的执行器） */
export const submitDupChoice = (id: number, actions: DupAction[]) =>
  http.post<QueuedReply>(`/organize/records/${id}/dup`, { actions })

/** 洗版待确认：force 强制洗版（库里的旧版进 115 回收站）/ skip 不洗版 → 入任务队列（走确认入库的执行器） */
export const submitWashChoice = (id: number, choice: 'force' | 'skip') =>
  http.post<QueuedReply>(`/organize/records/${id}/wash`, { choice })

/** 库内疑似同集多份（只读台账）的一组 */
export interface DupScanItem {
  /** 分类 / 标题目录（整理记录的 target_dir 口径） */
  title_rel: string
  title: string
  /** 这几份所在的目录（台账口径，含库名） */
  dir: string
  /** same_name 两份同名 / auto_renamed 被 115 自动改成 xxx(1) */
  kind: string
  files: { file_id: string; name: string; size?: number }[]
  /** 能发起严格重新整理的整理记录；没有时到网盘文件页对片目「整理」 */
  record_id?: number
}

export const dupScan = () => http.get<{ data: DupScanItem[] }>('/organize/dup-scan', { timeoutMs: 30_000 })

/** 按记录严格重新整理一次：同名并排的也停下来，在记录上选 */
export const dupScanRedo = (recordId: number) =>
  http.post<QueuedReply>('/organize/dup-scan/redo', { record_id: recordId })

/** 批量按识别结果入库；没识别出来的由后端跳过 */
/** 不要这一条：移到冗余，记录改成未识别（之后仍能「重新整理」捞回） */
export const ignoreRecord = (id: number) => http.post<QueuedReply>(`/organize/records/${id}/ignore`, {})

export const deleteRecord = (id: number) => http.del(`/organize/records/${id}`)

export const clearRecords = (status: string) =>
  http.post<{ message?: string; removed: number }>('/organize/records/clear', { status })

/**
 * 深度删除：删掉这条记录整理出来的**网盘源文件**（进 115 回收站），
 * 连同本地 STRM/附属与台账。和上面的 deleteRecord（只删记录）是两回事。
 */
export const deepDeleteRecord = (id: number) => http.post<QueuedReply>(`/organize/records/${id}/deep-delete`, {})

/** 重新整理会动网盘与本地文件，和整理/同步互斥，耗时按分钟计 */
/** 暂存指定（不执行）；pick 为空 = 撤销暂存 */
export const setPending = (id: number, pick?: { tmdbId: number; mediaType: string; label?: string }) =>
  http.put<{ message: string }>(
    `/organize/records/${id}/pending`,
    pick ? { tmdb_id: pick.tmdbId, media_type: pick.mediaType, label: pick.label } : {},
  )

/** 统一提交勾选的记录：暂存了指定的按指定执行，已识别的待确认合成一个批量确认 */
export const submitRecords = (ids: number[]) =>
  http.post<{ message: string; job_ids: number[]; eta_sec: number }>('/organize/records/submit', { ids })

/** 重新整理 → 入任务队列立即返回 */
export const redoRecord = (id: number, tmdbId: number, mediaType: string, label?: string) =>
  http.post<QueuedReply>(`/organize/records/${id}/redo`, { tmdb_id: tmdbId, media_type: mediaType, label })

// ---- 识别记忆（人工改指定过的「片名 + 年份 → 条目」）----

export interface RecognizeMemory {
  id: number
  /** 归一化后的片名（小写、去标点），识别时按它匹配 */
  title_key: string
  year: string
  tmdb_id: number
  media_type: 'movie' | 'tv' | string
  /** TMDB 片名 */
  title: string
  /** 当时人工指定的那条记录的原名 */
  sample: string
  hits: number
  created_at: string
  updated_at: string
}

export const listRecognizeMemory = () =>
  http.get<{ data: RecognizeMemory[] }>('/organize/recognize-memory')

export const deleteRecognizeMemory = (id: number) =>
  http.del<{ message?: string }>(`/organize/recognize-memory/${id}`)

export const clearRecognizeMemory = () =>
  http.post<{ message?: string; removed: number }>('/organize/recognize-memory/clear', {})

// ---- 工作目录一键创建：网盘根下 /StrmStation/{转存,待整理,已存在,冗余}，只补未配置的 ----
export interface WorkspaceInitResult {
  message: string
  created: { key: string; label: string; cid: string; path: string }[]
}
export const initWorkspace = () =>
  http.post<WorkspaceInitResult>('/organize/workspace/init', undefined, { timeoutMs: 120_000 })
