package api

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

// ==================== 入库卡片按「剧 / 季」聚合 ====================
//
// 2026-12-05 现场：一整季《异人之下》（40 集）入库，TG 连推 42 张卡片 ——
// 每集一条 `library.new`，标题还是**单集标题**（「楚岚意外觉醒体内婴儿」），
// 一部剧刷满一屏，完全看不出「哪部剧、第几季、一共多少集」。
//
// 根因两处：
//  1. mergeKey 对剧集只按片名，但 Emby 的单集事件里 SeriesName 常被插件裁掉，
//     于是 Title 退成单集名 —— 每条事件的键都不一样，防抖再怎么合也是 40 张；
//  2. 卡片只承载「这一集」，没有「一季有多少集」的位置。
//
// 这里把「剧名 / 季号 / 集号」的认定做成独立一步：先看载荷字段，缺了从 STRM
// 路径反推（路径是本地就有的，零请求）。队列按季累积集号，发送前按同剧同批合成一张卡，
// 集数保留各季边界，例如 `S01-S02，S01E01-S01E27、S02E01-S02E12`。

// seasonLabelCN 季号 → 「第一季」。1-20 用中文数字，更大的直接「第 21 季」
func seasonLabelCN(n int) string {
	if n <= 0 {
		return ""
	}
	digits := []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	if n < 10 {
		return "第" + digits[n] + "季"
	}
	if n == 10 {
		return "第十季"
	}
	if n < 20 {
		return "第十" + digits[n-10] + "季"
	}
	if n%10 == 0 && n < 100 {
		return "第" + digits[n/10] + "十季"
	}
	return fmt.Sprintf("第%d季", n)
}

// epSpanLabel 集号集合 → `E01-E27` / `E01-E03,E07`（连续区间合并）。
// 超过 4 段就只报总数：一季缺了七八个洞时，逐段列出来比「共 27 集」还长
func epSpanLabel(eps []int) string {
	clean := make([]int, 0, len(eps))
	seen := map[int]bool{}
	for _, e := range eps {
		if e > 0 && !seen[e] {
			seen[e] = true
			clean = append(clean, e)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	sort.Ints(clean)
	type span struct{ lo, hi int }
	var spans []span
	cur := span{clean[0], clean[0]}
	for _, e := range clean[1:] {
		if e == cur.hi+1 {
			cur.hi = e
			continue
		}
		spans = append(spans, cur)
		cur = span{e, e}
	}
	spans = append(spans, cur)
	if len(spans) > 4 {
		return fmt.Sprintf("共 %d 集", len(clean))
	}
	parts := make([]string, 0, len(spans))
	for _, s := range spans {
		if s.lo == s.hi {
			parts = append(parts, fmt.Sprintf("E%02d", s.lo))
		} else {
			parts = append(parts, fmt.Sprintf("E%02d-E%02d", s.lo, s.hi))
		}
	}
	return strings.Join(parts, ",")
}

// epInfo 从事件 / 路径认定出来的一集的位置
type epInfo struct {
	Series string // 剧名
	Year   string
	Season int
	Ep     int
	Path   string // 本地 STRM 路径（用来认剧目录 / 回查封面）
}

// parseEpFromStrmPath 从本地 STRM 路径反推剧名、年份、季号、集号。
//
// 媒体库的目录结构是固定的 `库/分类/剧目录/季目录/集.strm`：
//   - 文件名里有 SxxExx（少数只有 E01），季集以它为准；
//   - 季目录名（`异人之下(2023).S01` / `Season 1` / `第一季`）补文件名缺的季号；
//   - 再上一级就是剧目录，`异人之下(2023){tmdb=225941}` 解析出剧名与年份。
//
// 无法判定就返回零值，调用方退回「只按片名一张卡」，不会因为解析不出就丢掉通知
func parseEpFromStrmPath(localPath string) epInfo {
	out := epInfo{Path: localPath}
	if strings.TrimSpace(localPath) == "" {
		return epInfo{}
	}
	p := filepathToSlash(localPath)
	base := path.Base(p)
	// .strm 的扩展名对解析没意义，保留名字本体（trimMediaExt 会处理，这里先剥掉更直观）
	if i := strings.LastIndex(base, "."); i > 0 && strings.EqualFold(base[i:], ".strm") {
		base = base[:i]
	}
	fileParsed := parseFileName(base)
	out.Season, out.Ep = fileParsed.Season, fileParsed.Episode

	dir := path.Dir(p)
	dirParsed := parseFileName(path.Base(dir))
	// 文件自己没写季号时，用目录名补；目录是季目录（Season 1 / 第一季 / S01）才算
	if dirParsed.Season > 0 && !dirParsed.IsMovieTitle() {
		if out.Season == 0 || out.Season == 1 {
			out.Season = dirParsed.Season
		}
		dir = path.Dir(dir) // 季目录的上一级才是剧目录
	}
	titleParsed := parseFileName(path.Base(dir))
	out.Series = strings.TrimSpace(titleParsed.Title)
	if out.Series == "" {
		out.Series = strings.TrimSpace(dirParsed.Title)
	}
	out.Year = titleParsed.Year
	if out.Year == "" {
		out.Year = dirParsed.Year
	}
	if out.Season <= 0 && out.Ep > 0 {
		out.Season = 1 // 有集无季：Emby 与整理同口径，缺省第 1 季
	}
	return out
}

// filepathToSlash 统一成 / 分隔（Windows 上的 Emby 路径映射后仍是反斜杠）
func filepathToSlash(p string) string {
	return strings.ReplaceAll(p, "\\", "/")
}

// IsMovieTitle 目录名本身是不是「一个片名」（不带季信息）。
// 判据只看目录名里有没有季/集标记：`Season 1`、`第一季`、`S01`、`S01E02` 都不算片名
func (p *ParsedName) IsMovieTitle() bool {
	if p == nil {
		return false
	}
	return !p.IsTV || (p.Season == 0 && p.Episode == 0)
}

// atoiAny JSON 里的数字（Emby 的 ParentIndexNumber 是 int，Jellyfin 插件可能是字符串）
func atoiAny(v interface{}) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return 0
}
