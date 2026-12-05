package api

import "testing"

// TestFilterCoverLibs 增量模式下媒体库海报只推命中库 + 合集（用户 2026-12-05 要求）
func TestFilterCoverLibs(t *testing.T) {
	libs := []coverLib{
		{Name: "电影", ItemID: "1", Locations: []string{"/mnt/share1/ESrtm/电影"}, CollectionType: "movies"},
		{Name: "中文电视剧", ItemID: "2", Locations: []string{"/mnt/share1/ESrtm/中文电视剧"}, CollectionType: "tvshows"},
		{Name: "动漫电影", ItemID: "3", Locations: []string{"/mnt/share1/ESrtm/动漫电影"}, CollectionType: "movies"},
		{Name: "合集", ItemID: "4", Locations: nil, CollectionType: "boxsets"},
	}
	// 变动的是一部电影：只命中「电影」+ 合集
	picked, box := filterCoverLibs(libs, []string{"/mnt/share1/ESrtm/电影/动作-惊险/入侵华尔街 (2013)"})
	if !box {
		t.Fatal("合集库应被标记为需要一并刷新")
	}
	got := map[string]bool{}
	for _, l := range picked {
		got[l.Name] = true
	}
	if !got["电影"] || !got["合集"] || got["中文电视剧"] || got["动漫电影"] {
		t.Fatalf("命中范围不对: %v", got)
	}
	// 空变动 = 全量（手动/定时全量照画）
	all, _ := filterCoverLibs(libs, nil)
	if len(all) != len(libs) {
		t.Fatalf("空变动应全量: %d", len(all))
	}
	// 变动路径不在任何库内：只剩合集（它不按目录挂），调用方据此报路径映射问题
	only, _ := filterCoverLibs(libs, []string{"/mnt/other/x"})
	if len(only) != 1 || only[0].Name != "合集" {
		t.Fatalf("库外路径应只留合集: %v", only)
	}
}

// TestPickRefreshLibs 库级刷新同样只刷命中库；空轮次一个都不刷
func TestPickRefreshLibs(t *testing.T) {
	libs := []embyMediaFolder{
		{ID: "1", Name: "电影", Locations: []string{"/mnt/share1/ESrtm/电影"}},
		{ID: "2", Name: "动漫连番", Locations: []string{"/mnt/share1/ESrtm/动漫连番"}},
		{ID: "3", Name: "合集", Locations: nil},
	}
	if got, note := pickRefreshLibs(libs, nil); len(got) != 0 {
		t.Fatalf("无变动时不该刷任何库: %v（%s）", got, note)
	}
	picked, note := pickRefreshLibs(libs, []string{"/mnt/share1/ESrtm/动漫连番/葬送的芙莉莲/S01"})
	want := map[string]bool{"动漫连番": true, "合集": true}
	if len(picked) != 2 {
		t.Fatalf("命中库数不对: %v（%s）", picked, note)
	}
	for _, l := range picked {
		if !want[l.Name] {
			t.Fatalf("不该刷《%s》", l.Name)
		}
	}
	// 库根本身就是变动点（整库搬迁）也算命中
	picked, _ = pickRefreshLibs(libs, []string{"/mnt/share1/ESrtm/电影"})
	if len(picked) != 2 {
		t.Fatalf("库根变动应命中该库 + 合集: %v", picked)
	}
}

// TestShallowPaths 变动路径先去重、再去掉被上层覆盖的
func TestShallowPaths(t *testing.T) {
	got := shallowPaths([]string{
		"/mnt/a/剧/X/S01/E01.strm",
		"/mnt/a/剧/X",
		"/mnt/a/剧/X/S02/E01.strm",
		"/mnt/a/剧/Y",
		"/mnt/a/剧/X/",
		"",
	})
	if len(got) != 2 || got[0] != "/mnt/a/剧/X" || got[1] != "/mnt/a/剧/Y" {
		t.Fatalf("最浅路径归并不对: %v", got)
	}
}

// TestMapChangedEmbyPaths 变动路径必须先换算成 Emby 视角再比库根。
//
// 本站写 STRM 用容器内 /media/ESrtm/…，Emby 的 Locations 是宿主机 /mnt/share1/ESrtm/…；
// 不换算的话 pickRefreshLibs / filterCoverLibs 一个库都命中不了，收窄就退化成「什么都不刷」。
// 这是 2026-12-05 现场最容易踩的一处口径错位，锁在测试里
func TestMapChangedEmbyPaths(t *testing.T) {
	cfg := embyRefreshCfg{PathMapping: "/media/ESrtm#/mnt/share1/ESrtm"}
	local := []string{
		"/media/ESrtm/电影/动作-惊险/入侵华尔街 (2013)",
		"/media/ESrtm/中文电视剧/三体/Season 1",
	}
	got := mapChangedEmbyPaths(cfg, local)
	want := []string{
		"/mnt/share1/ESrtm/电影/动作-惊险/入侵华尔街 (2013)",
		"/mnt/share1/ESrtm/中文电视剧/三体/Season 1",
	}
	if len(got) != len(want) {
		t.Fatalf("换算条数不对: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条换算错: got=%s want=%s", i, got[i], want[i])
		}
	}
	// 换算后的路径确实能命中媒体库（换算没做对时这条会失败）
	libs := []embyMediaFolder{
		{ID: "1", Name: "电影", Locations: []string{"/mnt/share1/ESrtm/电影"}},
		{ID: "2", Name: "中文电视剧", Locations: []string{"/mnt/share1/ESrtm/中文电视剧"}},
		{ID: "3", Name: "动漫连番", Locations: []string{"/mnt/share1/ESrtm/动漫连番"}},
	}
	picked, note := pickRefreshLibs(libs, got)
	if len(picked) != 2 {
		t.Fatalf("换算后应命中 2 个库: %v（%s）", picked, note)
	}
	for _, l := range picked {
		if l.Name == "动漫连番" {
			t.Fatalf("不该刷《动漫连番》")
		}
	}
	// 没配映射就原样返回：宁可比不上由调用方回退全量，也不要在这里瞎猜
	raw := mapChangedEmbyPaths(embyRefreshCfg{}, local)
	if len(raw) != len(local) || raw[0] != local[0] {
		t.Fatalf("无映射时应原样返回: %v", raw)
	}
}
