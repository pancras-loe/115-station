package api

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNFORefreshCacheSafety(t *testing.T) {
	base := "<tvshow><actor><name>张三</name><role>医生</role></actor></tvshow>"
	if !sameNFORoles(base, strings.Replace(base, "</role>", "</role><order>0</order><thumb>image</thumb>", 1)) {
		t.Fatal("仅补 order/thumb 不应被视为人物变化")
	}
	for _, changed := range []string{
		strings.Replace(base, "医生", "出演 医生", 1),
		strings.Replace(base, "张三", "李四", 1),
		strings.Replace(base, "</tvshow>", "<actor><name>新人</name><role></role></actor></tvshow>", 1),
		strings.Replace(base, "</actor>", "<type>Director</type></actor>", 1),
	} {
		if sameNFORoles(base, changed) {
			t.Fatal("未发现人物变化", changed)
		}
	}
	vicetkCacheScrapedNFO("movie", 987654321, "movie.nfo", []byte(base))
	vicetkCacheScrapedNFO("tv", 987654321, "tvshow.nfo", []byte(base))
	for i := 0; i < 55; i++ {
		vicetkCacheScrapedNFO("tv", 987654321, "tvshow.nfo", []byte(base))
	}
	if vicetkLatestScrapedNFO(987654321, "movie").path != "movie.nfo" || vicetkLatestScrapedNFO(987654321, "tv").path != "tvshow.nfo" {
		t.Fatal("缓存类型串用或重复 key 错误驱逐")
	}
	t.Cleanup(func() {
		vicetkNFOmu.Lock()
		defer vicetkNFOmu.Unlock()
		var kept []string
		for _, key := range vicetkNFOorder {
			if strings.HasSuffix(key, ":987654321") {
				delete(vicetkNFOcache, key)
			} else {
				kept = append(kept, key)
			}
		}
		vicetkNFOorder = kept
	})
	needs := nfoRoleNeedsWithPrefix("<movie><actor><name>张三</name><role>出演 Doctor</role></actor></movie>", "出演")
	if len(needs) != 1 || needs[0].Character != "Doctor" {
		t.Fatal("未使用当前人物任务的前缀", needs)
	}
}

func TestRolePrefixReview(t *testing.T) {
	for _, role := range []string{"医生", "出演 医生", "出演 出演 医生"} {
		if got := vicetkWithRolePrefix(role, "出演"); got != "出演 医生" {
			t.Fatalf("%q => %q", role, got)
		}
	}
	cfg := personFillCfg{ZhName: true, RoleTranslate: true, RolePrefix: "出演"}
	p := []embyPersonRef{{Name: "张三", Type: "Actor", Role: "医生", PrimaryImageTag: "img"}}
	if issues := peopleAuditIssues(p, cfg, true); len(issues) != 1 || !strings.Contains(issues[0], "前缀") {
		t.Fatal(issues)
	}
	p[0].Role = "出演 医生"
	if issues := peopleAuditIssues(p, cfg, true); len(issues) != 0 {
		t.Fatal(issues)
	}
	p[0].Role = "出演 Doctor"
	if issues := peopleAuditIssues(p, cfg, true); len(issues) == 0 {
		t.Fatal("前缀掩盖了外文角色")
	}
	src := "<movie><actor><name>张三</name><role>医生</role></actor><actor><name>导演</name><type>Director</type><role>Director</role></actor></movie>"
	lookup := func(_ int, role string) string {
		if hasHan(role) {
			return vicetkWithRolePrefix(role, "出演")
		}
		return ""
	}
	got, _ := rewriteNFOPeopleRole(src, func(int, string, string) string { return "" }, lookup)
	if !strings.Contains(got, "<role>出演 医生</role>") || !strings.Contains(got, "<role>Director</role>") {
		t.Fatal(got)
	}
	again, _ := rewriteNFOPeopleRole(got, func(int, string, string) string { return "" }, lookup)
	if again != got {
		t.Fatal("前缀复核不幂等")
	}
}

func TestDoubanRestoreTMDBBase(t *testing.T) {
	credits := &titleCredits{cast: []tmdbCastMember{{ID: 11, Name: "John", Character: "Doctor"}, {ID: 12, Name: "Missing", Character: "King"}}, zh: map[int]string{11: "约翰"}}
	people := []any{map[string]any{"Name": "约翰", "Type": "Actor", "Id": "keep-id", "Custom": "keep"}, map[string]any{"Name": "导演", "Type": "Director"}}
	seeded := seedTMDBPeople(people, credits)
	if len(seeded) != 3 || seeded[0].(map[string]any)["Id"] != "keep-id" || seeded[1].(map[string]any)["Name"] != "Missing" || seeded[2].(map[string]any)["Type"] != "Director" {
		t.Fatalf("%+v", seeded)
	}
	crew := "<actor><name>导演</name><type>Director</type></actor>"
	src := "<movie><plot>保留</plot>" + crew + "<actor><name>约翰</name><tmdbid>11</tmdbid><custom>keep</custom></actor></movie>"
	got := seedTMDBNFO(src, credits)
	if !strings.Contains(got, crew) || !strings.Contains(got, "<custom>keep</custom>") || !strings.Contains(got, "<tmdbid>12</tmdbid>") || !strings.Contains(got, "<role>King</role>") || strings.Count(got, "<name>约翰</name>") != 1 {
		t.Fatal(got)
	}
	if again := seedTMDBNFO(got, credits); again != got {
		t.Fatal("TMDB恢复不幂等", again)
	}
	cels := []vicetkDoubanCelebrity{{Name: "豆瓣新增", Job: "Actor"}, {Name: "约翰", Job: "Actor"}, {Name: "Missing", Job: "Actor"}}
	limited := mergeDoubanNFO(got, cels, personFillCfg{MaxCast: 2})
	if strings.Contains(limited, "豆瓣新增") || !strings.Contains(limited, "Missing") {
		t.Fatal("没有优先保留TMDB名额", limited)
	}
}

func TestDoubanCastUnionUserExample(t *testing.T) {
	var cast []tmdbCastMember
	for i, name := range strings.Split("张吉惟、林国瑞、林玟书、林雅南、江奕云、刘柏宏、阮建安、林子帆", "、") {
		cast = append(cast, tmdbCastMember{ID: i + 1, Name: name})
	}
	var cels []vicetkDoubanCelebrity
	for i, name := range strings.Split("张吉惟、林国瑞、郭芳天、林雅南、李雅惠、江奕云、林玟书、刘柏宏、阮建安、陈文婷、林子帆", "、") {
		cels = append(cels, vicetkDoubanCelebrity{ID: strconv.Itoa(i + 1), Name: name})
	}
	got, _ := mergeCastSources(cast, cels, 10)
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	want := "张吉惟、林国瑞、郭芳天、林雅南、李雅惠、江奕云、林玟书、刘柏宏、阮建安、林子帆"
	if strings.Join(names, "、") != want {
		t.Fatalf("got %v", names)
	}
	unlimited, _ := mergeCastSources(cast, cels, 0)
	if len(unlimited) != 11 {
		t.Fatalf("unlimited: %d", len(unlimited))
	}
}

func TestDoubanExistingCastUnion(t *testing.T) {
	cels := []vicetkDoubanCelebrity{{Name: "甲", Job: "Actor"}, {Name: "乙", Job: "Actor", Character: "饰 医生"}, {Name: "丙", Job: "Actor"}, {Name: "导演", Job: "Director"}, {Name: "旧缓存主创", Job: "Legacy"}}
	src := "<movie><actor><name>甲</name><thumb>tmdb</thumb><custom>keep</custom></actor><actor><name>丙</name></actor><plot>保留剧情</plot></movie>"
	got := mergeDoubanNFO(src, cels, personFillCfg{MaxCast: 3, RoleTranslate: true})
	if strings.Count(got, "<actor>") != 3 || !strings.Contains(got, "<custom>keep</custom>") || !strings.Contains(got, "<plot>保留剧情</plot>") || strings.Contains(got, "旧缓存主创") || strings.Contains(got, "<name>导演</name>") {
		t.Fatal(got)
	}
	if strings.Index(got, "<name>乙</name>") > strings.Index(got, "<name>丙</name>") {
		t.Fatal("豆瓣顺序未生效", got)
	}
	if again := mergeDoubanNFO(got, cels, personFillCfg{MaxCast: 3, RoleTranslate: true}); again != got {
		t.Fatal("重复补全不是幂等")
	}
	people := []any{map[string]any{"Name": "甲", "Type": "Actor", "Id": "123", "Custom": "keep"}, map[string]any{"Name": "丙", "Type": "GuestStar"}, map[string]any{"Name": "主创", "Type": "Director"}}
	merged := mergeEmbyCast(people, cels, personFillCfg{MaxCast: 3, RoleTranslate: true})
	if len(merged) != 4 || merged[1].(map[string]any)["Name"] != "乙" || merged[0].(map[string]any)["Id"] != "123" || merged[3].(map[string]any)["Type"] != "Director" {
		t.Fatalf("%+v", merged)
	}
}

func TestDoubanNFOProtectedBlocksAndRoleSwitch(t *testing.T) {
	crew := "<actor><name>主创</name><type>Director</type><custom>keep</custom></actor>"
	unnamed := "<actor><thumb>unknown</thumb></actor>"
	cels := []vicetkDoubanCelebrity{{Name: "新增", Job: "Actor", Character: "医生"}, {Name: "中文主创", LatinName: "主创", Job: "Actor", Character: "警察"}}
	for _, src := range []string{
		"<movie>" + crew + unnamed + "</movie>",
		"<movie>" + crew + "<actor><name>已有</name><role>Original</role></actor>" + unnamed + "</movie>",
	} {
		got := mergeDoubanNFO(src, cels, personFillCfg{MaxCast: 2})
		if !strings.Contains(got, crew) || !strings.Contains(got, unnamed) || !strings.Contains(got, "<name>新增</name>") || strings.Contains(got, "医生") {
			t.Fatal(got)
		}
		if strings.Contains(src, "Original") && !strings.Contains(got, "Original") {
			t.Fatal("角色开关关闭时覆盖原文", got)
		}
		if again := mergeDoubanNFO(got, cels, personFillCfg{MaxCast: 2}); again != got {
			t.Fatal("保护块合并不幂等", again)
		}
		translated := mergeDoubanNFO(src, cels, personFillCfg{MaxCast: 2, ZhName: true, RoleTranslate: true})
		if !strings.Contains(translated, crew) {
			t.Fatal("同名演员资料覆盖了主创块", translated)
		}
	}
}

func TestDoubanCrewRolesExcluded(t *testing.T) {
	src := "<movie><actor><name>Same Person</name><type>Director</type><role>Director</role></actor><actor><name>Same Person</name><role>Doctor</role></actor></movie>"
	needs := nfoRoleNeeds(src)
	if len(needs) != 1 || needs[0].Character != "Doctor" {
		t.Fatalf("主创角色进入演员翻译: %+v", needs)
	}
	got, _ := rewriteNFOPeopleRole(src, func(int, string, string) string { return "" }, func(int, string) string { return "医生" })
	if !strings.Contains(got, "<type>Director</type><role>Director</role>") {
		t.Fatal("主创角色被演员翻译覆盖", got)
	}
	if pairs := nfoRolePairs(got); len(pairs) != 1 || pairs["Same Person"] != "医生" {
		t.Fatalf("角色回写未隔离主创: %+v", pairs)
	}
}

func TestDoubanActorFieldSelection(t *testing.T) {
	newTestDB(t, "douban_field_selection.db")
	for _, tt := range []struct{ role, wantName, wantRole string }{
		{"演员", "John Smith", "King"},
		{"饰 齐宣王", "张三", "齐宣王"},
	} {
		c := vicetkDoubanCelebrity{Name: "张三", LatinName: "John Smith", Character: tt.role}
		src := "<movie><actor><name>John Smith</name><role>King</role><thumb>tmdb-avatar</thumb></actor></movie>"
		got := mergeDoubanNFO(src, []vicetkDoubanCelebrity{c}, personFillCfg{ZhName: true, RoleTranslate: true})
		if !strings.Contains(got, "<name>"+tt.wantName+"</name>") || !strings.Contains(got, "<role>"+tt.wantRole+"</role>") || !strings.Contains(got, "<thumb>tmdb-avatar</thumb>") {
			t.Fatal(got)
		}
	}
}

func TestDoubanActorNameRequiresRealRole(t *testing.T) {
	for _, role := range []string{"演员", "Actor", "Actress", "导演", "配音", ""} {
		if doubanActorNameUsable(vicetkDoubanCelebrity{Name: "张三", Character: role}) {
			t.Fatalf("placeholder %q", role)
		}
	}
	for _, role := range []string{"饰 齐宣王", "医生", "警察"} {
		if !doubanActorNameUsable(vicetkDoubanCelebrity{Name: "张三", Character: role}) {
			t.Fatalf("real role %q", role)
		}
	}
}

func TestDoubanPublicSearchLiveFixture(t *testing.T) {
	path := os.Getenv("DOUBAN_SEARCH_FIXTURE")
	if path == "" {
		t.Skip("optional live fixture")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id, ok := vicetkDoubanParseSearch(f, "齐丑无艳", "2018", "tv")
	if !ok || id != "30162758" {
		t.Fatalf("live search parse got %q %v", id, ok)
	}
}

func TestDoubanPublicSearchStrictMatch(t *testing.T) {
	row := func(id, name, year, kind string) string {
		return `<div class="result"><h3><span>[` + kind + `]</span><a href="https://www.douban.com/link2/?url=https%3A%2F%2Fmovie.douban.com%2Fsubject%2F` + id + `%2F">` + name + ` </a></h3><span class="subject-cast">原名:` + name + ` / 导演 / ` + year + `</span></div>`
	}
	good := row("30162758", "齐丑无艳", "2018", "电视剧")
	for _, tt := range []struct{ name, body, year, kind, want string }{
		{"original", good + row("35295483", "齐丑无艳之破镜重圆", "2022", "电视剧"), "2018", "tv", "30162758"},
		{"wrong year", good, "2022", "tv", ""},
		{"wrong type", good, "2018", "movie", ""},
		{"missing year", good, "", "tv", ""},
		{"ambiguous", good + row("99999", "齐丑无艳", "2018", "电视剧"), "2018", "tv", ""},
		{"untrusted host", strings.ReplaceAll(good, "movie.douban.com", "evil.example"), "2018", "tv", ""},
		{"challenge", `<form>验证</form>`, "2018", "tv", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, ok := vicetkDoubanParseSearch(strings.NewReader(tt.body), "齐丑无艳", tt.year, tt.kind)
			if id != tt.want || ok != (tt.want != "") {
				t.Fatalf("got %q %v, want %q", id, ok, tt.want)
			}
		})
	}
}

func TestDoubanRequestQueryContract(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	extra := url.Values{"q": {"齐丑无艳"}, "count": {"3"}}
	q := vicetkDoubanQuery("/search/movie", extra, now)
	if q.Get("apikey") != vicetkDoubanKey || q.Has("apiKey") {
		t.Fatal("frodo requires the lowercase apikey parameter")
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	if q.Get("_ts") != ts || q.Get("_sig") != vicetkDoubanSig("/api/v2/search/movie", ts) {
		t.Fatal("signature must use the full API path and Unix seconds")
	}
	q.Set("q", "changed")
	if extra.Get("q") != "齐丑无艳" {
		t.Fatal("query construction mutated caller parameters")
	}
}

// TestVicetkDoubanSig 签名与 ETK handler/douban.py 同款算法（HMAC-SHA1 + base64）
func TestVicetkDoubanSig(t *testing.T) {
	sig := vicetkDoubanSig("/movie/1292052/celebrities", "20261127")
	if len(sig) == 0 {
		t.Fatal("空签名")
	}
	// 同输入同输出（确定性）
	if vicetkDoubanSig("/movie/1292052/celebrities", "20261127") != sig {
		t.Error("签名不确定")
	}
	// 路径变化签名变化
	if vicetkDoubanSig("/tv/1292052/celebrities", "20261127") == sig {
		t.Error("路径变化签名未变")
	}
}

// TestVicetkMergeDoubanCast ETK select_best_role 语义：
// 豆瓣中文角色 > 已有中文（不覆盖 AI 译）> 英文原文
func TestVicetkMergeDoubanCast(t *testing.T) {
	actors := []nfoActor{
		{Name: "雷佳音", Role: "Su Jianming"}, // 英文角色 → 换豆瓣中文
		{Name: "于和伟", Role: "李志田"},         // 已有中文（AI 译）→ 保留
		{Name: "孙艺洲", Role: "David"},       // 豆瓣也查不到角色 → 不动
		{Name: "张国立", Role: "郑刚"},          // 豆瓣无此人键 → 不动
	}
	douban := map[string]string{
		"雷佳音": "苏见明",
		"于和伟": "李志田",
		"孙艺洲": "",
	}
	vicetkMergeDoubanCast(actors, douban)
	if actors[0].Role != "苏见明" {
		t.Errorf("英文角色应换豆瓣中文，得到 %q", actors[0].Role)
	}
	if actors[1].Role != "李志田" {
		t.Errorf("已有中文不应被覆盖，得到 %q", actors[1].Role)
	}
	if actors[2].Role != "David" {
		t.Errorf("豆瓣空角色应保持原文，得到 %q", actors[2].Role)
	}
	if actors[3].Role != "郑刚" {
		t.Errorf("豆瓣无此人应不动，得到 %q", actors[3].Role)
	}
}

// TestVicetkMergeDoubanCastEmpty 空数据零改动
func TestVicetkMergeDoubanCastEmpty(t *testing.T) {
	actors := []nfoActor{{Name: "A", Role: "X"}}
	vicetkMergeDoubanCast(actors, nil)
	vicetkMergeDoubanCast(nil, map[string]string{"A": "乙"})
	if actors[0].Role != "X" {
		t.Error("空豆瓣数据不应改动")
	}
}

// TestVicetkCleanDoubanRole 剥「饰 / 配音」前缀
func TestVicetkCleanDoubanRole(t *testing.T) {
	cases := map[string]string{
		"饰 Dastan": "Dastan",
		"配音 樱桃小丸子": "樱桃小丸子",
		"苏见明":      "苏见明",
		" 饰  李志田 ": "李志田",
	}
	for in, want := range cases {
		if got := vicetkCleanDoubanRole(in); got != want {
			t.Errorf("clean(%q)=%q 期望 %q", in, got, want)
		}
	}
}

func TestDoubanSeasonAdditions(t *testing.T) {
	base := []vicetkDoubanCelebrity{{Name: "原剧演员", Character: "原角色"}}
	season := []vicetkDoubanCelebrity{{Name: "原剧演员", Character: "续作角色"}, {Name: "续作演员", Character: "新角色"}, {Name: "无关演员"}}
	listed := []embyPersonRef{{Name: "原剧演员"}, {Name: "续作演员"}}
	got := doubanSeasonAdditions(base, season, listed)
	if len(got) != 1 || got[0].Name != "续作演员" {
		t.Fatalf("unexpected additions: %+v", got)
	}
	combined := append(append(base, got...), got...)
	if _, ok := vicetkMatchDouban(combined, "续作演员"); ok {
		t.Fatal("ambiguous season match accepted")
	}
}
