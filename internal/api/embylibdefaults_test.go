package api

// P5 一期单测：规格 §7 的 rev3 27 条裁剪版 + 新增 N-1~N-4。
//
// 守的核心纪律：
//   F-P5-1 map[string]any 纪律——白名单外字段（含嵌套）一个都不能丢（N-3 是
//          「64 字段清空」事故的回归测试）
//   delta 矩阵——fetcher 数组按 Link 2.0 改写，任何数组不含 Image Capture（N-1）
//   F-P5-4 门槛——Provider 未注册 400 零回写（N-2）
//   verify——回读比对受管字段（N-4）

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// mkAvail 造一份 avail（可按需删 VICETK 名字，测门槛）
func mkAvail(withVicetk bool) *embyAvailOpts {
	av := &embyAvailOpts{
		MetadataSavers: []embyOptInfo{
			{Name: "Nfo", DefaultEnabled: false},
			{Name: "VICETK NFO", DefaultEnabled: false},
		},
		DefaultLibraryOptions: map[string]any{"EnablePhotos": true},
	}
	meta := []embyOptInfo{
		{Name: "TheMovieDb", DefaultEnabled: true},
		{Name: "TheTVDB", DefaultEnabled: false},
		{Name: "The Open Movie Database", DefaultEnabled: false},
	}
	if withVicetk {
		meta = append([]embyOptInfo{{Name: "VICETK NFO"}}, meta...)
	}
	img := []embyOptInfo{
		{Name: "TheMovieDb", DefaultEnabled: true},
		{Name: "Image Capture", DefaultEnabled: false},
	}
	if withVicetk {
		img = append([]embyOptInfo{{Name: "VICETK Images"}}, img...)
	}
	for _, t := range []string{"Movie", "Series", "Season", "Episode", "Person"} {
		av.TypeOptions = append(av.TypeOptions, struct {
			Type                string          `json:"Type"`
			MetadataFetchers    []embyOptInfo   `json:"MetadataFetchers"`
			ImageFetchers       []embyOptInfo   `json:"ImageFetchers"`
			DefaultImageOptions json.RawMessage `json:"DefaultImageOptions"`
		}{Type: t, MetadataFetchers: meta, ImageFetchers: img})
	}
	return av
}

// mkCur 造一份存量库 LibraryOptions：受管字段全是「错的」+ 30 个白名单外字段（N-3）
func mkCur() map[string]any {
	out := map[string]any{
		"PreferredMetadataLanguage":    "en-US", // 错
		"MetadataCountryCode":          "US",
		"EnableEmbeddedTitles":         true,
		"ImportCollections":            false,
		"EnableAdultMetadata":          true,
		"DownloadImagesInAdvance":      true,
		"AutoGenerateChapters":         false,
		"EnableChapterImageExtraction": true,
		"EnableRealtimeMonitor":        true,
		"DisabledLocalMetadataReaders": []any{"VICETK NFO", "Nfo"}, // 两个读取器都被禁了
		"MetadataSavers":               []any{"Nfo"},
		"SaveLocalMetadata":            false,
		"TypeOptions":                  []any{},
		// ---- 白名单外字段（F-P5-1：必须原样保留）----
		"PathInfos":                              []any{map[string]any{"Path": "/mnt/share1/x"}},
		"ContentType":                            "movies",
		"EnablePhotos":                           true,
		"MinResumePct":                           5.0,
		"MaxResumePct":                           90.0,
		"MinResumeDurationSeconds":               300.0,
		"MinCollectionItems":                     3.0,
		"AutomaticRefreshIntervalDays":           0.0,
		"PlaceholderMetadataRefreshIntervalDays": 0.0,
		"EnableMultiVersionByFiles":              false,
		"EnableMultiVersionByMetadata":           false,
		"EnableMultiPartItems":                   true,
		"IgnoreHiddenFiles":                      false,
		"IgnoreFileExtensions":                   true,
		"SampleIgnoreSize":                       100.0,
		"EnableArchiveMediaFiles":                false,
		"CollapseSingleItemFolders":              false,
		"ForceCollapseSingleItemFolders":         false,
		"EnableAutomaticSeriesGrouping":          true,
		"ShareEmbeddedMusicAlbumImages":          false,
		"EnableAudioResume":                      true,
		"CacheImages":                            false,
		"SaveMetadataHidden":                     false,
		"SaveLocalThumbnailSets":                 true,
		"LocalMetadataReaderOrder":               []any{"Nfo"},
		"IntroDetectionFingerprintLength":        60.0,
		"ThumbnailImagesIntervalSeconds":         10.0,
		"SkipSubtitlesIfEmbeddedMetadataExists":  true,
		"SaveSubtitlesWithMedia":                 true,
		"PreferNonstandardArtistsTag":            false,
		"EnableEmbeddedIssueTitles":              false,
		"AutoDetectBoxSeries":                    true,
		"EnableAudioVbr":                         false,
	}
	// Person TypeOptions（不在受管类型集，必须原样保留）
	out["TypeOptions"] = []any{
		map[string]any{"Type": "Person", "MetadataFetchers": []any{"TheMovieDb"}, "ImageOptions": []any{map[string]any{"Limit": 10.0}}},
		map[string]any{"Type": "Movie", "MetadataFetchers": []any{"TheTVDB"}, "ImageFetchers": []any{"TheMovieDb", "Image Capture"},
			"ImageOptions": []any{map[string]any{"Limit": 8.0, "Primary": 1.0}}},
		map[string]any{"Type": "Series", "MetadataFetchers": []any{"TheMovieDb"}, "ImageFetchers": []any{"TheMovieDb", "Image Capture"},
			"ImageOptions": []any{map[string]any{"Limit": 5.0}}},
	}
	return out
}

// ---------- applyEmbyDefaults 1–8 ----------

// 1：G1 顶层字段按矩阵改（取几个代表 + 全量在 N-1）
func TestApplyDefaultsTopLevelFields(t *testing.T) {
	out, _, _ := applyEmbyDefaults(mkCur(), "movies", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	if out["PreferredMetadataLanguage"] != "zh-CN" {
		t.Fatalf("语言应为 zh-CN: %v", out["PreferredMetadataLanguage"])
	}
	if out["EnableEmbeddedTitles"] != false || out["EnableAdultMetadata"] != false {
		t.Fatalf("开关字段应被纠正")
	}
	if out["ImportCollections"] != true {
		t.Fatalf("ImportCollections 应为 true")
	}
	if out["AutoGenerateChapters"] != true {
		t.Fatalf("AutoGenerateChapters 应为 true")
	}
	if v, ok := out["AutoGenerateChapterIntervalMinutes"]; !ok || v != 5 {
		t.Fatalf("缺失的 ChapterInterval 应补 5: %v", v)
	}
}

// 2：幂等——对已达标输出再跑一遍 fields 为空
// （Trickplay 两键是 Jellyfin 兼容写、不参与 diff：Emby 回读恒 None，若计入 fields
//  就永远不幂等——收官窗口实测后修正的语义）
func TestApplyDefaultsIdempotent(t *testing.T) {
	av := mkAvail(true)
	once, _, _ := applyEmbyDefaults(mkCur(), "movies", "station", av, embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	_, fields2, _ := applyEmbyDefaults(once, "movies", "station", av, embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	if len(fields2) != 0 {
		t.Fatalf("幂等再跑 fields 应为空，实际 %v", fields2)
	}
	if once["EnableTrickplayImageExtraction"] != false {
		t.Fatal("Trickplay 仍应写出 false（Jellyfin 兼容）")
	}
}

// 3：白名单外字段原样保留（F-P5-1 核心；与 N-3 互补的浅层快测）
func TestApplyDefaultsPreservesForeignFields(t *testing.T) {
	cur := mkCur()
	out, _, _ := applyEmbyDefaults(cur, "movies", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	if out["PathInfos"] == nil {
		t.Fatal("PathInfos 不能丢")
	}
	if out["ContentType"] != "movies" {
		t.Fatal("ContentType 不能丢")
	}
	if out["MinResumePct"] != 5.0 {
		t.Fatalf("MinResumePct 应保留: %v", out["MinResumePct"])
	}
}

// 4：Person TypeOptions 原样保留（不在受管类型集）
func TestApplyDefaultsKeepsPersonTypeOptions(t *testing.T) {
	out, _, _ := applyEmbyDefaults(mkCur(), "mixed", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	tos, _ := out["TypeOptions"].([]any)
	for _, item := range tos {
		m := item.(map[string]any)
		if m["Type"] == "Person" {
			// 原样：fetchers 不动
			if mf, _ := m["MetadataFetchers"].([]any); len(mf) != 1 || mf[0] != "TheMovieDb" {
				t.Fatalf("Person 的 fetchers 被动了: %v", m["MetadataFetchers"])
			}
			return
		}
	}
	t.Fatal("Person TypeOptions 丢了")
}

// 5：movies 库只出 Movie 类型（Series/Season/Episode 不新增）
func TestApplyDefaultsMoviesScope(t *testing.T) {
	cur := mkCur()
	// 去掉 Series 让库里只有 Person+Movie
	cur["TypeOptions"] = []any{
		map[string]any{"Type": "Person", "MetadataFetchers": []any{}},
		map[string]any{"Type": "Movie", "MetadataFetchers": []any{"TheMovieDb"}},
	}
	out, _, _ := applyEmbyDefaults(cur, "movies", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	tos, _ := out["TypeOptions"].([]any)
	for _, item := range tos {
		m := item.(map[string]any)
		if m["Type"] == "Series" || m["Type"] == "Season" || m["Type"] == "Episode" {
			t.Fatalf("movies 库不该新增 %v", m["Type"])
		}
	}
}

// 6：collection_type 空归一 mixed（四种类型都写）
func TestApplyDefaultsMixedScope(t *testing.T) {
	out, _, _ := applyEmbyDefaults(map[string]any{"TypeOptions": []any{}}, "", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	tos, _ := out["TypeOptions"].([]any)
	if len(tos) != 4 {
		t.Fatalf("mixed 应 4 类型，实际 %d", len(tos))
	}
}

// 7：G2s 保存器组（MetadataSavers=[VICETK NFO]、SaveLocalMetadata=true、剔除禁用读取器）
func TestApplyDefaultsSavers(t *testing.T) {
	out, fields, _ := applyEmbyDefaults(mkCur(), "movies", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	savers := strListAny(out["MetadataSavers"])
	if len(savers) != 1 || savers[0] != "VICETK NFO" {
		t.Fatalf("MetadataSavers 应只开 VICETK NFO: %v", savers)
	}
	if out["SaveLocalMetadata"] != true {
		t.Fatal("SaveLocalMetadata 应为 true")
	}
	readers := strListAny(out["DisabledLocalMetadataReaders"])
	for _, r := range readers {
		if strings.EqualFold(r, "Nfo") || strings.EqualFold(r, "VICETK NFO") {
			t.Fatalf("禁用读取器里不该再有 Nfo/VICETK NFO: %v", readers)
		}
	}
	found := false
	for _, f := range fields {
		if f == "MetadataSavers" || f == "SaveLocalMetadata" || f == "DisabledLocalMetadataReaders" {
			found = true
		}
	}
	if !found {
		t.Fatalf("fields 应包含保存器组变化: %v", fields)
	}
}

// 8：Realtime=nil 输出不含该键——一期定死这个语义并断言（批量默认不动它，裁决 2）
func TestApplyDefaultsRealtimeNilNotWritten(t *testing.T) {
	out, _, _ := applyEmbyDefaults(map[string]any{}, "movies", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	if _, ok := out["EnableRealtimeMonitor"]; ok {
		t.Fatal("Realtime=nil 时不该写 EnableRealtimeMonitor")
	}
	rt := true
	out2, _, _ := applyEmbyDefaults(map[string]any{}, "movies", "station", mkAvail(true),
		embyDefaultsPolicy{Realtime: &rt, SaveSavers: true, Fetchers: true})
	if out2["EnableRealtimeMonitor"] != true {
		t.Fatal("Realtime=&true 时应写 true")
	}
}

// ---------- mergeEmbyTypeOptions 9–12 ----------

// 9：合并保 ImageOptions（受管字段重写、ImageOptions 逐字节不变）
func TestMergeTypeOptionsKeepsImageOptions(t *testing.T) {
	cur := []any{map[string]any{
		"Type": "Movie", "MetadataFetchers": []any{"TheTVDB"},
		"ImageFetchers": []any{"TheMovieDb", "Image Capture"},
		"ImageOptions":  []any{map[string]any{"Limit": 8.0, "Primary": 1.0}},
	}}
	out, _, _ := mergeEmbyTypeOptions(cur, []string{"Movie"}, mkAvail(true), true)
	m := out[0].(map[string]any)
	imgOptJSON, _ := json.Marshal(m["ImageOptions"])
	want, _ := json.Marshal([]any{map[string]any{"Limit": 8.0, "Primary": 1.0}})
	if string(imgOptJSON) != string(want) {
		t.Fatalf("ImageOptions 应逐字节不变: %s", imgOptJSON)
	}
}

// 10：fetcher 白名单重写（delta 后值）
func TestMergeTypeOptionsFetcherWhitelist(t *testing.T) {
	cur := []any{map[string]any{"Type": "Episode", "MetadataFetchers": []any{"TheMovieDb"},
		"ImageFetchers": []any{"TheMovieDb", "Image Capture"}}}
	out, _, _ := mergeEmbyTypeOptions(cur, []string{"Episode"}, mkAvail(true), true)
	m := out[0].(map[string]any)
	if got := strListAny(m["MetadataFetchers"]); !reflect.DeepEqual(got, []string{"VICETK NFO", "TheMovieDb"}) {
		t.Fatalf("Episode M 应 [VICETK NFO,TheMovieDb]: %v", got)
	}
	if got := strListAny(m["ImageFetchers"]); !reflect.DeepEqual(got, []string{"VICETK Images", "TheMovieDb"}) {
		t.Fatalf("Episode I 应 [VICETK Images,TheMovieDb]（去 Image Capture）: %v", got)
	}
}

// 11：avail 里没有的名字不硬写、记 warn（F-P5-2）
func TestMergeTypeOptionsSkipsUnregistered(t *testing.T) {
	av := mkAvail(false) // 没删干净的情况由门槛拦；这里删 VICETK NFO 保存器之外，fetcher 里也删掉
	av = mkAvail(false)
	// 手动把 fetcher 里的 VICETK NFO 也去掉
	for i := range av.TypeOptions {
		var nm []embyOptInfo
		for _, f := range av.TypeOptions[i].MetadataFetchers {
			if f.Name != "VICETK NFO" {
				nm = append(nm, f)
			}
		}
		av.TypeOptions[i].MetadataFetchers = nm
	}
	cur := []any{map[string]any{"Type": "Movie", "MetadataFetchers": []any{}}}
	out, _, warns := mergeEmbyTypeOptions(cur, []string{"Movie"}, av, true)
	m := out[0].(map[string]any)
	if got := strListAny(m["MetadataFetchers"]); strSliceEqualFold(got, []string{"VICETK NFO"}) {
		t.Fatalf("不存在的名字不该写进去: %v", got)
	}
	found := false
	for _, w := range warns {
		if strings.Contains(w, "VICETK NFO") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 warn 提示缺失名字: %v", warns)
	}
}

// 12：movies 库塞 Series 类型集不崩（类型集裁剪在前）
func TestMergeTypeOptionsMoviesIgnoresSeries(t *testing.T) {
	cur := []any{map[string]any{"Type": "Series", "MetadataFetchers": []any{}}}
	out, _, _ := mergeEmbyTypeOptions(cur, []string{"Movie"}, mkAvail(true), true)
	for _, item := range out {
		m := item.(map[string]any)
		if m["Type"] == "Series" {
			if _, changed := m["ImageFetchers"]; changed {
				t.Fatal("movies 类型集里的 Series 不该被改")
			}
		}
	}
}

// ---------- embyOrderFetchers 13–15 ----------

// 13：清单启用项在前 + 原 order 剩余 + avail 剩余
func TestOrderFetchersComposition(t *testing.T) {
	on := []string{"VICETK NFO", "TheMovieDb"}
	curOrder := []string{"TheMovieDb", "TheTVDB"}
	avail := []embyOptInfo{{Name: "TheMovieDb"}, {Name: "TheTVDB"}, {Name: "The Open Movie Database"}}
	got := embyOrderFetchers(on, curOrder, avail)
	want := []string{"VICETK NFO", "TheMovieDb", "TheTVDB", "The Open Movie Database"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order 应 %v，实际 %v", want, got)
	}
}

// 14：去重忽略大小写与空格
func TestOrderFetchersDedup(t *testing.T) {
	got := embyOrderFetchers([]string{"VICETK NFO"}, []string{"  vicetk nfo ", "TheMovieDb"}, nil)
	if len(got) != 2 {
		t.Fatalf("应去重: %v", got)
	}
}

// 15：nil 输入安全
func TestOrderFetchersNilSafety(t *testing.T) {
	got := embyOrderFetchers(nil, nil, nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("nil 输入应返回空数组: %v", got)
	}
}

// ---------- N-1：delta 矩阵逐值断言 ----------

func TestNDeltaMatrix(t *testing.T) {
	for _, typ := range []string{"Movie", "Series", "Season", "Episode"} {
		meta, img := embyTypeDesired(typ)
		wantM := []string{"VICETK NFO", "TheMovieDb"}
		wantI := []string{"VICETK Images", "TheMovieDb"}
		if !reflect.DeepEqual(meta, wantM) {
			t.Fatalf("%s M 应 %v: %v", typ, wantM, meta)
		}
		if !reflect.DeepEqual(img, wantI) {
			t.Fatalf("%s I 应 %v: %v", typ, wantI, img)
		}
		for _, f := range append(append([]string{}, meta...), img...) {
			if strings.Contains(f, "Image Capture") {
				t.Fatalf("delta 矩阵里不该有 Image Capture: %s %v", typ, f)
			}
		}
		if meta[0] != vicetkNfoSaverName {
			t.Fatalf("%s VICETK NFO 应在 TheMovieDb 之前", typ)
		}
		if img[0] != vicetkImageFetcherName {
			t.Fatalf("%s VICETK Images 应在 TheMovieDb 之前", typ)
		}
	}
}

// ---------- N-4：verify 回读 ----------

func TestNVerifyDetectsWrongValue(t *testing.T) {
	av := mkAvail(true)
	good, _, _ := applyEmbyDefaults(mkCur(), "movies", "station", av,
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	// 模拟 Emby 拒收：把一个受管字段改回错值
	bad := map[string]any{}
	for k, v := range good {
		bad[k] = v
	}
	// 深拷贝 TypeOptions：浅拷贝会与 good 共享内部 map，改 bad 的行会把 good 一起改掉
	badTO, _ := json.Marshal(good["TypeOptions"])
	var toCopy []any
	_ = json.Unmarshal(badTO, &toCopy)
	bad["TypeOptions"] = toCopy
	bad["EnableEmbeddedTitles"] = true // 目标 false
	for _, item := range toCopy {
		m := item.(map[string]any)
		if m["Type"] == "Movie" {
			m["MetadataFetchers"] = []any{"TheMovieDb"} // 目标含 VICETK NFO
		}
	}
	verify := verifyLibrary("测试库", "2752", bad, "movies", av, embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	failFields := 0
	sawTitle := false
	sawMeta := false
	for _, v := range verify {
		if v.Status == "FAIL" {
			failFields++
			if v.Field == "EnableEmbeddedTitles" {
				sawTitle = true
				if v.Expected != false || v.Actual != true {
					t.Fatalf("FAIL 应带 expected/actual: %+v", v)
				}
			}
			if v.Field == "TypeOptions.Movie.MetadataFetchers" {
				sawMeta = true
			}
		}
	}
	if !sawTitle || !sawMeta || failFields < 2 {
		t.Fatalf("verify 应报出被改错的字段（title=%v meta=%v fail=%d）", sawTitle, sawMeta, failFields)
	}
	// 好值全 PASS
	goodVerify := verifyLibrary("测试库", "2752", good, "movies", av, embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	for _, v := range goodVerify {
		if v.Status != "PASS" {
			t.Fatalf("好值应全 PASS: %+v", v)
		}
	}
}

// ---------- N-3：map[string]any 纪律（「64 字段清空」事故回归） ----------

func TestNForeignFieldsSurvive(t *testing.T) {
	cur := mkCur()
	// 统计白名单外键
	foreign := map[string]any{}
	for k, v := range cur {
		if !embyDefaultsTopKeys()[k] && k != "TypeOptions" {
			foreign[k] = v
		}
	}
	out, _, _ := applyEmbyDefaults(cur, "mixed", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	// 输出键集合 ⊇ 输入键集合（受管键只会被替换不会消失；白名单外键必须全在）
	for k := range cur {
		if _, ok := out[k]; !ok {
			t.Fatalf("输入键 %s 在输出里丢了", k)
		}
	}
	// 非受管字段 deep-equal（含嵌套 PathInfos / TypeOptions.ImageOptions）
	for k, want := range foreign {
		gotJSON, _ := json.Marshal(out[k])
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("白名单外字段 %s 被动了:\n got %s\nwant %s", k, gotJSON, wantJSON)
		}
	}
	// Person/ImageOptions 嵌套
	tos, _ := out["TypeOptions"].([]any)
	for _, item := range tos {
		m := item.(map[string]any)
		if m["Type"] == "Movie" {
			io, _ := json.Marshal(m["ImageOptions"])
			if !strings.Contains(string(io), `"Limit":8`) {
				t.Fatalf("Movie ImageOptions 应原样: %s", io)
			}
		}
	}
}

// ---------- N-2 的 handler 侧（门槛 400 零回写）由 httptest 覆盖；此处补指纹函数 ----------

func TestNFingerprintOnlyManagedFields(t *testing.T) {
	opts, _, _ := applyEmbyDefaults(mkCur(), "mixed", "station", mkAvail(true),
		embyDefaultsPolicy{SaveSavers: true, Fetchers: true})
	fp := appliedFingerprint(opts)
	// 只含受管键
	for k := range fp {
		if k != "TypeOptions" && !embyDefaultsTopKeys()[k] {
			t.Fatalf("指纹混入非受管键 %s", k)
		}
	}
	// PathInfos 等绝不出现
	if _, ok := fp["PathInfos"]; ok {
		t.Fatal("指纹不该含 PathInfos")
	}
	// TypeOptions 只含受管类型且只含 4 个 fetcher 字段
	tos, _ := fp["TypeOptions"].([]any)
	for _, item := range tos {
		m := item.(map[string]any)
		if !embyTypeSet[m["Type"].(string)] {
			t.Fatalf("指纹 TypeOptions 混入非受管类型 %v", m["Type"])
		}
		if len(m) != 5 {
			t.Fatalf("指纹 TypeOptions 项应只含 Type+4 fetcher 字段，实际 %d 个键", len(m))
		}
	}
}

// ---------- state：一期落库 ----------

func TestStateRoundTrip(t *testing.T) {
	env := setupEventsEnv(t) // 复用事件通道测试的 cfg 环境
	st := embyLibDefaultsState{Enabled: false, IntervalMin: 5, TemplateVersion: 2,
		Libs: map[string]embyLibDefaultsLib{"2752": {Applied: map[string]any{"MetadataCountryCode": "CN"},
			AppliedAt: timeNowUTC(), TemplateAt: 2}}}
	if err := saveEmbyDefaultsState(env.cfg, st); err != nil {
		t.Fatal(err)
	}
	got := loadEmbyDefaultsState(env.cfg)
	if got.TemplateVersion != 2 || len(got.Libs) != 1 || got.Libs["2752"].TemplateAt != 2 {
		t.Fatalf("state 读写不一致: %+v", got)
	}
	if got.Enabled {
		t.Fatal("构造时给的 Enabled=false 读回来不应对变成 true")
	}
	// 二期 tick 三分判定已落地（embylibdefaultstick.go）：
	// 有记录 + 指纹一致 → unchanged；这里的 state 与 mkCur 指纹不一致 → drifted。
	// new / 指纹相等的用例在 embylibdefaultstick_test.go 里逐条钉死
	if kind, err := classifyLibraryDefaults(map[string]any{"MetadataCountryCode": "US"}, got, "2752"); err != nil || kind != "drifted" {
		t.Fatalf("指纹不一致应 drifted: %v %v", kind, err)
	}
	// 幂等写：同内容不重复写
	if err := saveEmbyDefaultsState(env.cfg, st); err != nil {
		t.Fatal(err)
	}
}

// ---------- embyLibScopeType 处理范围 ----------

func TestScopeTypeDecision(t *testing.T) {
	if embyLibScopeType("movies") != "movies" || embyLibScopeType("tvshows") != "tvshows" || embyLibScopeType("") != "" {
		t.Fatal("影视类型应在范围内")
	}
	if embyLibScopeType("boxsets") != "" || embyLibScopeType("playlists") != "" {
		t.Fatal("boxsets/playlists 应不在范围")
	}
	if embyLibScopeType(" Movies ") != "movies" {
		t.Fatal("应 trim+lower")
	}
}
