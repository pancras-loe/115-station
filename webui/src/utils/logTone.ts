/**
 * 日志行配色。
 *
 * 用户 2026-12-06 定的规则（黑灰底终端风）：
 *  - 通知类（TG/企微推送、卡片发送）→ #4DA6FF 浅蓝
 *  - 入库事件（Emby 扫到的 library.new、入库卡片）→ #FFFF99 浅黄
 *  - [挂载库探测] → #DC73FF 紫
 *  - 只有真正的错误用红；其余一律不用红
 *    （原来的「含『失败』就变红」把「失败 0」这种统计行也涂红了，读起来像满屏报错）
 *
 * 判定顺序：错误 → 探针 → 入库 → 通知 → 成功 → 警告 → 弱提示。
 * 错误排最前，因为探针/入库也有失败行（`[挂载库探测] ✗ …`），
 * 失败必须先按红走，不能因为前缀是探针就涂紫。
 */
export function logToneOf(line: string) {
  if (/删除Strm\s*[:：]/i.test(line)) return 'err'
  if (line.includes('删除卡片') || line.includes('删除事件')) return 'delete'
  // 1) 错误：显式失败标记，或「失败/错误 N」（N>0）。「失败 0」「0 个错误」不算
  if (line.includes('✗')) return 'err'
  if (/ERROR|error/.test(line)) return 'err'
  if (/(失败|错误)\s*[:：]?\s*[1-9]/.test(line)) return 'err'
  // 句尾孤零零一个「失败」「…失败」也不算成功，按错误；但带 0 的已在上一条排除
  if (/(失败|错误)[^0-9]{0,6}$/.test(line)) return 'err'

  // 2) 挂载库探测（紫）
  if (line.includes('[挂载库探测]')) return 'probe'

  // 3) 入库事件（黄）：Emby 扫到新条目、聚合后的入库卡片
  if (line.includes('入库事件') || line.includes('入库通知') || line.includes('入库成功')) return 'ingest'
  if (line.includes('[Emby Webhook]') && line.includes('入库')) return 'ingest'

  // 4) 通知类（蓝）：发出去的推送、卡片、封面推送
  if (
    line.includes('[通知]') ||
    line.includes('[媒体库海报]') ||
    line.includes('[TG') ||
    line.includes('[企微')
  ) {
    return 'notify'
  }
  if (/推送.*(成功|完成)|已发送|已推送/.test(line)) return 'notify'

  // 5) 其余沿用图标与措辞的语义
  if (line.includes('✓')) return 'ok'
  if (/⚠|WARN|warn|警告/.test(line)) return 'warn'
  if (/成功|完成/.test(line)) return 'ok'
  if (line.includes('○')) return 'dim'
  return ''
}
