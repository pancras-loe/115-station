import { http } from './client'

/**
 * 后端的通用配置存储是 Setting 表的 key -> value(JSON 字符串)，
 * 所以这里统一负责序列化/反序列化，页面只面对对象。
 */
export async function getSetting<T>(key: string, fallback: T): Promise<T> {
  const data = await http.get<{ value?: string }>('/config/setting', { params: { key } })
  if (!data.value) return fallback
  try {
    // 后端存的是任意 JSON 字符串；解析失败时回退默认值而不是让整页崩掉
    return { ...fallback, ...(JSON.parse(data.value) as object) } as T
  } catch {
    return fallback
  }
}

export const saveSetting = (key: string, value: unknown) =>
  http.post('/config/setting', { key, value: JSON.stringify(value) })

/** 后端对密钥字段回传的掩码；原样存回表示「不改」 */
export const SECRET_MASK = '••••'

/** 取一个被掩码的密钥明文（field 是 JSON 点路径，如 wecom.secret） */
export const revealSecret = async (key: string, field: string) =>
  (await http.get<{ value?: string }>('/config/secret', { params: { key, field } })).value ?? ''

// ---- TMDB 用独立接口，不走 Setting 表 ----
export interface TmdbConfig {
  api_url: string
  image_url: string
  image_api_url?: string
  api_key: string
  language: string
}

export const getTmdb = () => http.get<{ data?: TmdbConfig } & Partial<TmdbConfig>>('/config/tmdb')

/** 注意字段名：读回来是 image_url，写进去是 image_api_url（后端历史遗留，别对齐） */
export const saveTmdb = (c: TmdbConfig) =>
  http.post('/config/tmdb', {
    api_url: c.api_url,
    image_api_url: c.image_url,
    api_key: c.api_key,
    language: c.language,
  })

// ---- 连通性测试 ----
export interface TestResult {
  ok: boolean
  error?: string
  latency_ms?: number
}

export const testTmdb = (body: TmdbConfig) => http.post<TestResult>('/config/test-tmdb', body)
/** AI 增强识别的连通性测试。endpoint 是后端补全后实际请求的地址，回显给用户看 */
export interface AiTestResult extends TestResult {
  endpoint?: string
  reply?: string
  /** VICETK：翻译测试样本（人名 + 句子）与结果、标准译法 */
  name?: string
  name_want?: string
  name_result?: string
  sentence?: string
  sentence_want?: string
  sentence_result?: string
}
export const testAi = (body: { url: string; key: string; model: string }) =>
  http.post<AiTestResult>('/config/test-ai', body)
/** VICETK：按服务商 + KEY 拉模型名列表（OpenAI /models 协议） */
export const listAiModels = (body: { provider: string; key: string; url: string }) =>
  http.post<{ models?: string[] }>('/config/ai/models', body)

export const testProxy = (url: string) => http.post<TestResult>('/proxy/test', { url })

export interface NetworkCheckItem {
  name: string
  ok: boolean
  error?: string
  latency_ms?: number
}
export const networkCheck = () => http.get<{ results: NetworkCheckItem[] }>('/network/check')

export interface EmbyTestResult extends TestResult {
  server_name?: string
  version?: string
  library_count?: number
  /** 认出来的类型（emby / jellyfin / fnos） */
  kind?: string
  product?: string
  /** 飞牛影视：可见的电影 / 剧集数 */
  movies?: number
  series?: number
}
export const testEmby = (body: {
  server_url: string
  api_key: string
  /** 飞牛影视用管理员账号测（没有 API 密钥） */
  kind?: string
  fnos_username?: string
  fnos_password?: string
}) =>
  http.post<EmbyTestResult>('/config/test-emby', body)

/** 当前媒体服务器是哪家、哪些功能用不了（后端 mediaserver.go） */
export interface MediaServerCaps {
  /** 没配地址时为空 */
  kind: string
  name: string
  /** 用户手动指定的类型，空 = 自动识别 */
  configured?: string
  /** 功能 key → 不支持的原因，key 见 composables/mediaServer.ts 的 MsFeature */
  unsupported: Record<string, string>
}
export const mediaServerCaps = () => http.get<MediaServerCaps>('/mediaserver/caps')
