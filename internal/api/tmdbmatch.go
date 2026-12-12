package api

// ==================== TMDB 候选校验 ====================
//
// 搜索结果不再「取第一条」：TMDB 的搜索是模糊的，查什么都会返回一页结果，
// 片名解析坏了（残留噪声词、截错位置）时第一条往往是毫不相干的热门条目，
// 此前照单全收 —— 识别「错」比识别「不出」代价大得多：文件会被搬进错误的片名目录，
// 洗版也会拿它去和别人的片子比。
//
// 现在每条候选都要和查询片名对得上才会被采用，对不上就判「未命中」，
// 交给识别链的后续几轮（清洗重试 / 中英拆分 / AI）或人工确认。
// 思路参考 MoviePilot（app/modules/themoviedb/tmdbapi.py 的 __compare_names：
// 标题/原名严格相等 → 别名/译名）与 openStrm（organize/identify.ts 的 scoreCandidate：
// 标题 +3、年份 +2/+1/-1），实现是自己写的。

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// tmdbStatusError TMDB 返回了 HTTP 错误码。单独成型是为了区分 404（条目不存在，
// 是确定的「没有」）与网络/限流这类瞬时错误（不能当成「没有」去移冗余）
type tmdbStatusError struct {
	Code int
	Body string
}

func (e *tmdbStatusError) Error() string { return fmt.Sprintf("TMDB HTTP %d: %s", e.Code, e.Body) }

func isTmdbNotFound(err error) bool {
	var se *tmdbStatusError
	return errors.As(err, &se) && se.Code == 404
}

// tmdbCand 搜索结果里的一条候选（电影与剧集的字段名不同，这里统一）
type tmdbCand struct {
	ID       int
	Title    string
	Original string
	Date     string
	GenreIDs []int
	Overview string
	Poster   string
	Backdrop string
	OrigLang string
	Vote     float64
	// twins 同一关里片名同样相等、得分也一样的其他候选（choose 填）：分不出是哪一部，见 TmdbMedia.Twins
	twins []tmdbTwin
}

// tmdbTwin 同名的另一部（也用于落库 OrganizeRecord.TwinCandidates 供前端与机器人直接选片）
type tmdbTwin struct {
	ID        int     `json:"id"`
	MediaType string  `json:"media_type,omitempty"`
	Title     string  `json:"title"`
	Year      string  `json:"year,omitempty"`
	Poster    string  `json:"poster,omitempty"`
	Overview  string  `json:"overview,omitempty"`
	Vote      float64 `json:"vote,omitempty"`
}

func (t tmdbTwin) label() string {
	if t.Year != "" {
		return fmt.Sprintf("《%s》(%s) tmdb=%d", t.Title, t.Year, t.ID)
	}
	return fmt.Sprintf("《%s》 tmdb=%d", t.Title, t.ID)
}

func (c tmdbCand) year() string {
	if len(c.Date) >= 4 {
		return c.Date[:4]
	}
	return ""
}

func (c tmdbCand) String() string { return fmt.Sprintf("%s (%s) tmdb=%d", c.Title, c.year(), c.ID) }

// searchCands 调一次 /search/{kind}，把结果统一成 tmdbCand
func (tc *TmdbClient) searchCands(kind string, params map[string]string) ([]tmdbCand, error) {
	body, err := tc.get("/search/"+kind, params)
	if err != nil {
		return nil, err
	}
	var out struct {
		Results []struct {
			ID               int     `json:"id"`
			Title            string  `json:"title"`
			Name             string  `json:"name"`
			OriginalTitle    string  `json:"original_title"`
			OriginalName     string  `json:"original_name"`
			ReleaseDate      string  `json:"release_date"`
			FirstAirDate     string  `json:"first_air_date"`
			GenreIDs         []int   `json:"genre_ids"`
			Overview         string  `json:"overview"`
			PosterPath       string  `json:"poster_path"`
			BackdropPath     string  `json:"backdrop_path"`
			OriginalLanguage string  `json:"original_language"`
			VoteAverage      float64 `json:"vote_average"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	cands := make([]tmdbCand, 0, len(out.Results))
	for _, r := range out.Results {
		c := tmdbCand{ID: r.ID, Title: r.Title, Original: r.OriginalTitle, Date: r.ReleaseDate,
			GenreIDs: r.GenreIDs, Overview: r.Overview, Poster: r.PosterPath, Backdrop: r.BackdropPath,
			OrigLang: r.OriginalLanguage, Vote: r.VoteAverage}
		if kind == "tv" {
			c.Title, c.Original, c.Date = r.Name, r.OriginalName, r.FirstAirDate
		}
		cands = append(cands, c)
	}
	return cands, nil
}

// media 拼出选中的条目。d 是 choose 校验时已经拉过的详情（可能为 nil），
// 产地与制片国家都从它取，不为二级分类另发请求
func (c tmdbCand) media(kind string, d *tmdbDetail) *TmdbMedia {
	var origCountry, prodCountry []string
	var extra tmdbClassExtra
	var names []string
	if d != nil {
		origCountry, prodCountry, extra, names = d.OriginCountry, d.ProductionCountries, d.tmdbClassExtra, d.Names
	}
	var twins []tmdbTwin
	if len(c.twins) > 0 {
		twins = make([]tmdbTwin, len(c.twins))
		for i, t := range c.twins {
			if t.MediaType == "" {
				t.MediaType = kind
			}
			twins[i] = t
		}
	}
	return &TmdbMedia{
		TmdbID: c.ID, Title: c.Title, OriginalTitle: c.Original, Year: c.year(), MediaType: kind,
		GenreIDs: c.GenreIDs, Overview: c.Overview, PosterPath: c.Poster, BackdropPath: c.Backdrop,
		OrigLanguage: c.OrigLang, OrigCountry: origCountry, ProdCountry: prodCountry, VoteAverage: c.Vote,
		Names: names, Keywords: extra.Keywords, Cast: extra.Cast, Directors: extra.Directors,
		Twins: twins,
	}
}

// tmdbISOCountry 详情里 production_countries 的元素（只要国家代码）
type tmdbISOCountry struct {
	ISO string `json:"iso_3166_1"`
}

func isoCountries(cs []tmdbISOCountry) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		if c.ISO != "" {
			out = append(out, c.ISO)
		}
	}
	return out
}

// ---------- 详情（别名 / 译名 / 各季首播）----------

// tmdbDetail 校验候选要用到的详情字段。一次请求带上 alternative_titles 与 translations，
// 选中之后取 origin_country 也复用这一份，不额外加请求
type tmdbDetail struct {
	OriginCountry       []string
	ProductionCountries []string       // 制片国家代码（二级分类的 production_countries 用）
	Names               []string       // 别名 + 各语言译名
	EnTitle             string         // 英文译名（重命名的 {en_title}，见 rename.go 的 enTitleOf）
	Seasons             map[int]string // 季号 → 该季首播日期（仅剧集）
	SeasonEps           map[int]int    // 季号 → 该季集数（仅剧集；全剧连续编号换算用，见 absepisode.go）
	SeasonNames         map[int]string // 季号 → 季名（仅剧集；重命名的 {season_name}）
	Status              string         // Ended / Canceled / Returning Series / Released …（订阅判完结用）
	ReleaseDate         string         // 电影上映日期（订阅在没有发行日期表时兜底）
	tmdbClassExtra                     // 标签与演职员（二级分类的 include_keywords / series_*，catrule.go）
}

var (
	tmdbDetailMu    sync.Mutex
	tmdbDetailCache = map[string]tmdbDetailEntry{}
)

type tmdbDetailEntry struct {
	d  *tmdbDetail
	at time.Time
}

// detailOf 取详情（30 分钟缓存）。条目不存在返回 (nil, nil)
func (tc *TmdbClient) detailOf(kind string, id int) (*tmdbDetail, error) {
	key := fmt.Sprintf("%s/%d", kind, id)
	tmdbDetailMu.Lock()
	if e, ok := tmdbDetailCache[key]; ok && time.Since(e.at) < 30*time.Minute {
		tmdbDetailMu.Unlock()
		return e.d, nil
	}
	tmdbDetailMu.Unlock()

	// keywords / credits 给二级分类用（catrule.go），挂在同一次请求上，不另发
	body, err := tc.get("/"+key, map[string]string{"append_to_response": "alternative_titles,translations,keywords,credits"})
	if err != nil {
		if isTmdbNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var raw struct {
		Status              string           `json:"status"`
		ReleaseDate         string           `json:"release_date"`
		OriginCountry       []string         `json:"origin_country"`
		ProductionCountries []tmdbISOCountry `json:"production_countries"`
		AlternativeTitles   struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"` // 电影
			Results []struct {
				Title string `json:"title"`
			} `json:"results"` // 剧集
		} `json:"alternative_titles"`
		Translations struct {
			Translations []struct {
				Lang    string `json:"iso_639_1"`
				Country string `json:"iso_3166_1"`
				Data    struct {
					Title string `json:"title"`
					Name  string `json:"name"`
				} `json:"data"`
			} `json:"translations"`
		} `json:"translations"`
		Seasons []struct {
			SeasonNumber int    `json:"season_number"`
			Name         string `json:"name"`
			AirDate      string `json:"air_date"`
			EpisodeCount int    `json:"episode_count"`
		} `json:"seasons"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	d := &tmdbDetail{Status: raw.Status, ReleaseDate: raw.ReleaseDate, OriginCountry: raw.OriginCountry, ProductionCountries: isoCountries(raw.ProductionCountries), Seasons: map[int]string{}, SeasonEps: map[int]int{}, SeasonNames: map[int]string{}}
	d.tmdbClassExtra = parseTmdbClassExtra(body)
	for _, t := range raw.AlternativeTitles.Titles {
		d.Names = append(d.Names, t.Title)
	}
	for _, t := range raw.AlternativeTitles.Results {
		d.Names = append(d.Names, t.Title)
	}
	for _, t := range raw.Translations.Translations {
		d.Names = append(d.Names, t.Data.Title, t.Data.Name)
		// 英文译名：en-US 优先，其次随便哪个英语地区的。原名就是英文的条目，
		// 英文翻译的 title / name 多半是空的（TMDB 不在翻译里重复原名）
		if t.Lang != "en" {
			continue
		}
		name := strings.TrimSpace(t.Data.Title)
		if name == "" {
			name = strings.TrimSpace(t.Data.Name)
		}
		if name != "" && (d.EnTitle == "" || t.Country == "US") {
			d.EnTitle = name
		}
	}
	for _, s := range raw.Seasons {
		d.Seasons[s.SeasonNumber] = s.AirDate
		d.SeasonEps[s.SeasonNumber] = s.EpisodeCount
		d.SeasonNames[s.SeasonNumber] = s.Name
	}
	tmdbDetailMu.Lock()
	if len(tmdbDetailCache) > 2000 {
		tmdbDetailCache = map[string]tmdbDetailEntry{}
	}
	tmdbDetailCache[key] = tmdbDetailEntry{d: d, at: time.Now()}
	tmdbDetailMu.Unlock()
	return d, nil
}

// ---------- 片名比对 ----------

// titleKey 比对用的片名归一化：全角转半角、转小写、只留字母和数字。
// "Dune: Part Two" / "dune part two" / "ＤＵＮＥ　Part.Two" 都归成 "duneparttwo"
func titleKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0xFF01 && r <= 0xFF5E { // 全角 ASCII
			r -= 0xFEE0
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// titleKeyBare titleKey 再宽一点：去掉英文冠词 a / an / the 与撇号。
// 发布组写英文名常把冠词和所有格吃掉：TMDB 上是「A Record of a Mortal's Journey to Immortality」，
// 文件名是「A.Record.Of.Mortals.Journey.To.Immortality」，逐字比只差一个 a，包含关系也不成立
// （2026-10-24 现场：凡人修仙传 S01E197 没认出，移进冗余）。
// 去掉冗词后太短（不到两个词）的返回空串：「The Thing」与「Thing」这种只剩一个词的不放宽
func titleKeyBare(s string) string {
	var words []string
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		w := b.String()
		b.Reset()
		if w != "a" && w != "an" && w != "the" {
			words = append(words, w)
		}
	}
	for _, r := range s {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		switch {
		case r == '\'' || r == '’' || r == '‘' || r == '`':
			// 所有格 / 缩写：Mortal's → mortals，不拆成两个词
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if r > unicode.MaxASCII {
				return "" // 只管英文名，中日韩文字没有冠词
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			flush()
		}
	}
	flush()
	if len(words) < 2 {
		return ""
	}
	return strings.Join(words, "")
}

// titleLevelOf 查询原文与一组候选名的比对等级：titleLevel 之外，去掉冠词与撇号后相等也算相等
func titleLevelOf(query string, names ...string) int {
	l := titleLevel(titleKey(query), names...)
	if l == titleExact {
		return l
	}
	if qb := titleKeyBare(query); qb != "" {
		for _, n := range names {
			if titleKeyBare(n) == qb {
				return titleExact
			}
		}
	}
	return l
}

// 片名比对等级
const (
	titleNone  = 0
	titleLoose = 1 // 一方包含另一方
	titleExact = 2 // 归一化后相等
)

// titleLevel 查询片名与一组候选名的最佳比对等级
func titleLevel(queryKey string, names ...string) int {
	best := titleNone
	for _, n := range names {
		k := titleKey(n)
		if k == "" || queryKey == "" {
			continue
		}
		if k == queryKey {
			return titleExact
		}
		if looseTitleMatch(queryKey, k) {
			best = titleLoose
		}
	}
	return best
}

// looseTitleMatch 包含关系。较短的一方太短时不算：单个汉字、"up" 这种两三个字母
// 会命中一大片无关片名（"up" ⊂ "upgrade"）
func looseTitleMatch(a, b string) bool {
	short, long := a, b
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	minLen := 4
	for _, r := range short {
		if r > unicode.MaxASCII { // 含中日韩文字：两个字就有足够信息量
			minLen = 2
			break
		}
	}
	if len([]rune(short)) < minLen {
		return false
	}
	return strings.Contains(long, short)
}

// ---------- 候选选择 ----------

// tmdbPick 候选选择的输入
type tmdbPick struct {
	kind   string // movie / tv
	query  string
	year   string
	season int // 剧集：文件里的季号。>1 时 year 是「这一季」的年份，不是首播年份
}

// seasonYearMode 非首季剧集：文件名里的年份多半是该季播出年份（The.Boys.S04E01.2024），
// 拿它比首播年份（2019）必然对不上，改为到详情里核对该季的首播日期
func (p tmdbPick) seasonYearMode() bool { return p.kind == "tv" && p.season > 1 && p.year != "" }

type scoredCand struct {
	c     tmdbCand
	level int
	score int
	how   string
}

// yearScore 年份加减分：同年 +2，差一年 +1（跨年上映/时区），差更多 -1
func yearScore(want, got string) int {
	if want == "" || got == "" {
		return 0
	}
	switch absYearDiff(want, got) {
	case 0:
		return 2
	case 1:
		return 1
	default:
		return -1
	}
}

// chooseHowExact choose 第一关（标题 / 原名归一化后相等）的 how。
// 同步后自动刮削只认这一关（recognizeStrict），改文案时两边一起改
const chooseHowExact = "片名相等"

// choose 从一页候选里挑出和查询片名对得上的那一条；都对不上返回 nil。
//
// 三道关，逐道放宽：
//  1. 标题 / 原名归一化后相等；
//  2. 前 5 名的别名、译名相等（文件名用的是第三种语言的译名，如罗马音、英文名）；
//  3. 包含关系 —— 只在年份也对得上（或文件名没年份）时接受。
//
// 同一关内按分数排：标题相等 +3、包含 +1，年份见 yearScore；同分保持 TMDB 的相关度顺序。
// 详情请求失败且最终没选出结果时返回错误，不能把网络抖动当成「确定没有」
// （调用方会缓存「没有」并据此把文件移进冗余）
// 第四个返回值是通过的是哪一关（日志与 AI 打分用）
func (tc *TmdbClient) choose(p tmdbPick, cands []tmdbCand) (*tmdbCand, *tmdbDetail, string, error) {
	var detailErr error
	detail := func(id int) *tmdbDetail {
		d, err := tc.detailOf(p.kind, id)
		if err != nil && detailErr == nil {
			detailErr = err
		}
		return d
	}

	scored := make([]scoredCand, 0, len(cands))
	for _, c := range cands {
		cy := c.year()
		s := scoredCand{c: c, level: titleLevelOf(p.query, c.Title, c.Original)}
		if p.seasonYearMode() {
			// 剧不可能在开播之前就播到第 N 季
			if cy != "" && absYearDiff(cy, p.year) > 1 && cy > p.year {
				continue
			}
		} else {
			s.score += yearScore(p.year, cy)
		}
		if s.level == titleExact {
			s.score += 3
		} else if s.level == titleLoose {
			s.score++
		}
		scored = append(scored, s)
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })

	// 非首季：到详情里核对这一季的首播年份，对上的加分；该季根本不存在的减分
	seasonCheck := func(list []scoredCand) {
		if !p.seasonYearMode() {
			return
		}
		for i := range list {
			if i >= 3 {
				break
			}
			d := detail(list[i].c.ID)
			if d == nil {
				continue
			}
			if air, ok := d.Seasons[p.season]; ok {
				list[i].score += yearScore(p.year, pickYearPrefix(air))
			} else {
				list[i].score--
			}
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
	}
	finish := func(s scoredCand, how string) (*tmdbCand, *tmdbDetail, string, error) {
		vlog("[整理] 候选采用: %s（%s，得分 %d）", s.c, how, s.score)
		if len(s.c.twins) > 0 {
			labels := make([]string, len(s.c.twins))
			for i, t := range s.c.twins {
				labels[i] = t.label()
			}
			vlog("[整理] ○ 同名同分的还有 %s：分不出是哪一部", strings.Join(labels, "、"))
		}
		c := s.c
		return &c, detail(c.ID), how, nil
	}

	// 第一关：标题 / 原名相等
	var exact []scoredCand
	for _, s := range scored {
		if s.level == titleExact {
			exact = append(exact, s)
		}
	}
	if len(exact) > 0 {
		seasonCheck(exact)
		// 片名相等的年份不符，而前 5 名里有年份分毫不差、别名 / 译名相等的：取后者。
		// 搜索用 zh-CN，有中文译名的条目标题回来是中文，第一关比不上英文文件名；
		// 没有中文译名的冷门同名条目标题还是英文，反倒相等。
		// 现场：Hope.2026（罗泓轸《希望》，标题「希望」原名「호프」）被认成 2025 年的 18 分钟同名短片（2026-10-14）
		if !p.seasonYearMode() && p.year != "" && exact[0].c.year() != p.year {
			if s, ok := sameYearAlias(p, scored, detail); ok {
				return finish(s, "片名相等的年份不符，取别名相等且同年的")
			}
		}
		// 片名相等但年份差得远，而另有一条片名相近、年份分毫不差的：多半是续集。
		// 中英拆分搜「流浪地球」（文件是 2023 年的流浪地球2）时，相等的那条是 2019 年的第一部
		if !p.seasonYearMode() && p.year != "" && absYearDiff(p.year, exact[0].c.year()) > 1 {
			for _, s := range scored {
				if s.level == titleLoose && s.c.year() == p.year {
					return finish(s, "片名相等的年份不符，取片名相近且同年的")
				}
			}
		}
		// 片名相等、得分也一样的不止一条：年份没帮上忙（名字里没写，或者跟谁都对不上），
		// 按 TMDB 相关度取第一条就是在猜。记下另外几条，整理据此停下来等人确认（orgCtx.twinHold）。
		// 现场：「凡人修仙传.2160p.60fps」2020 动画与 2025 真人剧同分，真人版被认成动画顶掉了库里的集（2026-10-08）。
		// 没海报也没简介的不算：TMDB 上同名的空壳条目很多，算上的话常见片名个个都要停
		best := exact[0]
		for _, s := range exact[1:] {
			if s.score == best.score && (s.c.Poster != "" || s.c.Overview != "") {
				best.c.twins = append(best.c.twins, tmdbTwin{
					ID: s.c.ID, Title: s.c.Title, Year: s.c.year(),
					Poster: s.c.Poster, Overview: s.c.Overview, Vote: s.c.Vote,
				})
			}
		}
		return finish(best, chooseHowExact)
	}

	// 第二关：别名 / 译名相等（只看前 5 名，每条一次详情请求，有缓存）
	var alias []scoredCand
	for i, s := range scored {
		if i >= 5 {
			break
		}
		d := detail(s.c.ID)
		if d == nil || titleLevelOf(p.query, d.Names...) != titleExact {
			continue
		}
		s.score += 3
		alias = append(alias, s)
	}
	if len(alias) > 0 {
		seasonCheck(alias)
		return finish(alias[0], "别名相等")
	}

	// 第三关：包含关系，年份必须也对得上
	for _, s := range scored {
		if s.level != titleLoose {
			continue
		}
		if !p.seasonYearMode() && p.year != "" && absYearDiff(p.year, s.c.year()) > 1 {
			continue
		}
		return finish(s, "片名相近、年份相符")
	}

	if len(cands) > 0 {
		top := make([]string, 0, 3)
		for i, c := range cands {
			if i >= 3 {
				break
			}
			top = append(top, c.String())
		}
		vlog("[整理] 搜索 %q（%s，年份=%s）有 %d 个候选，但片名都对不上，不采用: %s",
			p.query, p.kind, p.year, len(cands), strings.Join(top, " | "))
	}
	return nil, nil, "", detailErr
}

// sameYearAlias choose 第一关的补救：片名相等的那几条年份都不对时，找一条片名不相等、
// 别名 / 译名相等、年份分毫不差的。
//
// 原来只看得分前 5 名。常见片名一页里十几条同名的同分，排序沿用 TMDB 相关度，
// 真正那部常排在 5 名以外（2026-11-01 现场：Oasis.2002 李沧东《绿洲》，中文标题「绿洲」、
// 原名「오아시스」，过不了第一关，搜「Oasis」有十几部同名的，停成同名待确认、暂定 2024 年那部）。
// 所以搜索结果里年份对得上的一律查，不限名次；年份对不上的只查前 5 名，
// 按详情的上映日期再核一次 —— 搜索结果的日期有时是某地区的重映日期
// （网页搜索里这部显示 2020-11-06 台湾上映）。详情有缓存，最多查 8 条
func sameYearAlias(p tmdbPick, scored []scoredCand, detail func(int) *tmdbDetail) (scoredCand, bool) {
	checked, rank := 0, 0
	for _, s := range scored {
		if s.level == titleExact {
			continue
		}
		rank++ // 名次只数片名不相等的：同名的那一串得分高，全排在前面
		listed := s.c.year() == p.year
		if !listed && (rank > 5 || p.kind != "movie") {
			continue
		}
		if checked >= 8 {
			break
		}
		checked++
		d := detail(s.c.ID)
		if d == nil || titleLevelOf(p.query, d.Names...) != titleExact {
			continue
		}
		if !listed {
			if pickYearPrefix(d.ReleaseDate) != p.year {
				continue
			}
			s.c.Date = d.ReleaseDate // 年份按详情的首映，不按搜索结果里的重映日期
		}
		s.score += 3
		return s, true
	}
	return scoredCand{}, false
}

func pickYearPrefix(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}

// searchPick 按 attempts 依次搜索、逐页校验，第一条对得上的即返回。
//
// 例外是选出来的有同名同分的（Twins）：先记下，后面还有按年份过滤的搜索就再试一次，
// 那一页里选得出没有同名的才换成它，否则还是返回记下的这条（整理停下来等人确认）。
// 原来同名也算「选出来了」，按年份过滤的那次根本轮不到（2026-11-01 现场：Oasis.2002）
func (tc *TmdbClient) searchPick(p tmdbPick, attempts []map[string]string) (*TmdbMedia, error) {
	var firstErr error
	var twin, weak *TmdbMedia
	for _, params := range attempts {
		if twin != nil && params["year"] == "" && params["first_air_date_year"] == "" {
			continue
		}
		cands, err := tc.searchCands(p.kind, params)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if len(cands) == 0 {
			vlog("[整理] 搜索 %q（%s，参数 %v）无结果", p.query, p.kind, params)
			continue
		}
		c, d, how, err := tc.choose(p, cands)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if c != nil {
			m := c.media(p.kind, d)
			m.matchHow = how
			switch {
			case len(m.Twins) > 0:
				if twin == nil {
					twin = m
				}
			case p.weakMatch(c, how):
				// 弱匹配也接着试后面的参数：不带年份那一页里正确条目常常不在，
				// 带 year 过滤的那一页才有（MoviePilot 搜电影一律带年份过滤，只认片名 / 别名相等）
				m.weak = true
				if weak == nil {
					weak = m
				}
			default:
				return m, nil
			}
		}
	}
	if twin != nil {
		return twin, nil
	}
	if weak != nil {
		return weak, nil
	}
	return nil, firstErr
}

// weakMatch 选出来的这一条证据不够硬：只是片名包含（第三关、续集补救），
// 或者名字里写了年份、这一条差了一年以上（片名相等的那几条年份都不对时 choose 也只能取它）。
// 弱匹配照样能用，只是后面还有别的搜索时先别定下来（searchPick / recognize）
func (p tmdbPick) weakMatch(c *tmdbCand, how string) bool {
	if strings.Contains(how, "相近") {
		return true
	}
	if p.seasonYearMode() || p.year == "" || c.year() == "" {
		return false
	}
	return absYearDiff(p.year, c.year()) > 1
}

// recognizeStrict 同步后自动刮削按目录名认片：只接受 choose 第一关（标题 / 原名相等）的结果。
//
// 和 recognize 的区别都是有意的：同步来的目录是用户自己命名的，没有人在旁边看着，
// 认错一次 NFO 就把错的条目钉进 Emby。所以别名相等、包含关系这两关不认；
// 识别记忆、AI 增强识别也不走（前者没有名字可比，后者每轮都要烧一次模型调用）。
// 搜中了但不是第一关通过的，换下一个搜索词再试，都不行就返回 nil。
// kind 为 movie / tv 时只搜那一边（片目所在的分类已经说明了类型），空串先电影后剧集
func (tc *TmdbClient) recognizeStrict(parsed *ParsedName, kind string) (*TmdbMedia, error) {
	if parsed == nil || parsed.Title == "" {
		return nil, nil
	}
	queries := titleCandidates(parsed.Title)
	if c := cleanSearchTitle(parsed.Title); c != "" && c != parsed.Title {
		queries = append(queries, c)
	}
	var firstErr error
	seen := map[string]bool{}
	for _, q := range queries {
		if seen[q] {
			continue
		}
		seen[q] = true
		var tries []func() (*TmdbMedia, error)
		if kind != "tv" {
			tries = append(tries, func() (*TmdbMedia, error) { return tc.SearchMovie(q, parsed.Year) })
		}
		if kind != "movie" {
			tries = append(tries, func() (*TmdbMedia, error) { return tc.searchTVSeason(q, parsed.Year, parsed.Season) })
		}
		for _, try := range tries {
			m, err := try()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if m != nil && m.matchHow == chooseHowExact && len(m.Twins) == 0 {
				return m, nil
			}
			if m != nil && len(m.Twins) > 0 {
				vlog("[影视刮削] 搜索 %q 有同名同分的 %d 部，分不出是哪一部，同步后刮削不用", q, len(m.Twins)+1)
				continue
			}
			if m != nil {
				vlog("[影视刮削] 搜索 %q 采用的是「%s」（%s），同步后刮削只认片名相等，不用", q, m.matchHow, m.Title)
			}
		}
	}
	return nil, firstErr
}
