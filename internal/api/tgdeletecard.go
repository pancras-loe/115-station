package api

// ==================== 删除通知：TG 富卡片（与入库卡片同版式） ====================
//
// 用户 2026-12-05 现场：入库卡片有图有排版，删除却只有一行纯文字（「🗑️ Emby 删除 · 电影
// 入侵华尔街」），看着像两个系统发的。这里把删除也做成卡片：
//
//	🎬 <b>入侵华尔街（2013）</b>  🗑️ <i>删除成功</i>
//	🏷 <b>类型</b>: <code>电影</code>
//	⏰ <b>时间</b>: <code>2026/12/05 20:52:36</code>
//	📝 <b>剧情</b>: 200 字
//	115 网盘上已删除，增量同步已清理本地 STRM
//
// 「删除成功」按用户要求无粗体、走斜体（入库成功是粗体）。
// 首图与入库卡片同源同规格：TMDB 横版背景图（fanart）w780 → 431x242 裁切；
// 没有背景图退回竖版海报；都没有就发纯文字（宁缺不糊）。
//
// 片名与 Tmdb 从条目名/路径里的 {tmdb=...} 标签取（Emby 的 Folder 删除事件
// ProviderIds 是空的，只能靠标签），类型/剧情/图再按 Tmdb 查 TMDB 详情补。

import (
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// deleteCard 一张删除卡片的素材
type deleteCard struct {
 LocalDeletePath string // 此次删除事件映射后的精确本地路径
 LocalDeleteDir bool // 整部影片/目录删除必须确认整个目录已消失
 DirectoryEvent bool
	Title       string   // 片名（已剥掉 {tmdb=} 标签，可能自带年份）
	Year        string   // 年份（四位数，空 = 不知道）
	Kind        string   // 电影 / 剧集 / 单集 / 季 / 视频 / 合集（空 = 未知，按 TMDB 补）
	Tmdb        int      // TMDB id（条目名标签或 ProviderIds）
	Overview    string   // 剧情（载荷常为空，按 TMDB 补）
	Note        string   // 一句话说明（「115 网盘上已删除…」）
	Extras      []string // 深删结果、一次删除的多个条目等，逐行附在最后
	At          time.Time
	Photo       string // 首图 URL（enrich 后填）
	Root        string
	Seasons     seriesEpisodes
	WholeSeries bool
	Countries   []string
	Genres      []string
}

// reNameYear 名字里的年份：结尾的 (2013) / （2013）
var reNameYear = regexp.MustCompile(`[（(](\d{4})[）)]\s*$`)

// deleteCardOf 从 webhook 的 Item 构造卡片素材（不做网络请求）。
// itemName 是 Emby 给的名字（整理侧目录名带 {tmdb=184125} 这类标签）
func deleteCardOf(itemName, itemType, itemPath string, payload map[string]interface{}) *deleteCard {
	name := strings.TrimSpace(itemName)
	if name == "" {
		name = baseNameOfPath(itemPath)
	}
	if name == "" {
		return nil
	}
	c := &deleteCard{At: time.Now(), DirectoryEvent: itemType=="Folder"}
	// 标签写在目录名尾部（{tmdb=184125}），剥掉再当片名
	if _, cleaned := takeTags(name); strings.TrimSpace(cleaned) != "" {
		name = strings.TrimSpace(cleaned)
	}
	if m := reNameYear.FindStringSubmatch(name); m != nil {
		c.Year = m[1]
	}
	c.Title = strings.TrimSpace(name)

	switch itemType {
	case "Movie":
		c.Kind = "电影"
	case "Series":
		c.Kind = "剧集"
	case "Season":
		c.Kind = "季"
	case "Episode":
		c.Kind = "单集"
	case "Video":
		c.Kind = "视频"
	case "BoxSet":
		c.Kind = "合集"
	}
	// Tmdb：ProviderIds 优先，其次条目名标签（Folder 事件只有标签）
	if item, ok := payload["Item"].(map[string]interface{}); ok {
		c.Tmdb = embyItemTmdbID(item)
		readStrings := func(value interface{}) []string {
			var out []string
			if xs, ok := value.([]interface{}); ok {
				for _, x := range xs {
					if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, s)
					}
				}
			}
			if xs, ok := value.([]string); ok {
				out = append(out, xs...)
			}
			return out
		}
		c.Countries = readStrings(item["ProductionLocations"])
		c.Genres = readStrings(item["Genres"])
		if y, ok := item["ProductionYear"].(float64); ok && y > 0 && c.Year == "" {
			c.Year = strconv.Itoa(int(y))
		}
		if ov, _ := item["Overview"].(string); ov != "" {
			c.Overview = ov
		}
	}
	if c.Tmdb == 0 {
		// Emby 显示名已剥离标签，删除后也无法再回查条目，必须保留路径兜底。
		if id, kind := extractTmdbID(itemPath); id > 0 {
			c.Tmdb = id
			if c.Kind == "" && kind == "tv" {
				c.Kind = "剧集"
			} else if c.Kind == "" && kind == "movie" {
				c.Kind = "电影"
			}
		}
	}
	if c.Tmdb == 0 {
		if id, kind := extractTmdbID(itemName); id > 0 {
			c.Tmdb = id
			if c.Kind == "" {
				if kind == "tv" {
					c.Kind = "剧集"
				} else if kind == "movie" {
					c.Kind = "电影"
				}
			}
		}
	}
	if itemType == "Episode" || itemType == "Season" || itemType == "Series" {
		c.Kind, c.Root = "剧集", seriesRoot(itemPath)
		c.WholeSeries = itemType == "Series"
		pn := parseFileName(baseNameOfPath(c.Root))
		if pn != nil && pn.Title != "" {
			c.Title = pn.Title
			if pn.Year != "" {
				c.Year = pn.Year
			}
		}
		item, _ := payload["Item"].(map[string]interface{})
		if name, _ := item["SeriesName"].(string); name != "" {
			c.Title = name
		}
		info := parseEpFromStrmPath(itemPath)
		s, ep := atoiAny(item["ParentIndexNumber"]), atoiAny(item["IndexNumber"])
		if itemType == "Season" {
			s, ep = atoiAny(item["IndexNumber"]), 0
		}
		if itemType != "Series" {
			if s <= 0 {
				s = info.Season
			}
			if ep <= 0 && itemType == "Episode" {
				ep = info.Ep
			}
			c.Seasons = seriesEpisodes{}
			c.Seasons.merge(s, []int{ep}, nil)
		}
		// Episode provider IDs belong to the episode; the directory tag identifies the show.
		if id, _ := extractTmdbID(c.Root); id > 0 {
			c.Tmdb = id
		}
		c.Overview = "" // Always use the show's synopsis, never an episode synopsis.
	}
	return c
}

// baseNameOfPath 路径的最后一段（Windows / Unix 分隔符都认）
func baseNameOfPath(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, "\\", "/"), "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return strings.TrimSpace(p[i+1:])
	}
	return strings.TrimSpace(p)
}

// headline 卡片第一行的片名（年份只补一次）
func (c deleteCard) headline() string {
	t := strings.TrimSpace(c.Title)
	if c.Year != "" && !strings.Contains(t, c.Year) {
		t += "（" + c.Year + "）"
	}
	if c.Kind == "剧集" && !c.WholeSeries && len(c.Seasons) == 1 {
		for s := range c.Seasons {
			t += "，" + seasonLabelCN(s)
		}
	}
	return t
}

// enrich 按 Tmdb 补片名 / 年份 / 类型 / 剧情 / 首图（失败就保持原样，卡片照发文字）
func (c *deleteCard) enrich() {
	if c.Tmdb <= 0 {
		return
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return
	}
	isTV := c.Kind == "剧集" || c.Kind == "季" || c.Kind == "单集"
	m, err := tc.getByTmdbID(c.Tmdb, isTV)
	if err != nil || m == nil {
		// Folder 事件没有 Type，猜错 movie/tv 很正常：按另一种再取一次
		m, err = tc.getByTmdbID(c.Tmdb, !isTV)
	}
	if err != nil || m == nil {
		return
	}
	if c.Title == "" || c.Year == "" {
		if m.Title != "" && c.Title == "" {
			c.Title = m.Title
		}
		if m.Year != "" && c.Year == "" {
			c.Year = m.Year
		}
	}
	countries, genres := notificationMediaTypes(m)
	if len(countries) > 0 {
		c.Countries = countries
	}
	if len(genres) > 0 {
		c.Genres = genres
	}
	if c.Kind == "" {
		if m.MediaType == "tv" {
			c.Kind = "剧集"
		} else {
			c.Kind = "电影"
		}
	}
	if c.Overview == "" {
		c.Overview = m.Overview
	}
	// 首图：横版背景图优先（用户要 431x242 横幅），没有才用竖版海报
	base := tmdbImageBase()
	if m.BackdropPath != "" {
		c.Photo = base + "/t/p/w780" + m.BackdropPath
	} else if m.PosterPath != "" {
		c.Photo = base + "/t/p/w500" + m.PosterPath
	}
}

// tgDeleteCaptionHTML 删除卡片的 TG HTML caption
func tgDeleteCaptionHTML(c deleteCard) string {
	icon := "🎬"
	if c.Kind == "剧集" || c.Kind == "季" || c.Kind == "单集" {
		icon = "📺"
	}
	var b strings.Builder
	// 第一行：图标 + 粗体片名 + 斜体状态词（删除成功不粗体）
	b.WriteString(icon + " <b>" + tgEscape(c.headline()) + "</b>  🗑️ <i>删除成功</i>\n")
	if c.Kind == "剧集" {
		b.WriteString("🏷 <b>类型</b>: " + tgEscape(seriesTypeLine(c.Countries, c.Genres)) + "\n")
		if s := c.Seasons.label(); s != "" {
			b.WriteString("🎞️ <b>集数</b>: <code>" + tgEscape(s) + "</code>\n")
		}
	} else if c.Kind != "" {
		parts := append([]string(nil), c.Countries...)
		parts = append(parts, c.Kind)
		if len(c.Genres) > 0 {
			parts = append(parts, strings.Join(c.Genres, "、"))
		}
		b.WriteString("🏷 <b>类型</b>: " + tgEscape(strings.Join(parts, "，")) + "\n")
	}
	at := c.At
	if at.IsZero() {
		at = time.Now()
	}
	b.WriteString("⏰ <b>时间</b>: <code>" + at.Format("2006/01/02 15:04:05") + "</code>\n")
	// 剧情前空一行（与入库卡片同版式：长文本单独成段，别贴着上面的字段）
	if ov := strings.TrimSpace(c.Overview); ov != "" && (c.Kind != "剧集" || c.WholeSeries) {
		r := []rune(ov)
		if len(r) > 200 {
			r = r[:200]
		}
		b.WriteString("\n📝 <b>剧情</b>: " + tgEscape(string(r)))
	}
	if c.Note != "" {
		b.WriteString("\n" + tgEscape(c.Note))
	}
	for _, e := range c.Extras {
		if strings.TrimSpace(e) != "" {
			b.WriteString("\n" + tgEscape(e))
		}
	}
	return truncateStr(b.String(), 1000)
}

// notifyDeleteCard 发一张删除卡片：TG 走图片 + HTML caption，其它渠道仍收纯文本。
// 调用方已在 goroutine 里，这里的 Tmdb 查询不会挡住 webhook
func notifyDeleteCard(c deleteCard, textTitle, textContent string) {
	c.enrich()
	caption := tgDeleteCaptionHTML(c)
	log.Printf("[通知] ○ 删除卡片《%s》图源=%s", c.headline(), photoOrText(c.Photo))
	NotifyMessageHTML(kindDelete, textTitle+"：删除成功", textContent, caption, c.Photo)
}

func photoOrText(p string) string {
	if p == "" {
		return "text"
	}
	return "tmdb"
}
