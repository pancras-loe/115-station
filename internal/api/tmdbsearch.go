package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/gin-gonic/gin"
)

// ==================== TMDB 手动搜索（整理记录改指定 / 网盘文件页 / 转存页） ====================
//
// 这是给人挑条目用的搜索，宁可多给几条让人挑，也不能漏：
//   - 电影、剧集分开搜（/search/movie + /search/tv）。原来只打一次 /search/multi，
//     它把人物、电影、剧集混在同一页按热度排，中文译名命中的条目常常挤不进前几名
//     （现场：搜「三体」找不到 Netflix 的 3 Body Problem，tv/108545）；
//   - 片名里的数字换成中文数字 / 反过来再搜一遍（「3体」↔「三体」）；
//   - TMDB 的电影和剧集是两套独立编号，同一个数字两边都可能有条目，
//     只填数字时两边都查、都列出来；写明类型（tv/108545、链接）就只查那一边；
//   - 输入不是编号时，和自动整理用同一套识别：替换规则 → parseFileName（摘 id 标签、
//     年份、季集号、发布标记）→ titleCandidates（中英双名拆开）。用户常把文件名 / 目录名
//     整个粘进来（「3体.2024.{tmdbid=108545}」），原样丢给 TMDB 一条也搜不到。

// tmdbSearchMax 最多返回几条候选
const tmdbSearchMax = 20

var (
	// reTmdbTypedID 带类型的编号：TMDB 链接（…/tv/108545-3-body-problem）、tv/108545、movie:603
	reTmdbTypedID = regexp.MustCompile(`(?i)(?:^|/)(movie|tv)\s*[/:：\-]\s*(\d{1,8})(?:\D|$)`)
	// reTmdbBareID 只有编号：108545、tmdbid-108545、tmdb:108545、{tmdbid=108545}、[tmdbid-108545]
	reTmdbBareID = regexp.MustCompile(`(?i)^[\[{(]?\s*(?:tmdb(?:id)?\s*[-:=：_]?\s*)?(\d{1,8})\s*[\]})]?$`)
)

// parseTmdbIDQuery 输入是不是在直接指定 TMDB 编号。kind 为空表示没写类型（电影剧集都要查）
func parseTmdbIDQuery(q string) (id, kind string, ok bool) {
	q = strings.TrimSpace(q)
	if m := reTmdbTypedID.FindStringSubmatch(q); m != nil {
		return m[2], strings.ToLower(m[1]), true
	}
	if m := reTmdbBareID.FindStringSubmatch(q); m != nil {
		return m[1], "", true
	}
	return "", "", false
}

const tmdbCnDigits = "零一二三四五六七八九"

// tmdbQueryVariants 除原词外还要搜的写法：中文片名里的阿拉伯数字 ↔ 中文数字。
// 只对含汉字的词做：英文片名里的数字（2001、Se7en）换成中文只会搜出噪音
func tmdbQueryVariants(q string) []string {
	hasHan := false
	for _, r := range q {
		if unicode.Is(unicode.Han, r) {
			hasHan = true
			break
		}
	}
	if !hasHan {
		return nil
	}
	cn := []rune(tmdbCnDigits)
	var toCn, toArabic strings.Builder
	for _, r := range q {
		switch n := slices.Index(cn, r); {
		case r >= '0' && r <= '9':
			toCn.WriteRune(cn[r-'0'])
			toArabic.WriteRune(r)
		case n >= 0:
			toCn.WriteRune(r)
			toArabic.WriteRune(rune('0' + n))
		default:
			toCn.WriteRune(r)
			toArabic.WriteRune(r)
		}
	}
	var out []string
	for _, v := range []string{toCn.String(), toArabic.String()} {
		if v != q && (len(out) == 0 || out[0] != v) {
			out = append(out, v)
		}
	}
	return out
}

// manualCand 一条候选（字段名与前端 TmdbCandidate 对齐）
type manualCand struct {
	ID        int    `json:"id"`
	MediaType string `json:"media_type"`
	Title     string `json:"title"`
	Year      string `json:"year"`
	Poster    string `json:"poster"`
	// Backdrop 背景图：找资源页的横幅与选定影片的头图用，没有就空
	Backdrop string  `json:"backdrop,omitempty"`
	Vote     float64 `json:"vote,omitempty"`
	Overview string  `json:"overview,omitempty"`
	// Original 原名：影视转存按它判断资源标题是不是这部片（英文资源名多用原名）
	Original   string `json:"original_title,omitempty"`
	popularity float64
	// date 上映 / 首播日期、voteCount 评分人数：发现页按上映时间 / 评分排序用，不下发
	date      string
	voteCount int
	// minor 纪录片 / 脱口秀 / 新闻 / 没海报的条目：不过滤（偶尔真要找），排在正片后面
	minor bool
}

// tmdbRawItem 搜索结果 / 详情里共用的字段
type tmdbRawItem struct {
	ID            int     `json:"id"`
	Title         string  `json:"title"`
	Name          string  `json:"name"`
	OriginalTitle string  `json:"original_title"`
	OriginalName  string  `json:"original_name"`
	ReleaseDate   string  `json:"release_date"`
	FirstAirDate  string  `json:"first_air_date"`
	PosterPath    string  `json:"poster_path"`
	BackdropPath  string  `json:"backdrop_path"`
	VoteAverage   float64 `json:"vote_average"`
	VoteCount     int     `json:"vote_count"`
	Overview      string  `json:"overview"`
	Popularity    float64 `json:"popularity"`
	GenreIDs      []int   `json:"genre_ids"` // 只有搜索结果带，详情接口是 genres 对象数组
}

// tmdbMinorGenres 挑片时基本不是想找的类型：纪录片（电影剧集同号）、新闻、脱口秀。
// 真人秀（10764）不算：综艺是本站的正经分类
var tmdbMinorGenres = []int{99, 10763, 10767}

func (r tmdbRawItem) cand(kind string) manualCand {
	title, orig, date := r.Title, r.OriginalTitle, r.ReleaseDate
	if kind == "tv" {
		title, orig, date = r.Name, r.OriginalName, r.FirstAirDate
	}
	year := ""
	if len(date) >= 4 {
		year = date[:4]
	}
	return manualCand{
		ID: r.ID, MediaType: kind, Title: title, Year: year, Poster: r.PosterPath, Backdrop: r.BackdropPath,
		Vote: r.VoteAverage, Overview: r.Overview, Original: orig, popularity: r.Popularity,
		date: date, voteCount: r.VoteCount,
		minor: r.PosterPath == "" || slices.ContainsFunc(r.GenreIDs, func(g int) bool { return slices.Contains(tmdbMinorGenres, g) }),
	}
}

// tmdbNorm 比较片名用：去标点空白、转小写
func tmdbNorm(s string) string {
	return strings.ToLower(strings.ReplaceAll(cleanSearchTitle(s), " ", ""))
}

// tmdbSearchPlan 一次手动搜索要做什么：id 非空就直查编号，否则按 queries 搜片名
type tmdbSearchPlan struct {
	id, kind string // kind 为空 = 电影剧集都查
	queries  []string
	year     string // 名字里的年份：只用来排序，不当过滤条件（TMDB 的年份与发布名常差一年）
	tv       bool   // 名字里有季集号等剧集特征
}

// tmdbSearchQueryMax 片名最多搜几种写法（每种电影剧集各一次请求）
const tmdbSearchQueryMax = 4

// planTmdbSearch 把输入框里的东西换算成搜索计划
func planTmdbSearch(q string, rules []ReplaceRule) tmdbSearchPlan {
	if id, kind, ok := parseTmdbIDQuery(q); ok {
		return tmdbSearchPlan{id: id, kind: kind}
	}
	name := applyReplaceRules(q, rules)
	p := parseFileName(name)
	if p.TmdbID > 0 {
		return tmdbSearchPlan{id: strconv.Itoa(p.TmdbID), kind: p.TmdbKind}
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = cleanSearchTitle(name)
	}
	if title == "" {
		title = q
	}
	plan := tmdbSearchPlan{year: p.Year, tv: p.IsTV}
	seen := map[string]bool{}
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" && !seen[s] && len(plan.queries) < tmdbSearchQueryMax {
			seen[s] = true
			plan.queries = append(plan.queries, s)
		}
	}
	cands := titleCandidates(title)
	for _, t := range cands {
		add(t)
	}
	for _, t := range cands {
		for _, v := range tmdbQueryVariants(t) {
			add(v)
		}
	}
	return plan
}

// reTmdbSequelTail 片名去掉搜索词后剩下的是不是续集编号（比较前已经 tmdbNorm：小写、去空白标点）：
// 教父2、速度与激情8、复仇者联盟2奥创纪元、the godfather part ii、第二部。
// 阿拉伯数字最多两位且后面不能再跟数字（「教父1990」不是续集），中文数字后面只能是部 / 章 / 集或结尾
// （「三体人」「教父三人行」不算）
var reTmdbSequelTail = regexp.MustCompile(`^(?:part|chapter|vol|第)?(?:\d{1,2}(?:\D|$)|(?:i{1,3}|iv|vi{0,3}|ix|x)$|[一二三四五六七八九十]{1,2}(?:[部章集]|$))`)

// 候选的片名档位
const (
	tmdbTierNone    = iota
	tmdbTierContain // 包含搜索词
	tmdbTierSequel  // 搜索词 + 续集编号
	tmdbTierExact   // 与搜索词相同
)

// rankTmdbCands 去重后排序。先把纪录片 / 脱口秀 / 没海报的放到最后，其余按片名档位：
// 完全相同 → 续集（搜「教父」时教父2、教父3 紧跟在教父后面，按上映年份排）→ 包含 → 其他；
// 同档里年份对得上的在前，再是类型对得上的（名字像剧集时剧集在前），最后按热度
func rankTmdbCands(cands []manualCand, plan tmdbSearchPlan) []manualCand {
	norms := make([]string, 0, len(plan.queries))
	for _, q := range plan.queries {
		if n := tmdbNorm(q); n != "" {
			norms = append(norms, n)
		}
	}
	tier := func(c manualCand) int {
		best := tmdbTierNone
		for _, t := range []string{tmdbNorm(c.Title), tmdbNorm(c.Original)} {
			if t == "" {
				continue
			}
			for _, q := range norms {
				switch {
				case t == q:
					return tmdbTierExact
				case strings.HasPrefix(t, q) && reTmdbSequelTail.MatchString(t[len(q):]):
					best = max(best, tmdbTierSequel)
				case strings.Contains(t, q):
					best = max(best, tmdbTierContain)
				}
			}
		}
		return best
	}
	type ranked struct {
		c           manualCand
		tier, score int
	}
	seen := map[string]bool{}
	list := make([]ranked, 0, len(cands))
	for _, c := range cands {
		k := c.MediaType + ":" + strconv.Itoa(c.ID)
		if c.ID == 0 || seen[k] {
			continue
		}
		seen[k] = true
		r := ranked{c: c, tier: tier(c)}
		r.score = r.tier * 4 // 片名档位压过年份与类型
		if plan.year != "" && c.Year == plan.year {
			r.score += 2
		}
		if plan.tv && c.MediaType == "tv" {
			r.score++
		}
		list = append(list, r)
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.c.minor != b.c.minor {
			return !a.c.minor
		}
		if a.score != b.score {
			return a.score > b.score
		}
		// 续集按上映先后，没有年份的垫底
		if a.tier == tmdbTierSequel && b.tier == tmdbTierSequel && a.c.Year != b.c.Year {
			if a.c.Year == "" || b.c.Year == "" {
				return b.c.Year == ""
			}
			return a.c.Year < b.c.Year
		}
		return a.c.popularity > b.c.popularity
	})
	out := make([]manualCand, 0, min(len(list), tmdbSearchMax))
	for _, r := range list {
		if len(out) == tmdbSearchMax {
			break
		}
		out = append(out, r.c)
	}
	return out
}

// searchTmdbManual 按用户输入（片名 / TMDB ID / 链接）查 TMDB 候选。
// 网页「重新指定」与机器人「待确认改指定」共用这一套解析与排序。
func searchTmdbManual(tc *TmdbClient, q string) ([]manualCand, string, error) {
	plan := planTmdbSearch(q, loadReplaceRules())
	if id, kind := plan.id, plan.kind; id != "" {
		kinds := []string{"tv", "movie"}
		if kind != "" {
			kinds = []string{kind}
		}
		found := make([]*manualCand, len(kinds))
		var wg sync.WaitGroup
		for i, k := range kinds {
			wg.Add(1)
			go func(i int, k string) {
				defer wg.Done()
				body, err := tc.get("/"+k+"/"+id, nil)
				if err != nil {
					return // 404：这一边没有这个编号
				}
				var d tmdbRawItem
				if json.Unmarshal(body, &d) != nil || d.ID == 0 {
					return
				}
				cd := d.cand(k)
				found[i] = &cd
			}(i, k)
		}
		wg.Wait()
		items := make([]manualCand, 0, 2)
		for _, f := range found {
			if f != nil {
				items = append(items, *f)
			}
		}
		// 两边都有时热门的那个排前面；类型标签在候选卡片上，挑错了一眼能看出来
		sort.SliceStable(items, func(i, j int) bool { return items[i].popularity > items[j].popularity })
		hint := ""
		switch len(items) {
		case 0:
			hint = "未找到该 TMDB ID 对应的影视条目"
		case 2:
			hint = "这个编号在电影和剧集下各有一个条目，请按类型挑选（也可以输入 tv/" + id + " 或粘贴 TMDB 链接只查一边）"
		}
		return items, hint, nil
	}

	type job struct{ query, kind string }
	var jobs []job
	for _, qq := range plan.queries {
		jobs = append(jobs, job{qq, "tv"}, job{qq, "movie"})
	}
	results := make([][]manualCand, len(jobs))
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j job) {
			defer wg.Done()
			body, err := tc.get("/search/"+j.kind, map[string]string{"query": j.query, "include_adult": "false"})
			if err != nil {
				errs[i] = err
				return
			}
			var r struct {
				Results []tmdbRawItem `json:"results"`
			}
			if err := json.Unmarshal(body, &r); err != nil {
				errs[i] = err
				return
			}
			for _, it := range r.Results {
				results[i] = append(results[i], it.cand(j.kind))
			}
		}(i, j)
	}
	wg.Wait()

	var all []manualCand
	failed := 0
	for i := range jobs {
		if errs[i] != nil {
			failed++
			continue
		}
		all = append(all, results[i]...)
	}
	if failed == len(jobs) {
		return nil, "", fmt.Errorf("TMDB 搜索失败: %w", errs[0])
	}
	return rankTmdbCands(all, plan), "", nil
}

// TmdbSearchMulti GET /tmdb/search?query=xxx
// 片名 → 电影 + 剧集候选；编号 / 链接 → 直查详情
func (h *Handler) TmdbSearchMulti(c *gin.Context) {
	q := strings.TrimSpace(c.Query("query"))
	if q == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入影视名称"})
		return
	}
	tc, err := loadTmdbClient()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error() + "（先在系统配置完成 TMDB 设置）"})
		return
	}
	items, hint, err := searchTmdbManual(tc, q)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{"data": items}
	if hint != "" {
		resp["hint"] = hint
	}
	c.JSON(http.StatusOK, resp)
}
