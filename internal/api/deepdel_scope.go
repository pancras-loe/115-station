package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"115-station/internal/model"
)

// 参考 qmediasync internal/controllers/emby.go 的媒体类型白名单。
// Folder 也会在移除媒体库时发出，不能据此把整个目录展开成源文件删除。
func deepDelMediaType(payload map[string]interface{}) (string, error) {
	item, _ := payload["Item"].(map[string]interface{})
	kind, _ := item["Type"].(string)
	switch kind {
	case "Movie", "Episode", "Series", "Season":
		return kind, nil
	default:
		return "", fmt.Errorf("事件类型 %q 不在联动范围", kind)
	}
}

var deepDelSeasonDir = regexp.MustCompile(`(?i)^((season[ ._-]*|s)\d+|第\s*\d+\s*季|第\s*[一二三四五六七八九十]+\s*季)$`)

// deepDelDriveLetter 只有盘符开头的绝对路径才算越界。
// 冒号本身是合法文件名字符，“美国队长.Captain America: The First Avenger…”
// 这种带冒号的片名就是（洗版验证里它被误判成路径越界拦下了）
var deepDelDriveLetter = regexp.MustCompile(`^[A-Za-z]:`)

// 目录前缀仅对已确认的剧/季生效。没有标题或季布局证据时宁可拒绝，
// 不能因为载荷写了 Series 就把分类目录当成整剧。
//
// 守卫分两档，界线是「动不动网盘」：
//
//	删网盘（pan_source=true）→ 本函数下面的严格校验：要求剧/季布局证据。
//	  网盘删除虽然进回收站，但一次误删是整个分类，代价太大。
//	只清本地（pan_source=false）→ checkLocalMirrorScope：只要求「不是分类目录 / 库根」。
//	  删错了最坏是本地 STRM 重建一遍（全量同步照网盘清单生成），可恢复。
//	  这一档是为了解决 2026-12-02 现场：Emby 删了《伟大的长征》，剧目录是
//	  「每集一个子目录」的转存布局，被严格守卫按「非剧/季布局」永久拦下，
//	  用户只能手删。
func (h *Handler) checkDeepDelScope(kind string, rels []string) error {
	return h.checkDeepDelScopeMode(kind, rels, h.deepDelPanSource())
}

// deepDelPanSource 读「是否连网盘一起删」。拿不到配置（测试里的裸 Handler）按严格档走
func (h *Handler) deepDelPanSource() bool {
	if h == nil || (h.Config == nil && h.DB == nil) {
		return true
	}
	return h.loadDeepDelCfg().panSource()
}

func (h *Handler) checkDeepDelScopeMode(kind string, rels []string, panSource bool) error {
	if !panSource {
		return h.checkLocalMirrorScope(kind, rels)
	}
	for _, rel := range rels {
		if path.Clean(rel) != rel || strings.Contains(rel, "\\") || deepDelDriveLetter.MatchString(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || !strings.Contains(rel, "/") {
			return fmt.Errorf("事件路径越界或指向根: %s", rel)
		}
		if strings.EqualFold(path.Ext(rel), ".strm") {
			continue
		}
		if kind != "Series" && kind != "Season" {
			return fmt.Errorf("%s 事件必须精确定位 STRM 文件: %s", kind, rel)
		}
		series := rel
		if kind == "Season" {
			if !deepDelSeasonDir.MatchString(path.Base(rel)) {
				return fmt.Errorf("无法确认季目录: %s", rel)
			}
			series = path.Dir(rel)
		}
		var rows []model.SyncedFile
		if err := h.DB.Where(`rel_path LIKE ? ESCAPE '\'`, likeEscape(series)+"/%").Find(&rows).Error; err != nil {
			return err
		}
		// 前缀下台账一行都没有：这个前缀什么也展开不出来，不存在扩大删除的风险。
		// 常见于神医 deep.delete 与原生 library.deleted 成对到达，前者已删完并清了台账，
		// 后者再来时若当成「缺证据」拦下，就会对一次成功的删除报一条误导性的拦截通知。
		// 放行后由 deepDelEventRows 以「未命中同步台账」静默跳过
		if len(rows) == 0 {
			continue
		}
		evidence, videos := deepDelTitleTagged(path.Base(series)), 0
		for _, row := range rows {
			if row.RelPath == series+"/tvshow.nfo" {
				evidence = true
			}
			if row.Kind != "video" {
				continue
			}
			videos++
			sub := strings.TrimPrefix(row.RelPath, series+"/")
			parts := strings.Split(sub, "/")
			if len(parts) > 2 || (len(parts) == 2 && !deepDelSeasonDir.MatchString(parts[0])) {
				return fmt.Errorf("目录包含非剧/季布局，拒绝扩大删除范围: %s", rel)
			}
			if len(parts) == 2 {
				evidence = true
			}
		}
		if !evidence || videos == 0 {
			return fmt.Errorf("台账缺少剧/季目录证据: %s", rel)
		}
	}
	return nil
}

// checkLocalMirrorScope 只清本地时的范围守卫。
//
// 与严格档的差别只有一处：**不要求视频必须摆在「标题/季/文件」的规整布局里**。
// 网盘上「每集一个子目录」（`剧名.S01E01/剧名.S01E01.mkv`）、「第一季」这类转存布局
// 到处都是，按季目录卡死等于这个功能对它们永久失效 —— 2026-12-02 现场就是
// 《伟大的长征》用了每集一目录的布局，被严格档按「非剧/季布局」永久拦下。
//
// 「这是不是一部剧」改由证据判断（deepDelTitleEvidence），不再看布局规整度：
// 目录名带 tmdb 标签、台账里有 tvshow.nfo、子目录是季目录、文件名带集号 —— 任一条成立即可。
// 分类目录一条都不成立（它的子目录是标题目录，不是季目录也不带集号），所以照样拦住。
func (h *Handler) checkLocalMirrorScope(kind string, rels []string) error {
	layout := loadLibCategoryLayout()
	for _, rel := range rels {
		if path.Clean(rel) != rel || strings.Contains(rel, "\\") || deepDelDriveLetter.MatchString(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || !strings.Contains(rel, "/") {
			return fmt.Errorf("事件路径越界或指向根: %s", rel)
		}
		if strings.EqualFold(path.Ext(rel), ".strm") {
			continue // 单集：删一个文件，随时安全
		}
		if kind != "Series" && kind != "Season" {
			return fmt.Errorf("%s 事件必须精确定位 STRM 文件: %s", kind, rel)
		}
		// 第一道：配了分类规则时直接按规则拦。规则没配到这条路径时不表态，交给证据判
		if deepDelIsCategoryDir(layout, rel) {
			return fmt.Errorf("事件路径指向分类目录或库根，拒绝整目录清理: %s", rel)
		}
		series := rel
		if kind == "Season" {
			if !deepDelSeasonDir.MatchString(path.Base(rel)) {
				return fmt.Errorf("无法确认季目录: %s", rel)
			}
			series = path.Dir(rel)
		}
		var rows []model.SyncedFile
		if err := h.DB.Where(`rel_path LIKE ? ESCAPE '\'`, likeEscape(series)+"/%").Find(&rows).Error; err != nil {
			return err
		}
		// 前缀下台账一行都没有：展开不出任何东西，不存在扩大删除的风险。
		// 与严格档同一条理由 —— 神医 deep.delete 与原生 library.deleted 成对到达时，
		// 前者已经删完并清了台账，后者再来不该报一条误导性的拦截
		if len(rows) == 0 {
			continue
		}
		if !deepDelTitleEvidence(rows, path.Base(series)) {
			return fmt.Errorf("台账里看不出「%s」是一部剧（目录名没有 tmdb 标签、没有 tvshow.nfo、"+
				"子目录不是季目录、文件名也不带集号），拒绝整目录清理: %s", path.Base(series), rel)
		}
	}
	return nil
}

// deepDelTitleEvidence 这个目录像不像「一部剧 / 一季」的根。四种证据任一条成立即可：
//
//	1. 目录名带 tmdb 标签（本站整理时自己写进目录名的，最强的证据）
//	2. 台账里有 tvshow.nfo / season.nfo（本站刮削写的）
//	3. 台账里有子目录是季目录（Season 01 / S01 / 第一季）
//	4. 台账里的文件名带集号（S01E01 / EP01 / E01 / 第01集）
//
// 判断只看**自己**，不看子孙的名字：分类目录「大陆TV」的子目录是标题目录
// （带 tmdb、带年份），但它自己一条都不占，照样被拦下。
func deepDelTitleEvidence(rows []model.SyncedFile, dirName string) bool {
	if deepDelTitleTaggedLoose(dirName) {
		return true
	}
	prefix := ""
	for _, r := range rows {
		rel := strings.Trim(filepath.ToSlash(r.RelPath), "/")
		if prefix == "" {
			// rows 是按 series+"/" 前缀查出来的，统一裁掉前缀按「目录内相对」判
			if i := strings.LastIndex(rel, "/"+dirName+"/"); i > 0 {
				prefix = rel[:i+1+len(dirName)]
			} else if strings.HasPrefix(rel, dirName+"/") {
				prefix = dirName
			}
		}
		sub := rel
		if prefix != "" {
			sub = strings.TrimPrefix(rel, prefix)
			sub = strings.TrimPrefix(sub, "/")
		}
		if sub == "" {
			continue
		}
		base := path.Base(sub)
		parts := strings.Split(sub, "/")
		// 1) tvshow.nfo / season.nfo 必须是**直系**文件。
		//    只看 base 名会被分类目录骗到：分类目录下的每一部剧都有自己的 tvshow.nfo，
		//    按「子孙里有就算」判，任何分类目录都会通过（这一版就踩过）
		if len(parts) == 1 && (strings.EqualFold(base, "tvshow.nfo") || strings.EqualFold(base, "season.nfo")) {
			return true
		}
		if len(parts) < 2 {
			if deepDelEpisodeMark(base) {
				return true // 直系文件名带集号：集文件平铺在标题目录下
			}
			continue
		}
		// 2) 直系子目录是季目录（Season 01 / S01 / 第一季）
		if deepDelSeasonDir.MatchString(parts[0]) {
			return true
		}
		// 3) 直系子目录名本身带集号：每集一个子目录的转存布局
		//    （`剧名.S01E01/剧名.S01E01.mkv`，2026-12-02 现场就是这种）
		if deepDelEpisodeMark(parts[0]) {
			return true
		}
	}
	return false
}

// deepDelEpisodeMark 文件名带集号标记。与 organize.go 的 seriesEpMarkRe 同源，
// 但只认最保守的几种写法：多认一种就是把守卫放宽一档（§6.10）
var deepDelEpisodeMark = func(name string) bool {
	low := strings.ToLower(name)
	return reDeepDelEpMark.MatchString(low)
}

var reDeepDelEpMark = regexp.MustCompile(`(?:^|[^a-z0-9])(s\d{1,2}e\d{1,4}|ep?\d{2,4}|第\s*\d{1,4}\s*[集话話期])(?:$|[^a-z0-9])`)

// deepDelIsCategoryDir 这条路径是不是分类目录 / 库根 / 库根的祖先。
//
// 配了分类规则时这里能直接认出来，比证据判断更准；规则没配到这条路径
// （分类表为空、或规则改了）时返回 false，由 deepDelTitleEvidence 兜底。
// 判定复用海报墙认片目的那一套（libCategoryLayout），不另立口径。
func deepDelIsCategoryDir(layout libCategoryLayout, rel string) bool {
	rel = strings.Trim(rel, "/")
	segs := strings.Split(rel, "/")
	if len(segs) == 0 {
		return true
	}
	if lib, n, hit := layout.libOf(rel); hit {
		if len(segs) <= n {
			return true // 库根本身
		}
		if lib.cats != nil {
			// 分类目录可以多级：逐级往上查，哪一级是分类目录就说明 rel 太浅
			for i := n + 1; i < len(segs); i++ {
				if _, ok := catLookup(lib.cats, strings.Join(segs[n:i], "/")); ok {
					return true
				}
			}
			return false
		}
		// 不分类的库：片目在库下第 depth 层，比它浅的都算「装得下一部剧以上」
		depth := lib.depth
		if depth < 1 {
			depth = 1
		}
		return len(segs) < n+depth
	}
	// 老台账（路径不带库名）：分类目录相对媒体根
	for i := 1; i < len(segs); i++ {
		if _, ok := layout.catType(strings.Join(segs[:i], "/")); ok {
			return true
		}
	}
	return false
}

// deepDelTitleTagged 目录名带 [tmdb=…] 标签，算一条「这是剧的标题目录」的证据。
//
// 故意只认这一种写法，不跟随 parseTitleDir（它还认默认模板的 {tmdbid=…} 等）：
// 这条证据决定剧/季删除事件能不能展开成整个目录，多认一种写法就是把守卫放宽一档（§6.10）。
// 要放宽请单独评估、单独提交
var reDeepDelTmdbTag = regexp.MustCompile(`\[tmdb=(\d+)\]`)

func deepDelTitleTagged(dir string) bool {
	m := reDeepDelTmdbTag.FindStringSubmatch(dir)
	if m == nil {
		return false
	}
	n, _ := strconv.Atoi(m[1])
	return n > 0
}

// deepDelTitleTaggedLoose 只清本地档用的宽松版标签判断：方括号、花括号、
// tmdb / tmdbid 全认。
//
// 严格档只认 [tmdb=…] 是刻意的（见上面的注释与 §6.10），但只清本地档不同：
// 本站默认模板写进目录名的是花括号 `{tmdb=297253}`，只认方括号等于对自家产物失效 ——
// 2026-12-02 现场《伟大的长征(2026){tmdb=297253}》就是这么被卡住的。
// 这里放宽只影响「清本地」，删错可重建，风险等级与删网盘不同
func deepDelTitleTaggedLoose(dir string) bool {
	return reTmdbTag.MatchString(dir)
}

// 执行前读取当前真实库目录；移除库之后到达的子项事件同样必须被拦住。
// 不使用缓存或在查询失败时降级到路径猜测，否则旧库边界会继续授权删除。
func (h *Handler) checkDeepDelLibraries(rels []string) error {
	var cfg embyRefreshCfg
	if err := json.Unmarshal([]byte(h.getSettingValue("emby")), &cfg); err != nil || strings.TrimSpace(cfg.ServerURL) == "" {
		return fmt.Errorf("无法核验 Emby 媒体库，请配置 Emby 地址与 API 密钥")
	}
	resp, err := embyRequest(http.MethodGet, strings.TrimRight(cfg.ServerURL, "/"), cfg.APIKey, "/Library/VirtualFolders", nil, nil)
	if err != nil {
		return fmt.Errorf("无法核验 Emby 媒体库连接")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("无法核验 Emby 媒体库: HTTP %d", resp.StatusCode)
	}
	var libs []struct {
		Locations []string `json:"Locations"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&libs); err != nil {
		return fmt.Errorf("Emby 媒体库响应无法解析")
	}
	var roots []string
	for _, lib := range libs {
		for _, location := range lib.Locations {
			if strings.TrimSpace(location) == "" {
				continue
			}
			roots = append(roots, filepath.Clean(h.mapFromEmbyPath(location)))
		}
	}
	for _, rel := range rels {
		full := filepath.Join(h.orphanLocalRoot(), filepath.FromSlash(rel))
		matched := false
		for _, root := range roots {
			// 同时配置父库和子库时，不能通过父库授权删除整个子库。
			ancestor, e := filepath.Rel(full, root)
			if e == nil && (ancestor == "." || deepDelBelow(ancestor)) {
				return fmt.Errorf("事件路径指向媒体库根或其祖先: %s", rel)
			}
			sub, e := filepath.Rel(root, full)
			if e != nil || !deepDelBelow(sub) {
				continue
			}
			if _, e := os.ReadDir(root); e != nil {
				return fmt.Errorf("Emby 媒体库目录不可访问: %s", root)
			}
			matched = true
		}
		if !matched {
			return fmt.Errorf("事件路径不属于当前 Emby 媒体库（可能已移除）: %s", rel)
		}
	}
	return nil
}

func deepDelBelow(rel string) bool {
	return rel != "." && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
