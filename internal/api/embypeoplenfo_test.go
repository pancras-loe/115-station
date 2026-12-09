package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"
)

func TestMixedRoleChineseValidation(t *testing.T) {
	cfg := personFillCfg{RoleTranslate: true, RolePrefix: "出演"}
	for _, tc := range []struct {
		role  string
		valid bool
	}{
		{"配 Wild Knuckles", false},
		{"配 Belle Bottom", false},
		{"饰 配 Master Chow", false},
		{"王先生 / John", false},
		{"配音", false},
		{"配", false},
		{"王先生", true},
		{"配 王先生", true},
		{"Q博士", true},
		{"007号探员", true},
	} {
		if got := vicetkRoleIsChinese(tc.role); got != tc.valid {
			t.Errorf("角色 %q 中文校验=%v，期望 %v", tc.role, got, tc.valid)
		}
		role := "出演 " + tc.role
		issues := peopleAuditIssues([]embyPersonRef{{Name: "张三", Type: "Actor", Role: role}}, cfg, false)
		if (len(issues) == 0) != tc.valid {
			t.Errorf("角色 %q 复核结果=%v", role, issues)
		}
	}
	src := `<movie><actor><name>张三</name><role>出演 配 Wild Knuckles</role></actor><actor><name>李四</name><role>出演 王先生</role></actor></movie>`
	needs := nfoRoleNeedsWithPrefix(src, "出演")
	if len(needs) != 1 || needs[0].Character != "配 Wild Knuckles" {
		t.Fatalf("混合角色未进入翻译: %+v", needs)
	}
}

func TestMixedRoleUsesValidatedCache(t *testing.T) {
	newTestDB(t, "mixed-role-cache.db")
	model.DB.Create(&model.VicetkRoleMeta{TmdbID: 31, Character: "配 Wild Knuckles", ZhRole: "威酷魔", FetchedAt: time.Now()})
	out, st := vicetkZhRolesForStats("", []vicetkRoleNeed{{TmdbID: 31, Character: "配 Wild Knuckles"}})
	if out["配 Wild Knuckles"] != "威酷魔" || st.CacheHit != 1 || st.Submit != 0 {
		t.Fatalf("混合角色缓存未复用: out=%v stats=%+v", out, st)
	}
}

func TestVerifiedTranslationSkipsReadback(t *testing.T) {
	newTestDB(t, "verified-audit.db")
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gets++
		http.Error(w, "unexpected readback", http.StatusInternalServerError)
	}))
	defer srv.Close()
	r := &personRunner{base: srv.URL, cfg: personFillCfg{ZhName: true}}
	title := embyTitleItem{ID: "checked", Name: "已验收", People: []embyPersonRef{{Name: "张三", Type: "Actor"}}}
	row := model.MediaAudit{Key: "translation:checked", State: "verified", Issues: "[]", Fingerprint: r.translationFingerprint(title), CheckedAt: time.Now()}
	if err := model.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := model.DB.Create(&model.MediaAudit{Key: "sync:checked", State: "verified", Issues: "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	r.syncTitleNFO(title)
	if gets != 0 {
		t.Fatalf("重复复核发起了 %d 个请求", gets)
	}
	title.People[0].Name = "John"
	if r.translationVerified(title) {
		t.Fatal("演员变化后仍跳过")
	}
	title.People[0].Name = "张三"
	r.cfg.RolePrefix = "出演"
	if r.translationVerified(title) {
		t.Fatal("配置变化后仍跳过")
	}
	row.State = "pending"
	if auditVerified(row, row.Fingerprint) {
		t.Fatal("缺项台账不可跳过")
	}
}

func TestSyncedAuditReusesVerifiedAndSettlesRepair(t *testing.T) {
	newTestDB(t, "sync-audit-reuse.db")
	root := t.TempDir()
	full, _ := json.Marshal(map[string]string{"local_path": root})
	model.DB.Save(&model.Setting{Key: "full", Value: string(full)})
	dir := filepath.Join(root, "影视", "A")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	testConfig := &config.Config{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	if err := testConfig.SaveSetting(metaFillSetting, `{"probe":false,"scrape":false}`); err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: model.DB, Config: testConfig}
	item := embymetaItem{ID: "a", Name: "A", Type: "Movie", Path: filepath.ToSlash(filepath.Join(dir, "a.strm")), Overview: "简介", Genres: []string{"剧情"}, ProductionYear: 2020, ProviderIds: map[string]string{"Tmdb": "101"}, People: []embyPersonRef{{Name: "张三", Type: "Actor", PrimaryImageTag: "image"}}}
	cfg := personFillCfg{ZhName: true}
	ec := embyRefreshCfg{ServerURL: "http://127.0.0.1:1"}
	h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, nil, cfg)
	var first model.MediaAudit
	model.DB.First(&first, "key = ?", "sync:a")
	if first.State != "verified" || first.Fingerprint == "" {
		t.Fatalf("通过未记账: %+v", first)
	}
	// 使用旧时间做哨兵，匹配通过记录时不应重新写 CheckedAt。
	checked := time.Now().Add(-time.Hour).Truncate(time.Second)
	model.DB.Model(&first).Update("checked_at", checked)
	cfg.Cron = "0 1 * * *"
	h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, &model.TaskJob{}, cfg)
	var second model.MediaAudit
	model.DB.First(&second, "key = ?", first.Key)
	if !second.CheckedAt.Equal(checked) {
		t.Fatalf("未变化片目重复复核: %+v", second)
	}
	if err := os.Remove(filepath.Join(dir, "fanart.jpg")); err != nil {
		t.Fatal(err)
	}
	h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, &model.TaskJob{}, cfg)
	model.DB.First(&second, "key = ?", first.Key)
	if second.State != "pending" || !strings.Contains(second.Issues, "目录缺背景图") {
		t.Fatalf("文件变化未重新复核: %+v", second)
	}
	// 刮削成功、人物仍运行时，变化的缺项继续显示排队；实际回读结算仍能记 pending。
	child := model.TaskJob{Kind: jobKindPerson, Status: "running"}
	model.DB.Create(&child)
	follow, _ := json.Marshal(map[string]any{"follow_jobs": []uint{child.ID}})
	scrape := model.TaskJob{Kind: jobKindScrape, Status: "success", Result: string(follow)}
	model.DB.Create(&scrape)
	ids, _ := json.Marshal([]uint{scrape.ID})
	model.DB.Model(&model.MediaAudit{}).Where("key = ?", first.Key).Updates(map[string]any{"jobs": string(ids), "issues": `["旧缺项"]`})
	_, jobs := h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, &model.TaskJob{}, cfg)
	model.DB.First(&second, "key = ?", first.Key)
	if second.State != "queued" || len(jobs) != 0 || second.Jobs != string(ids) {
		t.Fatalf("运行中的补修链被重排或丢失: %+v jobs=%v", second, jobs)
	}
	h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, nil, cfg)
	model.DB.First(&second, "key = ?", first.Key)
	if second.State != "pending" {
		t.Fatalf("人物实际复核未结算剩余缺项: %+v", second)
	}
	if err := os.WriteFile(filepath.Join(dir, "fanart.jpg"), []byte("repaired"), 0600); err != nil {
		t.Fatal(err)
	}
	h.auditSyncedMediaWithCfg([]embymetaItem{item}, ec, nil, cfg)
	model.DB.First(&second, "key = ?", first.Key)
	if second.State != "verified" || second.Issues != "[]" {
		t.Fatalf("补修后未结算通过: %+v", second)
	}
}

func TestAuditRepairActiveFollowsPersonJob(t *testing.T) {
	newTestDB(t, "audit-repair-chain.db")
	h := &Handler{DB: model.DB}
	child := model.TaskJob{Kind: jobKindPerson, Status: "running"}
	if err := model.DB.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(map[string]any{"follow_jobs": []uint{child.ID}})
	parent := model.TaskJob{Kind: jobKindScrape, Status: "success", Result: string(result)}
	if err := model.DB.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	ids, _ := json.Marshal([]uint{parent.ID})
	if !h.auditRepairActive(string(ids)) {
		t.Fatal("补刮已结束但人物仍运行时允许重复补修")
	}
	for _, status := range []string{"queued", "success", "failed", "canceled", "interrupted", "partial"} {
		model.DB.Model(&child).Update("status", status)
		if got := h.auditRepairActive(string(ids)); got != (status == "queued") {
			t.Fatalf("人物状态 %s，active=%v", status, got)
		}
	}
	// 异常环不能导致无限遍历；缺失记录和旧空结果也不阻挡重试。
	cycle, _ := json.Marshal(map[string]any{"follow_jobs": []uint{parent.ID, child.ID, 999999}})
	model.DB.Model(&child).Update("result", string(cycle))
	if h.auditRepairActive(string(ids)) || h.auditRepairActive("invalid") {
		t.Fatal("结束或无效任务被判断为仍运行")
	}
	model.DB.Model(&parent).Update("status", "running")
	if !h.auditRepairActive(string(ids)) {
		t.Fatal("未识别正在补刮的任务")
	}
}

func TestAuditDirectoryVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	before := auditDirectoryVersion(dir)
	if err := os.WriteFile(path+".vicetk-translation.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if auditDirectoryVersion(dir) != before {
		t.Fatal("台账标记使自身失效")
	}
	if err := os.WriteFile(path, []byte("new content changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if auditDirectoryVersion(dir) == before {
		t.Fatal("NFO变化未使台账失效")
	}
}

func TestEmbyOnlyPeopleTranslation(t *testing.T) {
	for _, roles := range []bool{false, true} {
		t.Run(map[bool]string{false: "name-only", true: "cached-role"}[roles], func(t *testing.T) {
			newTestDB(t, "emby-only.db")
			model.DB.Create(&model.PersonMeta{TmdbID: 31, Name: "Tom Hanks", ZhName: "汤姆·汉克斯", FetchedAt: time.Now()})
			model.DB.Create(&model.VicetkRoleMeta{TmdbID: 31, Character: "Doctor", ZhRole: "医生", FetchedAt: time.Now()})
			item := map[string]any{"Id": "m1", "Overview": "保留简介", "People": []any{map[string]any{"Name": "Tom Hanks", "Type": "Actor", "Role": "出演 Doctor", "ProviderIds": map[string]any{"Tmdb": "31"}}}}
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost {
					posts++
					if err := json.NewDecoder(req.Body).Decode(&item); err != nil {
						t.Error(err)
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{item}})
			}))
			defer srv.Close()
			model.DB.Create(&model.Setting{Key: "emby", Value: `{"server_url":"` + srv.URL + `","api_key":"test"}`})
			r := &personRunner{cfg: personFillCfg{ZhName: true, RoleTranslate: roles, RolePrefix: "出演"}}
			title := embyTitleItem{ID: "m1", Name: "测试", Type: "Movie"}
			r.syncTitleNFOOnce(title)
			person := item["People"].([]any)[0].(map[string]any)
			wantRole := "出演 Doctor"
			if roles {
				wantRole = "出演 医生"
			}
			if posts != 1 || person["Name"] != "汤姆·汉克斯" || person["Role"] != wantRole || item["Overview"] != "保留简介" {
				t.Fatalf("纯 Emby 中文化未正确回写: posts=%d item=%+v", posts, item)
			}
			r.syncTitleNFOOnce(title)
			if posts != 1 {
				t.Fatalf("重复处理不应再次写回: %d", posts)
			}
			tried := time.Now().Add(-time.Hour).Truncate(time.Second)
			model.DB.Create(&model.MediaAudit{Key: "sync:m1", ItemID: "m1", Scope: "sync", State: "queued", Jobs: "[7]", TriedAt: tried})
			r.base, r.key = srv.URL, "test"
			r.settleSyncAudit(title)
			var audit model.MediaAudit
			model.DB.First(&audit, "key = ?", "sync:m1")
			if audit.State != "pending" || strings.Contains(audit.Issues, "姓名未中文化") || (roles && strings.Contains(audit.Issues, "缺中文角色")) || audit.Jobs != "[7]" || !audit.TriedAt.Equal(tried) {
				t.Fatalf("修复后复核须清除已修项目并保留未修项目及历史: %+v", audit)
			}
		})
	}
}

func TestRewriteNFOPeople(t *testing.T) {
	src := `<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>阿甘正传</title>
  <director>Robert Zemeckis</director>
  <credits>Eric Roth</credits>
  <actor>
    <name>Tom Hanks</name>
    <role>Forrest</role>
    <type>Actor</type>
    <thumb>https://image.tmdb.org/t/p/h632/tom.jpg</thumb>
    <tmdbid>31</tmdbid>
  </actor>
  <actor><name>Sally &amp; Co</name><role>x</role></actor>
  <actor><name>巩俐</name><type>GuestStar</type></actor>
</movie>`
	zh := map[string]string{"Tom Hanks": "汤姆·汉克斯", "Robert Zemeckis": "罗伯特·泽米吉斯", "Sally & Co": "莎莉<和>朋友"}
	var asked []string
	out, actors := rewriteNFOPeople(src, func(id int, name, typ string) string {
		asked = append(asked, typ+":"+name)
		if name == "Tom Hanks" && id != 31 {
			t.Errorf("演员的 tmdbid 没读出来: %d", id)
		}
		return zh[name]
	})
	for _, want := range []string{
		"<name>汤姆·汉克斯</name>", "<director>罗伯特·泽米吉斯</director>", "<credits>Eric Roth</credits>",
		"<name>莎莉&lt;和&gt;朋友</name>", "<title>阿甘正传</title>", "<role>Forrest</role>",
		"<thumb>https://image.tmdb.org/t/p/h632/tom.jpg</thumb>", "<name>巩俐</name>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("改写后缺 %s:\n%s", want, out)
		}
	}
	if len(actors) != 3 || actors[0].Name != "汤姆·汉克斯" || actors[0].Orig != "Tom Hanks" || actors[0].TmdbID != 31 ||
		actors[1].Orig != "Sally & Co" || actors[2].Name != "巩俐" {
		t.Fatalf("演员列表不对: %+v", actors)
	}
	if strings.Join(asked, ",") != "Actor:Tom Hanks,Actor:Sally & Co,GuestStar:巩俐,Director:Robert Zemeckis,Writer:Eric Roth" {
		t.Fatalf("问名字的顺序 / 类型不对: %v", asked)
	}
	// 没有要改的：原样返回
	if same, _ := rewriteNFOPeople(src, func(int, string, string) string { return "" }); same != src {
		t.Fatal("没有改名时 NFO 不该有任何变化")
	}
}

func TestActorImageNameAndThumb(t *testing.T) {
	cases := map[string]string{"Tom Hanks": "Tom_Hanks.jpg", "汤姆·汉克斯": "汤姆·汉克斯.jpg", `A/B:C?`: "ABC.jpg", " . ": ""}
	for in, want := range cases {
		if got := actorImageName(in); got != want {
			t.Errorf("actorImageName(%q) = %q，应为 %q", in, got, want)
		}
	}
	if p := tmdbProfileFromThumb("https://img.example.com/t/p/h632/abc.jpg"); p != "/abc.jpg" {
		t.Fatalf("thumb 里的图片路径: %q", p)
	}
	if p := tmdbProfileFromThumb("/media/.actors/a.jpg"); p != "" {
		t.Fatalf("不是 TMDB 链接应为空: %q", p)
	}
}

func TestAggregateCastOf(t *testing.T) {
	var in []tmdbAggregateCast
	_ = json.Unmarshal([]byte(`[
		{"id":2,"name":"B","order":1,"roles":[{"character":"小角色","episode_count":1},{"character":"主角","episode_count":30}]},
		{"id":1,"name":"A","order":0,"profile_path":"/a.jpg","roles":[{"character":"","episode_count":50}]}
	]`), &in)
	out := aggregateCastOf(in)
	if len(out) != 2 || out[0].ID != 1 || out[0].ProfilePath != "/a.jpg" || out[1].Character != "主角" {
		t.Fatalf("应按 order 排、角色取出场最多的: %+v", out)
	}
	many := make([]tmdbAggregateCast, 60)
	for i := range many {
		many[i] = tmdbAggregateCast{ID: i + 1, Name: "x", Order: i}
	}
	if n := len(aggregateCastOf(many)); n != len(many) {
		t.Fatalf("聚合阶段保留全部演员，由跨来源合并统一限制: %d", n)
	}
}

// 端到端：补全跑完，本地 NFO 的演员名换成中文、头像存进 .actors；第二轮没事可做
func TestPersonFillSyncsLocalNFO(t *testing.T) {
	newTestDB(t, "person-nfo-sync.db")
	root := t.TempDir()
	model.DB.Create(&model.Setting{Key: "full", Value: `{"local_path":"` + filepath.ToSlash(root) + `"}`})
	movieDir := filepath.Join(root, "电影", "阿甘正传 (1994) {tmdb-13}")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	strm := filepath.Join(movieDir, "阿甘正传 (1994).strm")
	nfo := filepath.Join(movieDir, "阿甘正传 (1994).nfo")
	_ = os.WriteFile(strm, []byte("http://x"), 0o644)
	// 老 NFO：Tom Hanks 没有 tmdbid（要靠本轮取过的演职员表认），Robin Wright 有
	_ = os.WriteFile(nfo, []byte(`<movie>
  <title>阿甘正传</title>
  <director>Robert Zemeckis</director>
  <actor><name>Tom Hanks</name><role>Forrest</role></actor>
  <actor><name>Robin Wright</name><role>Jenny</role><thumb>https://image.tmdb.org/t/p/h632/robin.jpg</thumb><tmdbid>32</tmdbid></actor>
  <actor><name>Nobody</name><role>x</role></actor>
</movie>`), 0o644)

	f := &fakePeopleServer{
		persons: map[string]*fakePerson{
			"p1": {Name: "Tom Hanks"}, "p2": {Name: "Robin Wright", Tmdb: "32", Image: "old"}, "p3": {Name: "Robert Zemeckis"},
			"p4": {Name: "Nobody"}, "p5": {Name: "刘德华", Image: "x", Overview: "香港演员、歌手。"}, "w1": {Name: "Jane Doe"},
		},
		uploads: map[string]int{}, updates: map[string]int{}, tmdbHit: map[string]int{},
		paths: map[string]string{"m1": filepath.ToSlash(strm)}, imgGets: map[string]int{},
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	model.DB.Create(&model.TmdbConfig{ApiKey: "k", ApiUrl: srv.URL, ImageApiUrl: srv.URL, Language: "zh-CN"})
	dir := t.TempDir()
	h := &Handler{DB: model.DB, Config: &config.Config{ConfigDir: dir, DataDir: dir}}
	emby, _ := json.Marshal(map[string]string{"server_url": srv.URL, "api_key": "ek"})
	_ = h.Config.SaveSetting("emby", string(emby))

	out, err := execPersonJob(h, &model.TaskJob{Kind: jobKindPerson, Priority: jobPriorityManual})
	if err != nil {
		t.Fatal(err)
	}
	res := out.Result.(personJobResult)
	b, _ := os.ReadFile(nfo)
	s := string(b)
	// Robin Wright 的中文名在 Emby 里被别人占着没改，NFO 里照样写中文名：同一个人，Emby 按名字认到那个中文条目上
	for _, want := range []string{"<name>汤姆·汉克斯</name>", "<name>罗宾·怀特</name>", "<name>Nobody</name>",
		"<director>Robert Zemeckis</director>", "<title>阿甘正传</title>", "<tmdbid>32</tmdbid>"} {
		if !strings.Contains(s, want) {
			t.Errorf("NFO 缺 %s:\n%s", want, s)
		}
	}
	for _, name := range []string{"汤姆·汉克斯.jpg", "罗宾·怀特.jpg"} {
		if !localMetaExists(filepath.Join(movieDir, ".actors"), name) {
			t.Errorf(".actors 里缺 %s", name)
		}
	}
	if f.imgGets["p4"] != 0 {
		t.Error("Emby 里没有头像的人物不该去取")
	}
	if f.imgGets["p1"] != 1 || f.imgGets["p2"] != 1 {
		t.Errorf("头像应从 Emby 取（p1 本轮刚补上）: %v", f.imgGets)
	}
	if res.NFOs != 1 || res.ActorImages != 2 {
		t.Fatalf("NFO 同步计数不对: %+v", res)
	}

	// 第二轮：NFO 已是中文、头像已在，什么都不做，按空转处理
	out, err = execPersonJob(h, &model.TaskJob{Kind: jobKindPerson, Priority: jobPriorityBackground})
	if err != nil {
		t.Fatal(err)
	}
	if r2 := out.Result.(personJobResult); r2.NFOs != 0 || r2.ActorImages != 0 || !out.Idle {
		t.Fatalf("第二轮不该再改: %+v idle=%v", r2, out.Idle)
	}
}

// 网盘镜像的 NFO、刮削方式为 Emby 时都不改写
func TestPersonNFOSyncGuards(t *testing.T) {
	newTestDB(t, "person-nfo-guard.db")
	root := t.TempDir()
	dir := filepath.Join(root, "剧集", "某剧")
	_ = os.MkdirAll(dir, 0o755)
	nfo := filepath.Join(dir, "tvshow.nfo")
	orig := `<tvshow><actor><name>Tom Hanks</name><tmdbid>31</tmdbid></actor></tvshow>`
	_ = os.WriteFile(nfo, []byte(orig), 0o644)
	model.DB.Create(&model.PersonMeta{TmdbID: 31, ZhName: "汤姆·汉克斯", FetchedAt: time.Now()})

	r := &personRunner{cfg: defaultPersonFillCfg(), nfoSync: true, root: root, credits: map[string]*titleCredits{},
		imaged: map[string]bool{}, mapPath: func(p string) string { return p }}
	r.cfg.Image = false
	item := embyTitleItem{ID: "s1", Name: "某剧", Type: "Series", Path: filepath.ToSlash(dir)}

	model.DB.Create(&model.SyncedFile{RelPath: "库/剧集/某剧/tvshow.nfo"})
	r.syncTitleNFO(item)
	if b, _ := os.ReadFile(nfo); string(b) != orig {
		t.Fatal("台账里有的 NFO（网盘镜像）不该改写")
	}
	model.DB.Where("1 = 1").Delete(&model.SyncedFile{})

	// 媒体库外的路径（路径映射没对上）不碰
	outside := embyTitleItem{Type: "Series", Path: filepath.ToSlash(t.TempDir())}
	if n, _ := r.titleNFOPath(outside); n != "" {
		t.Fatalf("媒体库外的路径不该认: %s", n)
	}

	r.syncTitleNFO(item)
	if b, _ := os.ReadFile(nfo); !strings.Contains(string(b), "<name>汤姆·汉克斯</name>") {
		t.Fatalf("应改写成中文名: %s", b)
	}
}
