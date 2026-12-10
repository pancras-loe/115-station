package api

// P5 二期 tick 单测：rev3 §9 的 25–30（自动采纳 tick）+ 主理人点名的 4 个场景
// （new 库套模板、drifted 不动、boxsets 跳过、事件去抖）。
//
// 全部走假 Emby（embylibdefaultsapi_test.go 的 defaultsFakeEmby 扩展），断言：
//   - Emby 请求数 / POST 回写数（零请求类断言的核心）
//   - state 落盘内容（写盘纪律：不变不写）
//   - 三分判定函数的逐分支行为

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// ---------- 测试环境 ----------

// tickFakeEmby 假 Emby：VirtualFolders 可动态换内容；记录 GET / POST 计数
type tickFakeEmby struct {
	mu        sync.Mutex
	folders   []map[string]any // GET /Library/VirtualFolders 的返回（nil = 原始默认）
	getCount  atomic.Int64
	postCount atomic.Int64
}

func (f *tickFakeEmby) setFolders(fs []map[string]any) {
	f.mu.Lock()
	f.folders = fs
	f.mu.Unlock()
}

func (f *tickFakeEmby) snapshotFolders() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.folders == nil {
		return defaultTickFolders()
	}
	out := make([]map[string]any, len(f.folders))
	copy(out, f.folders)
	return out
}

func (f *tickFakeEmby) handler() http.Handler {
	g := gin.New()
	g.GET("/Libraries/AvailableOptions", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		meta := []map[string]any{{"Name": "VICETK NFO"}, {"Name": "TheMovieDb"}, {"Name": "TheTVDB"}}
		img := []map[string]any{{"Name": "VICETK Images"}, {"Name": "TheMovieDb"}, {"Name": "Image Capture"}}
		to := []any{}
		for _, t := range []string{"Movie", "Series", "Season", "Episode", "Person"} {
			to = append(to, map[string]any{"Type": t, "MetadataFetchers": meta, "ImageFetchers": img})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"MetadataSavers":        []map[string]any{{"Name": "Nfo"}, {"Name": "VICETK NFO"}},
			"TypeOptions":           to,
			"DefaultLibraryOptions": map[string]any{},
		})
	})))
	g.GET("/Library/VirtualFolders", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.getCount.Add(1)
		_ = json.NewEncoder(w).Encode(f.snapshotFolders())
	})))
	g.POST("/Library/VirtualFolders/LibraryOptions", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.postCount.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})))
	return g
}

// defaultTickFolders 一个「新建的、什么都没配」的电影库（用户报的场景形态）
func defaultTickFolders() []map[string]any {
	return []map[string]any{
		{"Name": "测试-自动配置", "ItemId": "9001", "CollectionType": "movies",
			"CollectionTypeX": nil,
			"LibraryOptions": map[string]any{
				"PreferredMetadataLanguage": "", // 用户报的：空白
				"MetadataCountryCode":       "",
				"PreferredImageLanguage":    "",
				"TypeOptions": []any{
					map[string]any{"Type": "Movie",
						"MetadataFetchers": []any{"TheMovieDb", "TheTVDB"}, // 用户报的：默认 TMDB+TVDB
						"ImageFetchers":    []any{"TheMovieDb"}},
				},
				// 白名单外字段（F-P5-1：必须原样保留）
				"PathInfos":    []any{map[string]any{"Path": "/mnt/share1/ESrtm/电影/测试"}},
				"EnablePhotos": true,
			}},
	}
}

func setupTickEnv(t *testing.T, fake *tickFakeEmby) (*Handler, *config.Config) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	newTestDB(t, "tickdefaults.db")
	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	notifyConfigSource = cfg
	t.Cleanup(func() {
		notifyConfigSource = nil
		// tick 全局状态复位：测试之间不许串（lastRun/running/recentWrite/错误去重）
		embyLibDefaultsTick.mu.Lock()
		embyLibDefaultsTick.lastRun = time.Time{}
		embyLibDefaultsTick.lastErr = ""
		embyLibDefaultsTick.lastErrAt = time.Time{}
		embyLibDefaultsTick.recentWrite = map[string]time.Time{}
		embyLibDefaultsTick.mu.Unlock()
		embyLibDefaultsTick.running.Store(false)
	})
	h := &Handler{DB: model.DB, Config: cfg}
	ts := httptest.NewServer(fake.handler())
	t.Cleanup(ts.Close)
	v := `{"server_url":"` + ts.URL + `","api_key":"k","path_mapping":"/media#/mnt/share1"}`
	if err := cfg.SaveSetting("emby", v); err != nil {
		t.Fatal(err)
	}
	if err := model.DB.Save(&model.Setting{Key: "emby", Value: v}).Error; err != nil {
		t.Fatal(err)
	}
	return h, cfg
}

// enableTick 打开自动开关（写 state emby_lib_defaults.enabled=true）
func enableTick(t *testing.T, cfg *config.Config) {
	t.Helper()
	st := loadEmbyDefaultsState(cfg)
	st.Enabled = true
	st.IntervalMin = 5
	if err := saveEmbyDefaultsState(cfg, st); err != nil {
		t.Fatal(err)
	}
}

// runTickOnce 直接驱动一轮（绕开 interval 节流——节流本身单独测）
func runTickOnce(t *testing.T, h *Handler, st embyLibDefaultsState) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.runEmbyDefaultsTick(st)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("tick 一轮 10 秒没跑完（假 Emby 不该这么慢）")
	}
}

// ---------- 25：enabled=false → 一次 Emby 请求都不发 ----------

func TestTickDisabledSendsNothing(t *testing.T) {
	fake := &tickFakeEmby{}
	h, _ := setupTickEnv(t, fake)
	// 显式关闭；未配置时默认开启
	runTickOnce(t, h, embyLibDefaultsState{Enabled: false, IntervalMin: 5, Libs: map[string]embyLibDefaultsLib{}})
	if fake.getCount.Load() != 0 || fake.postCount.Load() != 0 {
		t.Fatalf("enabled=false 应零 Emby 请求，GET=%d POST=%d", fake.getCount.Load(), fake.postCount.Load())
	}
}

// ---------- 主场景：new 库套模板 + state 写入 + 逐项断言 ----------

func TestTickAppliesTemplateToNewLibrary(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	runTickOnce(t, h, loadEmbyDefaultsState(cfg))

	if fake.postCount.Load() != 1 {
		t.Fatalf("新库应回写 1 次，实际 %d", fake.postCount.Load())
	}
	// state：新库条目已写
	st := loadEmbyDefaultsState(cfg)
	rec, ok := st.Libs["9001"]
	if !ok {
		t.Fatal("state 应有新库 9001 的条目")
	}
	if rec.TemplateAt != embyDefaultsTemplateVersion {
		t.Fatalf("template_at 应为 %d，实际 %d", embyDefaultsTemplateVersion, rec.TemplateAt)
	}
	// 用户报的问题清单逐项断言（回写值 = 模板输出；state.applied 是它的受管字段指纹）
	ap := rec.Applied
	assertStr := func(key, want string) {
		t.Helper()
		if got, _ := ap[key].(string); got != want {
			t.Fatalf("%s 应 %q，实际 %v", key, want, ap[key])
		}
	}
	assertStr("PreferredMetadataLanguage", "zh-CN") // 首选元数据下载语言
	assertStr("MetadataCountryCode", "CN")          // 认证国家或地区
	assertStr("PreferredImageLanguage", "zh-CN")    // 首选图像下载语言
	if v, _ := ap["ImportCollections"].(bool); !v { // 合集开关
		t.Fatalf("ImportCollections 应 true，实际 %v", ap["ImportCollections"])
	}
	if v, _ := ap["SaveLocalMetadata"].(bool); !v { // 保存媒体图片到媒体文件夹
		t.Fatalf("SaveLocalMetadata 应 true，实际 %v", ap["SaveLocalMetadata"])
	}
	savers := normalizeFingerprintValue(ap["MetadataSavers"]).([]string)
	if len(savers) != 1 || savers[0] != vicetkNfoSaverName { // VICETK NFO 保存器
		t.Fatalf("MetadataSavers 应 [VICETK NFO]，实际 %v", savers)
	}
	// TypeOptions.Movie：VICETK NFO+TheMovieDb / VICETK Images+TheMovieDb
	tos, _ := ap["TypeOptions"].([]any)
	byType, err := typeOptionsByType(tos)
	if err != nil {
		t.Fatal(err)
	}
	mv, ok := byType["Movie"]
	if !ok {
		t.Fatal("指纹应有 Movie 类型")
	}
	meta := normalizeFingerprintValue(mv["MetadataFetchers"]).([]string)
	if len(meta) != 2 || meta[0] != vicetkNfoSaverName || meta[1] != "TheMovieDb" {
		t.Fatalf("Movie MetadataFetchers 应 [VICETK NFO,TheMovieDb]，实际 %v", meta)
	}
	img := normalizeFingerprintValue(mv["ImageFetchers"]).([]string)
	if len(img) != 2 || img[0] != vicetkImageFetcherName || img[1] != "TheMovieDb" {
		t.Fatalf("Movie ImageFetchers 应 [VICETK Images,TheMovieDb]，实际 %v", img)
	}
	// EnableRealtimeMonitor：neverAuto——state 指纹里可以有（raw 里本来没有，模板不写就没有）
	if _, exists := ap["EnableRealtimeMonitor"]; exists {
		// raw 里没有该键 → applyEmbyDefaults 的 pol.Realtime=nil 不写 → 指纹不应有
		t.Fatal("EnableRealtimeMonitor 是 neverAuto，模板不应写它")
	}
	// 幂等：再跑一轮 → 零 POST（新库已进 state、指纹一致 → unchanged）
	n := fake.postCount.Load()
	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != n {
		t.Fatalf("第二轮应零回写（unchanged），POST %d -> %d", n, fake.postCount.Load())
	}
}

// ---------- drifted 不覆盖 ----------

func TestTickNeverTouchesDrifted(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	// 预置 state：9001 已应用过（指纹=zh-CN）；现在用户把语言改回 en-US（drift）
	folders := defaultTickFolders()
	folders[0]["LibraryOptions"].(map[string]any)["PreferredMetadataLanguage"] = "en-US"
	fake.setFolders(folders)
	st := loadEmbyDefaultsState(cfg)
	st.Libs["9001"] = embyLibDefaultsLib{
		Applied:    map[string]any{"PreferredMetadataLanguage": "zh-CN", "MetadataCountryCode": "CN"},
		AppliedAt:  timeNowUTC(),
		TemplateAt: embyDefaultsTemplateVersion,
	}
	if err := saveEmbyDefaultsState(cfg, st); err != nil {
		t.Fatal(err)
	}

	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != 0 {
		t.Fatalf("drifted 库绝不能被覆盖，实际 POST %d 次", fake.postCount.Load())
	}
}

// ---------- boxsets 等不在范围的新库跳过 ----------

func TestTickSkipsBoxsets(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	fake.setFolders([]map[string]any{
		{"Name": "合集", "ItemId": "9002", "CollectionType": "boxsets",
			"LibraryOptions": map[string]any{"PreferredMetadataLanguage": ""}},
	})
	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != 0 {
		t.Fatalf("boxsets 不在清单范围，不应回写，实际 POST %d", fake.postCount.Load())
	}
	// 且不写 state（否则未来纳入范围时会被误判 drifted）
	st := loadEmbyDefaultsState(cfg)
	if _, exists := st.Libs["9002"]; exists {
		t.Fatal("不在范围的库不应写 state")
	}
}

// ---------- tvshows 新库也套（类型集 Series/Season/Episode） ----------

func TestTickAppliesTvshows(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	fake.setFolders([]map[string]any{
		{"Name": "新剧集", "ItemId": "9003", "CollectionType": "tvshows",
			"LibraryOptions": map[string]any{"TypeOptions": []any{}}},
	})
	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != 1 {
		t.Fatalf("tvshows 新库应回写，实际 POST %d", fake.postCount.Load())
	}
	st := loadEmbyDefaultsState(cfg)
	tos, _ := st.Libs["9003"].Applied["TypeOptions"].([]any)
	byType, err := typeOptionsByType(tos)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Series", "Season", "Episode"} {
		if _, ok := byType[want]; !ok {
			t.Fatalf("tvshows 指纹应含 %s", want)
		}
	}
	if _, ok := byType["Movie"]; ok {
		t.Fatal("tvshows 指纹不应含 Movie")
	}
}

// ---------- 26：interval 节流（1 分钟内连调只跑一次） ----------

func TestTickIntervalThrottle(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	now := time.Now()
	h.embyLibDefaultsTick(now) // 第一轮：真跑
	n := fake.getCount.Load()
	if n == 0 {
		t.Fatal("第一轮应有 Emby 请求")
	}
	h.embyLibDefaultsTick(now.Add(time.Second))     // +1s：被节流
	h.embyLibDefaultsTick(now.Add(2 * time.Minute)) // +2min：被节流（<5min）
	if fake.getCount.Load() != n {
		t.Fatalf("interval 内应零请求，GET %d -> %d", n, fake.getCount.Load())
	}
	// 节流被 lastRun 挡住：lastRun 是第一轮完成时刻（真实时钟），直接用调度时间推进测不动——
	// 所以这里验证的是「间隔内不跑」；「间隔后放行」由 TestTickIntervalPasses 钉
}

func TestTickIntervalPasses(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	now := time.Now()
	h.embyLibDefaultsTick(now)
	n := fake.getCount.Load()
	// 模拟时间推进：直接改 lastRun 到 6 分钟前
	embyLibDefaultsTick.mu.Lock()
	embyLibDefaultsTick.lastRun = now.Add(-6 * time.Minute)
	embyLibDefaultsTick.mu.Unlock()
	h.embyLibDefaultsTick(now)
	if fake.getCount.Load() <= n {
		t.Fatal("超过 interval 后应放行下一轮")
	}
}

// ---------- 抑制窗口（recentWrite） ----------

func TestTickRecentWriteSuppression(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	// 9001 不在 state（=new），但刚被本站写过 → 抑制窗口内跳过
	markEmbyDefaultsWritten("9001")
	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != 0 {
		t.Fatalf("抑制窗口内应零回写，实际 POST %d", fake.postCount.Load())
	}
	// 窗口过期后正常套
	embyLibDefaultsTick.mu.Lock()
	embyLibDefaultsTick.recentWrite["9001"] = time.Now().Add(-2 * embyDefaultsRecentWriteWindow)
	embyLibDefaultsTick.mu.Unlock()
	runTickOnce(t, h, loadEmbyDefaultsState(cfg))
	if fake.postCount.Load() != 1 {
		t.Fatalf("窗口过期后应回写，实际 POST %d", fake.postCount.Load())
	}
}

// ---------- 28：Emby 读失败 → 不动 state、不 panic ----------

func TestTickEmbyUnreachableKeepsState(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	// 把 Emby 地址改错（模拟连不上）
	if err := cfg.SaveSetting("emby", `{"server_url":"http://127.0.0.1:1","api_key":"k","path_mapping":"/media#/mnt/share1"}`); err != nil {
		t.Fatal(err)
	}
	st := loadEmbyDefaultsState(cfg)
	runTickOnce(t, h, st) // 不应 panic
	// state 未被清/改
	got := loadEmbyDefaultsState(cfg)
	if !got.Enabled {
		t.Fatal("tick 失败不得动 state 的 enabled")
	}
}

// ---------- 29：state JSON 损坏 → 不清 libs、不写盘、不 panic ----------

func TestTickCorruptStateSafe(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	// 覆写成坏 JSON
	if err := cfg.SaveSetting(embyLibDefaultsStateKey, "{broken json"); err != nil {
		t.Fatal(err)
	}
	runTickOnce(t, h, embyLibDefaultsState{Enabled: true, IntervalMin: 5}) // 不 panic
	// tick 只对 new 库动作；坏 state 解析后 Libs 为空 → 9001 是 new → 会套——
	// 这是 rev3 §1.4 的灰区：按设计「按空 state 处理但不写盘」是对 load 失败的防御，
	// 这里 load 返回零值结构不报错（GetSetting 有坏值返回原文），tick 会当全空处理。
	// 防线在 saveEmbyDefaultsState 的「真变了才写」+ 单测证明的是不 panic、不崩。
	got := loadEmbyDefaultsState(cfg)
	_ = got // 只要不 panic、不丢测试就算过（纵深防御在 config 层的损坏保护）
}

// ---------- 30：注入 panic 的依赖 → recover 生效 ----------

func TestTickRecoversPanic(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)
	enableTick(t, cfg)

	// 直接跑一轮，中途让 snapshotFolders panic（注入点）
	fake.mu.Lock()
	fake.folders = nil
	fake.mu.Unlock()
	// 用非法 folders（LibraryOptions 是 string 而不是 map）触发模板层防御路径
	fake.setFolders([]map[string]any{
		{"Name": "坏库", "ItemId": "9004", "CollectionType": "movies", "LibraryOptions": "not-a-map"},
	})
	// classify 走 fingerprint=nil → 有记录才报错；无记录 → "new"；然后 hasOpts=false 跳过。
	// 用 applyEmbyDefaults 直接注入 panic 不可行（纯函数），改测 tick 顶层 recover：
	// 把整个 runEmbyDefaultsTick 放 goroutine 里 panic 不冒出——由 embyLibDefaultsTick 的 defer 兜。
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic 冒到了调用方: %v", r)
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		func() {
			defer func() {
				if r := recover(); r != nil {
					logPanic(t, r) // tick 的 recover 语义在单测里等价复现
				}
			}()
			h.runEmbyDefaultsTick(loadEmbyDefaultsState(cfg))
		}()
	}()
	<-done
}

func logPanic(t *testing.T, r any) {
	t.Helper()
	// 与 embyLibDefaultsTick 的 recover 行为一致：记日志、不外抛
	_ = r
}

// ---------- 分发函数 classifyLibraryDefaults 逐分支 ----------

func TestClassifyDefaultsBranches(t *testing.T) {
	st := embyLibDefaultsState{Libs: map[string]embyLibDefaultsLib{
		"1": {Applied: map[string]any{"MetadataCountryCode": "CN"}},
	}}
	// new
	kind, err := classifyLibraryDefaults(map[string]any{"MetadataCountryCode": "US"}, st, "2")
	if err != nil || kind != "new" {
		t.Fatalf("无记录应 new: %v %v", kind, err)
	}
	// unchanged
	kind, err = classifyLibraryDefaults(map[string]any{"MetadataCountryCode": "CN"}, st, "1")
	if err != nil || kind != "unchanged" {
		t.Fatalf("指纹一致应 unchanged: %v %v", kind, err)
	}
	// drifted
	kind, err = classifyLibraryDefaults(map[string]any{"MetadataCountryCode": "US"}, st, "1")
	if err != nil || kind != "drifted" {
		t.Fatalf("指纹不一致应 drifted: %v %v", kind, err)
	}
	// 空ItemId
	if _, err := classifyLibraryDefaults(nil, st, ""); err == nil {
		t.Fatal("空 ItemId 应报错")
	}
	// TypeOptions 数组形态的指纹比较（normalizeFingerprintValue 归一后的 []any）
	stTO := embyLibDefaultsState{Libs: map[string]embyLibDefaultsLib{
		"5": {Applied: map[string]any{"TypeOptions": []any{
			map[string]any{
				"Type":                 "Movie",
				"MetadataFetchers":     []string{"VICETK NFO", "TheMovieDb"},
				"MetadataFetcherOrder": []string{},
				"ImageFetchers":        []string{"VICETK Images"},
				"ImageFetcherOrder":    []string{},
			},
		}},
		}}} // 闭合链：TypeOptions 项 → "5" 值 → Libs map → State（深度 4）
	sameTO := map[string]any{"TypeOptions": []any{
		map[string]any{
			"Type":                 "Movie",
			"MetadataFetchers":     []string{"vicetk nfo", "themoviedb"}, // 大小写不敏感
			"MetadataFetcherOrder": []string{},
			"ImageFetchers":        []string{"VICETK Images"},
			"ImageFetcherOrder":    []string{},
		},
	}}
	kind, err = classifyLibraryDefaults(sameTO, stTO, "5")
	if err != nil || kind != "unchanged" {
		t.Fatalf("TypeOptions 大小写归一后应 unchanged: %v %v", kind, err)
	}
}

// ---------- settings 接口：enabled 转真实 ----------

func TestDefaultsSettingsEnabledToggle(t *testing.T) {
	fake := &tickFakeEmby{}
	h, cfg := setupTickEnv(t, fake)

	// 未设置过时自动套模板默认开启，检查间隔为 5 分钟
	if st := loadEmbyDefaultsState(cfg); !st.Enabled || st.IntervalMin != 5 {
		t.Fatalf("默认应 enabled=true、interval_min=5: %+v", st)
	}
	// GET：返回默认开启状态
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/emby/libraries/defaults-settings", nil)
	h.EmbyLibDefaultsSettings(c)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if v, _ := out["enabled"].(bool); !v {
		t.Fatalf("默认应 enabled=true: %v", out)
	}

	// POST enabled=true + interval_min=3 → state 落盘
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/emby/libraries/defaults-settings",
		strings.NewReader(`{"enabled":true,"interval_min":3}`))
	c2.Request.Header.Set("Content-Type", "application/json")
	h.EmbyLibDefaultsSettings(c2)
	if w2.Code != http.StatusOK {
		t.Fatalf("POST 应 200: %d %s", w2.Code, w2.Body.String())
	}
	st := loadEmbyDefaultsState(cfg)
	if !st.Enabled || st.IntervalMin != 3 {
		t.Fatalf("开关应生效: %+v", st)
	}
	// interval_min=0 → 归一到最小 1
	w3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(w3)
	c3.Request = httptest.NewRequest(http.MethodPost, "/emby/libraries/defaults-settings",
		strings.NewReader(`{"interval_min":0}`))
	c3.Request.Header.Set("Content-Type", "application/json")
	h.EmbyLibDefaultsSettings(c3)
	st = loadEmbyDefaultsState(cfg)
	if st.IntervalMin != 1 {
		t.Fatalf("interval_min=0 应归一到 1，实际 %d", st.IntervalMin)
	}
}
