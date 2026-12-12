package api

import "testing"

// ==================== 入库卡片按「季」聚合 ====================
//
// 现场事故（2026-12-05）：一整季《异人之下》（40 集）入库，TG 连推 42 张卡片，
// 标题全是单集名（「楚岚意外觉醒体内婴儿」）。用户要求：
// 一张卡 = 一部剧的一季，标题带季名，集数写成一季的范围。

func TestSeasonLabelCN(t *testing.T) {
	cases := map[int]string{
		1: "第一季", 2: "第二季", 9: "第九季", 10: "第十季",
		11: "第十一季", 20: "第二十季", 21: "第21季", 0: "",
	}
	for n, want := range cases {
		if got := seasonLabelCN(n); got != want {
			t.Fatalf("seasonLabelCN(%d) = %q，期望 %q", n, got, want)
		}
	}
}

func TestEpSpanLabel(t *testing.T) {
	cases := []struct {
		name string
		eps  []int
		want string
	}{
		{"单集", []int{7}, "E07"},
		{"连续一季", seqInts(1, 27), "E01-E27"},
		{"断两段", []int{1, 2, 3, 7}, "E01-E03,E07"},
		{"重复与乱序照样合并", []int{3, 1, 2, 2}, "E01-E03"},
		{"洞太多只报总数", []int{1, 3, 5, 7, 9, 11}, "共 6 集"},
		{"空", nil, ""},
	}
	for _, c := range cases {
		if got := epSpanLabel(c.eps); got != c.want {
			t.Fatalf("%s：实得 %q，期望 %q", c.name, got, c.want)
		}
	}
}

func seqInts(from, to int) []int {
	out := make([]int, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

// 剧集按「剧 + 季」成卡：同一季的多集并成一张，第二季另起一张。
// 改造前 mergeKey 只按片名，而单集事件的标题是单集名 —— 每集都是新键，40 集 40 张
func TestMediaNotifSeasonMergeKey(t *testing.T) {
	s1a := mediaNotifEntry{Title: "异人之下", Kind: "剧集", Season: 1, Eps: []int{1}}
	s1b := mediaNotifEntry{Title: "异人之下", Kind: "剧集", Season: 1, Eps: []int{2}}
	s2 := mediaNotifEntry{Title: "异人之下", Kind: "剧集", Season: 2, Eps: []int{1}}
	series := mediaNotifEntry{Title: "异人之下", Kind: "剧集"} // Emby 的 Series 事件

	if s1a.mergeKey() != s1b.mergeKey() {
		t.Fatalf("同一季应合并，实得 %q / %q", s1a.mergeKey(), s1b.mergeKey())
	}
	if s1a.mergeKey() == s2.mergeKey() {
		t.Fatal("两季不能并成一张卡")
	}
	if series.mergeKey() == s1a.mergeKey() {
		t.Fatal("剧级条目不占季卡的键（它要并进季卡）")
	}
	// 电影不受影响
	if (mediaNotifEntry{Title: "某片", Year: "2020", Kind: "电影"}).mergeKey() != "mv:某片|2020" {
		t.Fatal("电影的合并键被改坏了")
	}
}

// formatSeasonEpisodes 按季格式化集数范围
func TestFormatSeasonEpisodes(t *testing.T) {
	e := mediaNotifEntry{
		Title: "异人之下", Year: "2023", Kind: "剧集", Season: 1,
		Eps: seqInts(1, 27),
	}
	e.formatSeasonEpisodes()
	if e.Episodes != "S01E01-E27" {
		t.Fatalf("期望 S01E01-E27，实得 %q", e.Episodes)
	}
	e2 := mediaNotifEntry{Title: "异人之下", Kind: "剧集", Season: 2, Eps: seqInts(1, 13)}
	e2.formatSeasonEpisodes()
	if e2.Episodes != "S02E01-E13" {
		t.Fatalf("期望 S02E01-E13，实得 %q", e2.Episodes)
	}
}

// 从 STRM 路径反推剧名/季/集：Emby 的 Episode 事件常缺 SeriesName，
// 退成单集名就是「一集一卡」的直接原因
func TestParseEpFromStrmPath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want epInfo
	}{
		{
			"季目录 + SxxExx",
			"/media/ESrtm/中文电视剧/大陆TV/异人之下(2023){tmdb=225941}/异人之下(2023).S02/异人之下(2023).S02E13.2160P.国语.中字.strm",
			epInfo{Series: "异人之下", Year: "2023", Season: 2, Ep: 13},
		},
		{
			"Season 1 目录",
			"/media/ESrtm/电视剧/某剧 (2021)/Season 1/某剧.S01E07.WEB-DL.strm",
			epInfo{Series: "某剧", Year: "2021", Season: 1, Ep: 7},
		},
		{
			"中文季目录 + 只有集号的文件",
			"/media/ESrtm/电视剧/某剧(2018)/第二季/E05.mkv",
			epInfo{Series: "某剧", Year: "2018", Season: 2, Ep: 5},
		},
		{
			"没有季目录（集号写了季）",
			"/media/ESrtm/电视剧/某剧(2018)/某剧.S03E01.strm",
			epInfo{Series: "某剧", Year: "2018", Season: 3, Ep: 1},
		},
		{
			// 现场（2026-12-05《异人之下》）：第二季的季目录叫「决战！碧游村」，
			// 跟剧名完全不同 —— 季目录只能提供季号，剧名必须取它上一级
			"季目录名与剧名不同",
			"/media/ESrtm/中文电视剧/大陆TV/异人之下(2023){tmdb=225941}/决战！碧游村(2025).S02/决战！碧游村(2025).S02E07.WEB1080P.Mandarin.CHS.strm",
			epInfo{Series: "异人之下", Year: "2023", Season: 2, Ep: 7},
		},
	}
	for _, c := range cases {
		got := parseEpFromStrmPath(c.path)
		if got.Series != c.want.Series || got.Season != c.want.Season || got.Ep != c.want.Ep {
			t.Fatalf("%s：实得 %+v，期望 %+v", c.name, got, c.want)
		}
		if c.want.Year != "" && got.Year != c.want.Year {
			t.Fatalf("%s：年份实得 %q，期望 %q", c.name, got.Year, c.want.Year)
		}
	}
}
