package api

import (
	"strings"
	"testing"
	"time"
)

// TestDeleteCardOf 片名 / 年份 / Tmdb 从目录名标签里取（Emby 的 Folder 删除事件 ProviderIds 为空）
func TestDeleteMovieCaptionHasCountryAndGenres(t *testing.T) {
	text := tgDeleteCaptionHTML(deleteCard{Title: "测试", Kind: "电影", Countries: []string{"韩国"}, Genres: []string{"悬疑", "恐怖"}})
	if !strings.Contains(text, "韩国，电影，悬疑、恐怖") {
		t.Fatal(text)
	}
}

func TestDeleteCardOf(t *testing.T) {
	payload := map[string]interface{}{
		"Item": map[string]interface{}{
			"Name":           "入侵华尔街 (2013) {tmdb=184125}",
			"Type":           "Folder",
			"ProviderIds":    map[string]interface{}{},
			"ProductionYear": 0,
		},
	}
	c := deleteCardOf("入侵华尔街 (2013) {tmdb=184125}", "Folder",
		"/mnt/share1/ESrtm/电影/动作-惊险/入侵华尔街 (2013) {tmdb=184125}", payload)
	if c == nil {
		t.Fatal("应构造出卡片")
	}
	if c.Title != "入侵华尔街 (2013)" {
		t.Fatalf("片名应剥掉 {tmdb=} 标签: %q", c.Title)
	}
	if c.Year != "2013" {
		t.Fatalf("年份: %q", c.Year)
	}
	if c.Tmdb != 184125 {
		t.Fatalf("Tmdb: %d", c.Tmdb)
	}
	if c.headline() != "入侵华尔街 (2013)" {
		t.Fatalf("年份不应重复: %q", c.headline())
	}
	// 名字里没年份时用 ProductionYear 补
	c2 := deleteCardOf("某片 {tmdb=1}", "Movie", "", map[string]interface{}{
		"Item": map[string]interface{}{"ProductionYear": float64(1999)},
	})
	if c2.Year != "1999" || c2.Kind != "电影" {
		t.Fatalf("ProductionYear/类型: %+v", c2)
	}
}

func TestNotificationTmdbFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		item map[string]interface{}
		want int
	}{
		{"路径标签", map[string]interface{}{"Path": "/电影/影片 (2013) {tmdb=184125}/影片.mkv"}, 184125},
		{"Windows 剧集路径", map[string]interface{}{"Path": `D:\剧集\某剧 {tmdb=123}\Season 01\S01E01.strm`}, 123},
		{"小写编号", map[string]interface{}{"ProviderIds": map[string]interface{}{"tmdb": "184125"}}, 184125},
		{"数字编号", map[string]interface{}{"ProviderIds": map[string]interface{}{"TMDB": float64(184125)}}, 184125},
		{"载荷优先", map[string]interface{}{"ProviderIds": map[string]interface{}{"Tmdb": "7"}, "Path": "/影片 {tmdb=8}/影片.mkv"}, 7},
		{"没有编号", map[string]interface{}{"Path": "/电影/2025/影片.mkv"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := embyItemTmdbID(tc.item); got != tc.want {
				t.Fatalf("编号=%d，期望 %d", got, tc.want)
			}
		})
	}
	c := deleteCardOf("影片", "Movie", "/电影/影片 (2013) {tmdb=184125}/影片.mkv", nil)
	if c == nil || c.Tmdb != 184125 {
		t.Fatalf("删除事件应从路径补编号: %+v", c)
	}
}

// TestTgDeleteCaptionHTML 删除成功斜体无粗体；类型/时间/剧情三行；不带入库的状态词
func TestTgDeleteCaptionHTML(t *testing.T) {
	c := deleteCard{
		Title: "入侵华尔街 (2013)", Year: "2013", Kind: "电影", Tmdb: 184125,
		Overview: strings.Repeat("剧情", 150),
		Note:     panDeleteNoteText,
		At:       time.Date(2026, 12, 5, 20, 52, 36, 0, time.Local),
	}
	s := tgDeleteCaptionHTML(c)
	if !strings.Contains(s, "🎬 <b>入侵华尔街 (2013)</b>  🗑️ <i>删除成功</i>") {
		t.Fatalf("标题行: %q", s)
	}
	if strings.Contains(s, "<b>入侵华尔街 (2013) 🗑️ 删除成功</b>") ||
		strings.Contains(s, "<b>删除成功") {
		t.Fatalf("删除成功不应粗体: %q", s)
	}
	if !strings.Contains(s, "🏷 <b>类型</b>: 电影") {
		t.Fatalf("类型行: %q", s)
	}
	if !strings.Contains(s, "⏰ <b>时间</b>: <code>2026/12/05 20:52:36</code>") {
		t.Fatalf("时间行: %q", s)
	}
	if !strings.Contains(s, panDeleteNoteText) {
		t.Fatalf("说明行: %q", s)
	}
	// 剧情前空一行（与入库卡片同版式）
	if !strings.Contains(s, "\n\n📝 <b>剧情</b>") {
		t.Fatalf("剧情前应有一个空行: %q", s)
	}
	idx := strings.Index(s, "📝 <b>剧情</b>: ")
	if idx < 0 {
		t.Fatalf("剧情行: %q", s)
	}
	if n := len([]rune(s[idx+len("📝 <b>剧情</b>: "):])); n > 200+len([]rune(panDeleteNoteText))+8 {
		t.Fatalf("剧情未截断: %d", n)
	}
	// 剧集图标
	if s2 := tgDeleteCaptionHTML(deleteCard{Title: "某剧", Kind: "剧集"}); !strings.HasPrefix(s2, "📺") {
		t.Fatalf("剧集图标: %q", s2)
	}
}

// TestEmbyItemExtrasFromPayload 载荷自带 Genres/People/Overview 时不该再发回查请求
func TestEmbyItemExtrasFromPayload(t *testing.T) {
	item := map[string]interface{}{
		"Id":             "2848",
		"ProviderIds":    map[string]interface{}{"Tmdb": "10671"},
		"Genres":         []interface{}{"剧情", "惊悚"},
		"Overview":       "机场危机",
		"ProductionYear": float64(1970),
		"People": []interface{}{
			map[string]interface{}{"Name": "伯顿·兰开斯特", "Type": "Actor"},
			map[string]interface{}{"Name": "某导演", "Type": "Director"},
			map[string]interface{}{"Name": "达娜·温特", "Type": "Actor"},
		},
	}
	x := embyItemExtras(item)
	if x.Tmdb != 10671 {
		t.Fatalf("Tmdb: %d", x.Tmdb)
	}
	if len(x.Genres) != 2 || x.Genres[0] != "剧情" {
		t.Fatalf("类型: %v", x.Genres)
	}
	if len(x.Actors) != 2 || x.Actors[0] != "伯顿·兰开斯特" {
		t.Fatalf("主演（只收 Actor，跳过导演）: %v", x.Actors)
	}
	if x.Overview != "机场危机" {
		t.Fatalf("剧情: %q", x.Overview)
	}
}
