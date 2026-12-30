package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoleHelpers(t *testing.T) {
	if !roleAbbreviation("FBI") || !roleAbbreviation("CIA") || !roleAbbreviation("AI") {
		t.Fatal("2-5 位纯大写缩写应识别为缩写")
	}
	if roleAbbreviation("A") || roleAbbreviation("ABCDEF") || roleAbbreviation("Forrest") || roleAbbreviation("F.B.I") {
		t.Fatal("非 2-5 位纯大写字母不应识别为缩写")
	}
	if roleNeedsTranslate("FBI", "") {
		t.Fatal("大写缩写不应送 AI 翻译")
	}
	if roleNeedsTranslate("阿甘", "") {
		t.Fatal("已含汉字不应送 AI 翻译")
	}
	if roleNeedsTranslate("1234", "") || roleNeedsTranslate("...", "") {
		t.Fatal("纯数字/符号不应送 AI 翻译")
	}
	if !roleNeedsTranslate("Forrest Gump", "") {
		t.Fatal("英文角色名应送 AI 翻译")
	}
	if got := applyRolePrefix("阿甘", "饰 "); got != "饰 阿甘" {
		t.Fatalf("got %q, want %q", got, "饰 阿甘")
	}
	if got := applyRolePrefix("饰 阿甘", "饰 "); got != "饰 阿甘" {
		t.Fatalf("已有前缀不应重复添加: got %q", got)
	}
	if got := applyRolePrefix("FBI", "饰 "); got != "饰 FBI" {
		t.Fatalf("缩写也应按前缀展示: got %q", got)
	}
}

func TestNormalizePersonFillRolePrefix(t *testing.T) {
	c := normalizePersonFillCfg(personFillCfg{RolePrefix: "  饰 "})
	if c.RolePrefix != "饰 " {
		t.Fatalf("应保留末尾单空格: got %q", c.RolePrefix)
	}
	c2 := normalizePersonFillCfg(personFillCfg{RolePrefix: "   "})
	if c2.RolePrefix != "" {
		t.Fatalf("纯空白应清空: got %q", c2.RolePrefix)
	}
	c3 := normalizePersonFillCfg(personFillCfg{RolePrefix: "一二三四五六七八九十"})
	if len([]rune(c3.RolePrefix)) != 8 {
		t.Fatalf("超长前缀应截断至 8 字: got %q", c3.RolePrefix)
	}
}

func TestTranslateRolesBatchAndCache(t *testing.T) {
	newTestDB(t, "person-role-cache.db")

	oldCfg, oldChat := personAICfgHook, personAIChatHook
	t.Cleanup(func() { personAICfgHook, personAIChatHook = oldCfg, oldChat })

	calls := 0
	personAICfgHook = func() *aiRecognizeCfg {
		return &aiRecognizeCfg{URL: "http://mock", Model: "test-model"}
	}
	personAIChatHook = func(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, error) {
		calls++
		return "```json\n{\"Forrest Gump\":\"阿甘\",\"Jenny Curran\":\"珍妮·庫蘭\",\"Unknown\":\"\"}\n```", nil
	}

	r := &personRunner{cfg: personFillCfg{RoleTranslate: true}}
	got := r.translateRolesBatchAI("阿甘正传", []string{"Forrest Gump", "Jenny Curran", "FBI", "Unknown"})
	if calls != 1 {
		t.Fatalf("首次应调用 AI 1 次，实际 %d", calls)
	}
	if got["Forrest Gump"] != "阿甘" || got["Jenny Curran"] != "珍妮·库兰" {
		t.Fatalf("翻译或繁转简结果不符: %+v", got)
	}
	if _, ok := got["Unknown"]; ok {
		t.Fatalf("未翻出的词条不应进入结果: %+v", got)
	}

	// 第二次应全部命中缓存或退避，不再请求 AI
	got2 := r.translateRolesBatchAI("阿甘正传", []string{"Forrest Gump", "Jenny Curran", "Unknown"})
	if calls != 1 {
		t.Fatalf("二次调用应走缓存与退避，不应再请求 AI，实际 calls=%d", calls)
	}
	if got2["Forrest Gump"] != "阿甘" || got2["Jenny Curran"] != "珍妮·库兰" {
		t.Fatalf("缓存读取不符: %+v", got2)
	}
}

func TestPersonNameAIFallback(t *testing.T) {
	newTestDB(t, "person-name-ai.db")

	oldCfg, oldChat := personAICfgHook, personAIChatHook
	t.Cleanup(func() { personAICfgHook, personAIChatHook = oldCfg, oldChat })

	calls := 0
	personAICfgHook = func() *aiRecognizeCfg {
		return &aiRecognizeCfg{URL: "http://mock", Model: "test-model"}
	}
	personAIChatHook = func(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, error) {
		calls++
		return `{"zh":"凱文·史派西"}`, nil
	}

	var mu sync.Mutex
	updated := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "p1", "Name": "Kevin Spacey", "ProviderIds": map[string]any{}},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/Persons":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		case req.Method == http.MethodPost && req.URL.Path == "/Items/p1":
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			updated["p1"] = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	r := &personRunner{
		cfg:     personFillCfg{ZhName: true, ZhNameAI: true, Types: []string{"actor"}},
		base:    srv.URL,
		key:     "k",
		credits: map[string]*titleCredits{},
	}
	// 无 TMDB ID 的人物应走 AI 兜底翻译并更新 Emby
	res := r.handle(embyTitleItem{ID: "m1", Name: "七宗罪", Type: "Movie"}, embyPersonRef{ID: "p1", Name: "Kevin Spacey", Type: "Actor"})
	if res.Renamed != "凯文·史派西" || res.State != "" {
		t.Fatalf("期望 AI 兜底改名为凯文·史派西，实际 %+v", res)
	}
	mu.Lock()
	gotName := updated["p1"]["Name"]
	mu.Unlock()
	if gotName != "凯文·史派西" {
		t.Fatalf("Emby 写回名字不符: %v", gotName)
	}
	if calls != 1 {
		t.Fatalf("期望 AI 调用 1 次，实际 %d", calls)
	}
}

func TestSyncTitleRolesPreservesMediaStreams(t *testing.T) {
	newTestDB(t, "person-role-emby.db")

	oldCfg, oldChat := personAICfgHook, personAIChatHook
	t.Cleanup(func() { personAICfgHook, personAIChatHook = oldCfg, oldChat })

	personAICfgHook = func() *aiRecognizeCfg {
		return &aiRecognizeCfg{URL: "http://mock", Model: "test-model"}
	}
	personAIChatHook = func(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, error) {
		return `{"Forrest Gump":"阿甘","Walter White":"沃尔特·怀特"}`, nil
	}

	var mu sync.Mutex
	posted := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/Users/Query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "u1", "Policy": map[string]any{"IsAdministrator": true, "IsDisabled": false}},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/Items":
			// 剧集子条目列表（只查 People，不含 MediaStreams）
			_ = json.NewEncoder(w).Encode(map[string]any{
				"TotalRecordCount": 1,
				"Items": []map[string]any{
					{
						"Id":   "ep1",
						"Name": "S01E01",
						"People": []map[string]any{
							{"Id": "p2", "Name": "Bryan Cranston", "Type": "Actor", "Role": "Walter White"},
						},
					},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/Users/u1/Items/s1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":   "s1",
				"Name": "绝命毒师",
				"Path": "/media/tv/bb",
				"People": []map[string]any{
					{"Id": "p2", "Name": "Bryan Cranston", "Type": "Actor", "Role": "Walter White"},
					{"Id": "p3", "Name": "Agent", "Type": "Actor", "Role": "FBI"},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/Users/u1/Items/ep1":
			// 完整 DTO 带有 MediaStreams / MediaSources
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":   "ep1",
				"Name": "S01E01",
				"Path": "/media/tv/bb/S01E01.strm",
				"MediaStreams": []map[string]any{
					{"Type": "Video", "Codec": "hevc", "Width": 3840},
				},
				"MediaSources": []map[string]any{
					{"Id": "ms1", "Path": "/media/tv/bb/S01E01.strm"},
				},
				"People": []map[string]any{
					{"Id": "p2", "Name": "Bryan Cranston", "Type": "Actor", "Role": "Walter White"},
				},
			})
		case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/Items/"):
			id := strings.TrimPrefix(req.URL.Path, "/Items/")
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			posted[id] = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	tvDir := filepath.Join(root, "tv", "bb")
	if err := os.MkdirAll(tvDir, 0755); err != nil {
		t.Fatal(err)
	}
	nfoPath := filepath.Join(tvDir, "tvshow.nfo")
	nfoSrc := `<tvshow><title>绝命毒师</title><actor><name>Bryan Cranston</name><role>Walter White</role></actor></tvshow>`
	if err := os.WriteFile(nfoPath, []byte(nfoSrc), 0644); err != nil {
		t.Fatal(err)
	}

	r := &personRunner{
		cfg:     personFillCfg{RoleTranslate: true, RolePrefix: "饰 ", MaxCast: 10, NFOSync: true},
		base:    srv.URL,
		key:     "k",
		nfoSync: true,
		root:    root,
		mapPath: func(p string) string {
			return filepath.Join(root, strings.TrimPrefix(p, "/media/"))
		},
	}
	title := embyTitleItem{
		ID:   "s1",
		Name: "绝命毒师",
		Type: "Series",
		Path: "/media/tv/bb",
		People: []embyPersonRef{
			{ID: "p2", Name: "Bryan Cranston", Type: "Actor", Role: "Walter White"},
			{ID: "p3", Name: "Agent", Type: "Actor", Role: "FBI"},
		},
	}
	roleMap := r.syncTitleRoles(title)
	r.syncTitleNFO(title, roleMap)

	mu.Lock()
	epBody := posted["ep1"]
	sBody := posted["s1"]
	mu.Unlock()

	if epBody == nil || sBody == nil {
		t.Fatalf("剧集和单集都应写回 Emby: s1=%v ep1=%v", sBody != nil, epBody != nil)
	}
	// 关键断言：写回的单集完整 DTO 保留了 MediaStreams 与 MediaSources
	if streams, ok := epBody["MediaStreams"].([]any); !ok || len(streams) != 1 {
		t.Fatalf("单集写回丢失了 MediaStreams: %+v", epBody["MediaStreams"])
	}
	if sources, ok := epBody["MediaSources"].([]any); !ok || len(sources) != 1 {
		t.Fatalf("单集写回丢失了 MediaSources: %+v", epBody["MediaSources"])
	}
	epPeople := epBody["People"].([]any)
	if got := epPeople[0].(map[string]any)["Role"]; got != "饰 沃尔特·怀特" {
		t.Fatalf("单集角色名未正确写回: %v", got)
	}
	sPeople := sBody["People"].([]any)
	if got := sPeople[1].(map[string]any)["Role"]; got != "饰 FBI" {
		t.Fatalf("大写缩写应保留并加前缀: %v", got)
	}
	if r.rolesUpdated != 3 {
		t.Fatalf("期望更新 3 项角色名（剧集 2 + 单集 1），实际 %d", r.rolesUpdated)
	}

	// 验证本地 NFO <role> 同步改写
	gotNFO, _ := os.ReadFile(nfoPath)
	if !strings.Contains(string(gotNFO), "<role>饰 沃尔特·怀特</role>") {
		t.Fatalf("本地 NFO <role> 未更新: %s", string(gotNFO))
	}
}

func TestRewriteNFOPeopleWithRoles(t *testing.T) {
	src := `<movie><actor><name>Tom Hanks</name><role>Forrest &amp; Gump</role></actor><actor><name>Bob</name><type>Director</type><role>Dir</role></actor></movie>`
	out, _ := rewriteNFOPeopleWithRoles(src,
		func(_ int, name, _ string) string {
			if name == "Tom Hanks" {
				return "汤姆·汉克斯"
			}
			return ""
		},
		func(role string) string {
			if role == "Forrest & Gump" {
				return "饰 阿甘<主角>"
			}
			return ""
		},
	)
	if !strings.Contains(out, "<name>汤姆·汉克斯</name>") || !strings.Contains(out, "<role>饰 阿甘&lt;主角&gt;</role>") {
		t.Fatalf("NFO 改写结果不符: %s", out)
	}
	if !strings.Contains(out, "<role>Dir</role>") {
		t.Fatalf("非演员不应改写 role: %s", out)
	}
}

func TestPruneCastAndEmptyRoles(t *testing.T) {
	// 1. D2 移除空角色：保留导演、去掉空角色演员
	people := []any{
		map[string]any{"Id": "d1", "Name": "Director", "Type": "Director", "Role": ""},
		map[string]any{"Id": "a1", "Name": "Actor1", "Type": "Actor", "Role": ""},
		map[string]any{"Id": "a2", "Name": "Actor2", "Type": "Actor", "Role": "主角"},
		map[string]any{"Id": "a3", "Name": "Actor3", "Type": "GuestStar", "Role": "客串"},
		map[string]any{"Id": "a4", "Name": "Actor4", "Type": "Actor", "Role": "配角"},
	}
	afterDrop, removed := filterEmptyRolePeople(people)
	if removed != 1 || len(afterDrop) != 4 {
		t.Fatalf("D2 应移除 1 个空角色演员并保留导演: removed=%d len=%d", removed, len(afterDrop))
	}
	// 2. D1 裁剪上限：先去空角色再按 maxCast=2 裁剪，保留导演 + a2 + a3
	afterTrim, trimmed := trimCastPeople(afterDrop, 2)
	if trimmed != 1 || len(afterTrim) != 3 {
		t.Fatalf("D1 应裁剪 1 个超出上限的演员并保留导演: trimmed=%d len=%d", trimmed, len(afterTrim))
	}
	if afterTrim[0].(map[string]any)["Id"] != "d1" || afterTrim[1].(map[string]any)["Id"] != "a2" || afterTrim[2].(map[string]any)["Id"] != "a3" {
		t.Fatalf("裁剪后顺序/保留项不符: %+v", afterTrim)
	}

	// 3. D2 防清空守卫：全员无角色名时一个都不删（纪录片/综艺保护）
	allEmpty := []any{
		map[string]any{"Id": "a1", "Name": "Host1", "Type": "Actor", "Role": ""},
		map[string]any{"Id": "a2", "Name": "Host2", "Type": "Actor", "Role": "   "},
	}
	kept, removed2 := filterEmptyRolePeople(allEmpty)
	if removed2 != 0 || len(kept) != 2 {
		t.Fatalf("全员无角色名时防清空守卫应跳过不删: removed=%d len=%d", removed2, len(kept))
	}

	// 4. NFO 精简：先去空角色再裁剪上限，导演保留
	nfo := strings.Join([]string{
		"<movie>",
		"  <actor><name>Dir</name><type>Director</type></actor>",
		"  <actor><name>Empty</name><role></role></actor>",
		"  <actor><name>A1</name><role>主角</role></actor>",
		"  <actor><name>A2</name><role>配角</role></actor>",
		"  <actor><name>A3</name><role>龙套</role></actor>",
		"</movie>",
	}, "\n")
	prunedNFO := pruneNFOActors(nfo, true, 2)
	if !strings.Contains(prunedNFO, "<name>Dir</name>") ||
		!strings.Contains(prunedNFO, "<name>A1</name>") ||
		!strings.Contains(prunedNFO, "<name>A2</name>") {
		t.Fatalf("NFO 精简误删了应保留的项: %s", prunedNFO)
	}
	if strings.Contains(prunedNFO, "<name>Empty</name>") || strings.Contains(prunedNFO, "<name>A3</name>") {
		t.Fatalf("NFO 精简未移除空角色或超上限演员: %s", prunedNFO)
	}

	// 5. NFO 防清空守卫
	nfoAllEmpty := "<movie><actor><name>Host1</name><role></role></actor><actor><name>Host2</name></actor></movie>"
	if got := pruneNFOActors(nfoAllEmpty, true, 0); got != nfoAllEmpty {
		t.Fatalf("NFO 全员无角色名时防清空守卫应原样保留: %s", got)
	}
}

func TestSyncTitlePruneOnlyPreservesMediaStreams(t *testing.T) {
	newTestDB(t, "person-prune-only.db")

	var mu sync.Mutex
	var posted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/Users/Query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "u1", "Policy": map[string]any{"IsAdministrator": true, "IsDisabled": false}},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/Users/u1/Items/m1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":   "m1",
				"Name": "测试电影",
				"Path": "/media/movie/test.strm",
				"MediaStreams": []map[string]any{
					{"Type": "Video", "Codec": "h264"},
				},
				"MediaSources": []map[string]any{
					{"Id": "ms1", "Path": "/media/movie/test.strm"},
				},
				"People": []map[string]any{
					{"Id": "d1", "Name": "导演", "Type": "Director", "Role": ""},
					{"Id": "a1", "Name": "空角色", "Type": "Actor", "Role": ""},
					{"Id": "a2", "Name": "主演1", "Type": "Actor", "Role": "角色1"},
					{"Id": "a3", "Name": "主演2", "Type": "Actor", "Role": "角色2"},
					{"Id": "a4", "Name": "龙套", "Type": "Actor", "Role": "路人"},
				},
			})
		case req.Method == http.MethodPost && req.URL.Path == "/Items/m1":
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			posted = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	movieDir := filepath.Join(root, "movie")
	if err := os.MkdirAll(movieDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(movieDir, "test.strm"), []byte("http://x"), 0644)
	nfoPath := filepath.Join(movieDir, "test.nfo")
	_ = os.WriteFile(nfoPath, []byte(`<movie><actor><name>空角色</name><role></role></actor><actor><name>主演1</name><role>角色1</role></actor><actor><name>主演2</name><role>角色2</role></actor><actor><name>龙套</name><role>路人</role></actor></movie>`), 0644)

	r := &personRunner{
		cfg:     personFillCfg{RoleTranslate: false, TrimCast: true, DropEmptyRole: true, MaxCast: 2, NFOSync: true},
		base:    srv.URL,
		key:     "k",
		nfoSync: true,
		root:    root,
		mapPath: func(p string) string {
			return filepath.Join(root, strings.TrimPrefix(p, "/media/"))
		},
	}
	title := embyTitleItem{
		ID:   "m1",
		Name: "测试电影",
		Type: "Movie",
		Path: "/media/movie/test.strm",
		People: []embyPersonRef{
			{ID: "d1", Name: "导演", Type: "Director", Role: ""},
			{ID: "a1", Name: "空角色", Type: "Actor", Role: ""},
			{ID: "a2", Name: "主演1", Type: "Actor", Role: "角色1"},
			{ID: "a3", Name: "主演2", Type: "Actor", Role: "角色2"},
			{ID: "a4", Name: "龙套", Type: "Actor", Role: "路人"},
		},
	}
	roleMap := r.syncTitleRoles(title)
	r.syncTitleNFO(title, roleMap)

	mu.Lock()
	body := posted
	mu.Unlock()
	if body == nil {
		t.Fatal("仅开 D1+D2 时也应写回 Emby")
	}
	if streams, ok := body["MediaStreams"].([]any); !ok || len(streams) != 1 {
		t.Fatalf("写回丢失了 MediaStreams: %+v", body["MediaStreams"])
	}
	if sources, ok := body["MediaSources"].([]any); !ok || len(sources) != 1 {
		t.Fatalf("写回丢失了 MediaSources: %+v", body["MediaSources"])
	}
	if gotPeople := body["People"].([]any); len(gotPeople) != 3 {
		t.Fatalf("期望保留 导演 + 主演1 + 主演2 共 3 人，实际 %d: %+v", len(gotPeople), gotPeople)
	}
	if r.castTrimmed != 2 {
		t.Fatalf("期望精简计数为 2，实际 %d", r.castTrimmed)
	}
	gotNFO, _ := os.ReadFile(nfoPath)
	if strings.Contains(string(gotNFO), "空角色") || strings.Contains(string(gotNFO), "龙套") || !strings.Contains(string(gotNFO), "主演2") {
		t.Fatalf("本地 NFO 精简结果不符: %s", string(gotNFO))
	}
}
