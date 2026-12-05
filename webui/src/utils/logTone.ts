/**
 * 日志行配色。图标优先于文字：刮削的汇总行「✓ …失败 0」同时含成功与失败字样，
 * 成功行 ✓（mark 由后端按真实成败给：✓ 成功 / ○ 有失败或条目消失 / ✗ 整行错误）。
 * 判定顺序：✗ 最强（显式失败标记）→ ✓（显式成功标记，即使句尾带「失败 0」也是成功）
 * → 文字级失败（含 ✗ / ERROR / 失败>0 之类没有 ✓ 兜住的）→ 警告 → ○ 弱提示。
 */
export function logToneOf(line: string) {
  if (line.includes('✗')) return 'err'
  if (line.includes('✓')) return 'ok'
  if (/ERROR|error|错误/.test(line)) return 'err'
  if (/⚠|WARN|warn|警告/.test(line)) return 'warn'
  if (/失败/.test(line)) return 'err'
  if (/成功|完成/.test(line)) return 'ok'
  if (line.includes('○')) return 'dim'
  return ''
}
