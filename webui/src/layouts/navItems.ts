import { Images,
  LayoutDashboard,
  ListChecks,
  UserRoundCog,
  RefreshCcw,
  Wand2,
  FolderTree,
  LayoutGrid,
  Clapperboard,
  Compass,
  Settings,
  MessageSquare,
  Blocks,
  ScrollText,
  Link2,
} from '@lucide/vue'
import type { Component } from 'vue'

export interface NavItem {
  name: string
  label: string
  icon: Component
  /** 分组标题，仅首项携带 */
  group?: string
  /** 要开了某个功能才显示（关着时入口在扩展功能里）：shareStrm = 分享 STRM */
  feature?: 'shareStrm'
}

/**
 * 旧版侧边栏用 ▦ ✦ ◈ ⇄ ☁ 这类字符当图标——不同平台字形宽窄不一、无法统一
 * 描边粗细，是「廉价感」的主要来源。这里换成真图标集。
 * 顺序沿用旧版，用户的肌肉记忆不打断；只额外做了分组。
 */
export const navItems: NavItem[] = [
  { name: 'dashboard', label: '总览面板', icon: LayoutDashboard, group: '概览' },

  { name: 'accounts', label: '账号与媒体库', icon: UserRoundCog, group: '媒体库' },
  // 找片 / 订阅是媒体库的入口（找到 → 转存 → 整理 → STRM → 刮削），2026-10-24 从单独的「传输」组并进来。
  // 名字照 MoviePilot / Jellyseerr 的「发现」「订阅」：原来叫「影视转存」，说的是动作，用户要找的是片
  { name: 'media-transfer', label: '发现与订阅', icon: Compass },
  { name: 'sync', label: 'Strm 管理', icon: RefreshCcw },
  // 不转存、STRM 直接指向 115 分享（2026-10-31）。总开关关着时不显示，开关在扩展功能里
  { name: 'share-strm', label: '分享 STRM', icon: Link2, feature: 'shareStrm' },
  { name: 'organize', label: '自动整理', icon: Wand2 },
  // 刮削是整理流水线的下一环，紧跟自动整理
  { name: 'scrape', label: '影视刮削', icon: Clapperboard },
  { name: 'media-poster', label: '媒体库海报', icon: Images },
  // VICETK：同步媒体库一条龙（2026-12-02）——把各自独立调度的环节串成一条流程
  { name: 'pipeline', label: '同步媒体库', icon: RefreshCcw },
  { name: 'files', label: '网盘文件', icon: FolderTree },
  { name: 'local', label: '海报墙', icon: LayoutGrid },
  // 任务中心看的是整理 / 同步 / 刮削这些媒体库任务的进度与记录，跟它们放在一组。
  // 图标与顶栏的任务弹层入口一致
  { name: 'tasks', label: '任务中心', icon: ListChecks },

  { name: 'settings', label: '系统配置', icon: Settings, group: '系统' },
  { name: 'message', label: '消息配置', icon: MessageSquare },
  { name: 'plugins', label: '扩展功能', icon: Blocks },
  { name: 'logs', label: '实时日志', icon: ScrollText },
]
