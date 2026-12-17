package api

import (
 "115-station/internal/model"
 "bytes"
 "encoding/json"
 "fmt"
 "github.com/gin-gonic/gin"
 "net/http/httptest"
 "testing"
 "time"
)

func TestBoundSortingActuallyIncludesCollection(t *testing.T){
 enableCopyConfig(t,`{"create_collection":true}`)
 lib:=model.Library{Cid:"root",Path:"/ESrtm",Local:"ESrtm",SchemeID:7};model.DB.Create(&lib)
 saveSortingPolicy(model.DB,7,sortingPolicy{Rules:[]sortingRule{{Enabled:true,MediaType:"movie",TargetCID:"category",Dir:"/ESrtm/电影/科幻-奇幻"}}})
 organizeCollectionCache.Store(277,organizeCollectionInfo{ID:2326,Name:"黑夜传说"});defer organizeCollectionCache.Delete(277)
 ctx:=&orgCtx{cfg:&OrgConfig{Library:"root",LibID:lib.ID},sink:&orgSink{libCid:"root",libName:"ESrtm",libResolved:true}}
 category,handled,e:=ctx.globalSortingTarget(&TmdbMedia{TmdbID:277,MediaType:"movie"})
 if e!=nil||!handled||category!="电影/科幻-奇幻/黑夜传说(系列)"{t.Fatalf("真实规则路径绕过合集: %q %v",category,e)}
 if got:=ctx.sink.libRel(category+"/黑夜传说(2003)");got!="ESrtm/电影/科幻-奇幻/黑夜传说(系列)/黑夜传说(2003)"{t.Fatal("本地路径必须包含合集",got)}
}
func TestBoundSortingUnmatchedIsNotUnclassified(t *testing.T){
 newTestDB(t,"unmatched-sort.db");lib:=model.Library{Cid:"root",Path:"/ESrtm",SchemeID:7};model.DB.Create(&lib)
 saveSortingPolicy(model.DB,7,sortingPolicy{Rules:[]sortingRule{{Enabled:true,MediaType:"movie",Genres:[]string{"14"},ExcludeGenres:[]string{"18"}}}})
 ctx:=&orgCtx{cfg:&OrgConfig{Library:"root",LibID:lib.ID},sink:&orgSink{}}
 category,handled,e:=ctx.globalSortingTarget(&TmdbMedia{MediaType:"movie",GenreIDs:[]int{35,10749,18,9648,14}})
 if !handled||e!=errSortingUnmatched||category!=""{t.Fatalf("排除剧情后应转未识别: %q %v %v",category,handled,e)}
}
func TestSortingGenreIncludeExclude(t *testing.T){
 a:=&TmdbMedia{MediaType:"movie",GenreIDs:[]int{18,53,28}};b:=&TmdbMedia{MediaType:"movie",GenreIDs:[]int{14,28,53}}
 r:=sortingRule{Enabled:true,MediaType:"movie",MatchMode:"and",Genres:[]string{"27","53"},ExcludeGenres:[]string{"14"}}
 if !matchSortingRule(r,a)||matchSortingRule(r,b){t.Fatal("A应归恐怖惊悚，B应跳过")}
 r.MatchMode="or";if matchSortingRule(r,b){t.Fatal("OR不能绕过排除类型")}
 r.Genres=[]string{"18","53"};r.GenreMatch="all";if !matchSortingRule(r,a){t.Fatal("全部包含应命中A")};r.ExcludeGenres=nil;r.MatchMode="and";if matchSortingRule(r,b){t.Fatal("缺少剧情不能命中全部类型")}
 r.GenreMatch="any";if !matchSortingRule(r,b){t.Fatal("任一惊悚应命中B")}
}

func TestSortingPolicyHTTPRevision(t *testing.T) {
	newTestDB(t, "sorting-http.db")
	scheme := model.CategoryScheme{Name: "策略"}
	model.DB.Create(&scheme)
	h := &Handler{DB: model.DB}
	r := gin.New()
	r.GET("/rules/:id", h.GetSortingPolicy)
	r.PUT("/rules/:id", h.SaveSortingPolicy)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/rules/1", nil))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var p sortingPolicy
	json.Unmarshal(w.Body.Bytes(), &p)
	p.Rules = []sortingRule{{ID: "r1", Name: "动画", Dir: "电影/动画", Enabled: true, MediaType: "movie", MatchMode: "and", Genres: []string{"16"}}}
	b, _ := json.Marshal(p)
	for i, want := range []int{200, 409} {
		w = httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/rules/1", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("save %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	if got := classifyMediaFor(&OrgConfig{SchemeID: scheme.ID}, &TmdbMedia{MediaType: "movie", GenreIDs: []int{16}}); got != "电影/动画" {
		t.Fatalf("真实分类入口未采用已保存规则: %s", got)
	}
}

func TestSortingPolicyActorIdentity(t *testing.T) {
	key := "movie/991122"
	sortingFactsMu.Lock()
	sortingFactsCache[key] = struct {
		facts sortingFacts
		at    time.Time
	}{sortingFacts{ActorIDs: []string{"42"}}, time.Now()}
	sortingFactsMu.Unlock()
	defer func() { sortingFactsMu.Lock(); delete(sortingFactsCache, key); sortingFactsMu.Unlock() }()
	m := &TmdbMedia{MediaType: "movie", TmdbID: 991122, Cast: []string{"同名演员"}}
	r := sortingRule{Enabled: true, MediaType: "movie", MatchMode: "and", ActorIDs: []string{"42"}}
	if !matchSortingRule(r, m) {
		t.Fatal("演员 ID 应匹配")
	}
	r.ActorIDs = []string{"43"}
	if matchSortingRule(r, m) {
		t.Fatal("同名不同 ID 不应匹配")
	}
}

func TestOrganizeSkipsLandedRecord(t *testing.T) {
	h := &Handler{}
	for _, rec := range []model.OrganizeRecord{{Status: "success"}, {Status: "exists"}, {Status: "failed", TargetCid: "landed"}, {Status: "failed", StrmCreated: 1}} {
		if !organizeRecordLanded(&rec) {
			t.Fatal("必须保护已落库记录")
		}
		if err := h.redoOrganizeWith(&rec, 1, "movie", nil); err != nil {
			t.Fatal(err)
		}
	}
	if organizeRecordLanded(&model.OrganizeRecord{Status: "awaiting"}) {
		t.Fatal("待确认未入库不可误判")
	}
	results, n := runOrganizeEngine(nil, &OrgConfig{Pending: "library", Library: "library"}, nil, func(string) {})
	if n != 0 || len(results) != 0 {
		t.Fatal("库根不能被整理")
	}
}

func TestSortingPolicyGlobalDestination(t *testing.T) {
	newTestDB(t, "global-sort.db")
	model.DB.Create(&model.Library{Cid: "source-lib", Account: 0, SchemeID: 7})
	row := model.Setting{Key: globalSortingKey, Value: "7"}
	model.DB.Create(&row)
	p := sortingPolicy{Rules: []sortingRule{{ID: "r", Name: "全局", Dir: "/目标/电影", TargetCID: "target", TargetAccount: 2, Enabled: true, MediaType: "movie", MatchMode: "and"}}}
	if err := saveSortingPolicy(model.DB, 7, p); err != nil {
		t.Fatal(err)
	}
	ctx := &orgCtx{cfg: &OrgConfig{Account: 0, Pending: "pending", Library: "source-lib"}}
	_, matched, err := ctx.globalSortingTarget(&TmdbMedia{MediaType: "movie"})
	if !matched || err == nil {
		t.Fatal("必须阻止跨账号搬移")
	}
	p.Rules[0].TargetAccount = 0
	p.Rules[0].TargetCID = "pending"
	saveSortingPolicy(model.DB, 7, p)
	_, matched, err = ctx.globalSortingTarget(&TmdbMedia{MediaType: "movie"})
	if !matched || err == nil {
		t.Fatal("必须阻止来源目录作为目标")
	}
	if err := validateSortingRules(p.Rules); err != nil {
		t.Fatal("直达目录应允许绝对显示路径", err)
	}
	p.Rules[0].TargetCID = "target"
	saveSortingPolicy(model.DB, 7, p)
	ctx.sink = &orgSink{libCid: "source-lib"}
	category, matched, err := ctx.globalSortingTarget(&TmdbMedia{MediaType: "movie"})
	if err != nil || !matched || category != categoryFlat || ctx.sink.curLib() != "target" {
		t.Fatal("无需媒体库绑定应直达目标", category, matched, err)
	}
	p.Rules[0].TargetCID = ""
	saveSortingPolicy(model.DB, 7, p)
	_, matched, err = ctx.globalSortingTarget(&TmdbMedia{MediaType: "movie"})
	if !matched || err == nil {
		t.Fatal("旧规则缺少目标应停止")
	}
}

func TestSortingPolicyBoundLifecycle(t *testing.T) {
	newTestDB(t, "bound-sort.db")
	lib := model.Library{Name: "电影", Cid: "root", Path: "/电影", Account: 0}
	model.DB.Create(&lib)
	h := &Handler{DB: model.DB}
	r := gin.New()
	r.POST("/bound", h.CreateBoundSorting)
	r.DELETE("/bound/:id", h.RemoveBoundSorting)
	call := func(method, url, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, url, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	body := fmt.Sprintf(`{"name":"电影策略","lib_id":%d}`, lib.ID)
	w := call("POST", "/bound", body)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var out struct {
		ID uint `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	model.DB.First(&lib, lib.ID)
	if lib.SchemeID != out.ID || out.ID == 0 {
		t.Fatal("创建必须原子绑定媒体库")
	}
	if w = call("POST", "/bound", body); w.Code != 409 && w.Code != 400 {
		t.Fatal("不允许覆盖已有绑定", w.Code)
	}
	w = call("DELETE", fmt.Sprintf("/bound/%d", out.ID), "")
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var after model.Library
	model.DB.First(&after, lib.ID)
	if after.SchemeID != 0 {
		t.Fatal("移除方案必须解除绑定")
	}
}

func TestUnrecognizedDirectoryValidation(t *testing.T) {
	for _, lib := range []model.Library{{Cid: "lib", UnrecognizedCid: "lib"}, {Cid: "lib", StagingCid: "stage", UnrecognizedCid: "stage"}, {Path: "/电影", UnrecognizedPath: "/电影/未识别"}} {
		if checkMediaLibChange(nil, lib, []acctOption{{ID: 0}}) == nil {
			t.Fatal("必须拒绝未识别目录与媒体库或转存冲突")
		}
	}
}

func TestSortingPolicyMatching(t *testing.T) {
	m := &TmdbMedia{MediaType: "movie", Title: "钢铁侠", Year: "2008", GenreIDs: []int{28, 878}, OrigLanguage: "en", OrigCountry: []string{"US"}, Cast: []string{"Robert Downey Jr."}, VoteAverage: 8, SortingSource: "Iron.Man.mkv"}
	r := sortingRule{ID: "1", Name: "科幻", Dir: "电影/科幻", Enabled: true, MediaType: "movie", MatchMode: "and", Genres: []string{"878"}, Countries: []string{"US"}, Extensions: []string{"mkv"}, YearMin: 2000, MinRating: 7}
	if !matchSortingRule(r, m) {
		t.Fatal("全部条件应命中")
	}
	r.Countries = []string{"CN"}
	if matchSortingRule(r, m) {
		t.Fatal("AND不能忽略地区")
	}
	r.MatchMode = "or"
	if !matchSortingRule(r, m) {
		t.Fatal("OR应命中类型")
	}
	r.Enabled = false
	if matchSortingRule(r, m) {
		t.Fatal("禁用不可命中")
	}
	r.Enabled = true
	r.MediaType = "tv"
	if matchSortingRule(r, m) {
		t.Fatal("媒体类型不可跨越")
	}
}
func TestSortingPolicyPriorityMigration(t *testing.T) {
	newTestDB(t, "sorting.db")
	s := model.CategoryScheme{Name: "测试"}
	model.DB.Create(&s)
	model.DB.Create(&model.CategoryRule{SchemeID: s.ID, Name: "电影/动画", MediaType: "movie", GenreIds: "16", Priority: 1})
	p, err := migrateSortingPolicy(model.DB, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rules) != 1 || p.Rules[0].Legacy == nil {
		t.Fatal("迁移必须保留原条件")
	}
	m := &TmdbMedia{MediaType: "movie", GenreIDs: []int{16}}
	if got, _ := sortingTarget(s.ID, m); got != "电影/动画" {
		t.Fatalf("迁移分类结果: %s", got)
	}
	p.Rules = []sortingRule{{ID: "first", Name: "第一", Dir: "电影/第一", Enabled: false, MediaType: "all", MatchMode: "and"}, {ID: "second", Name: "第二", Dir: "电影/第二", Enabled: true, MediaType: "all", MatchMode: "and"}}
	if err = saveSortingPolicy(model.DB, s.ID, p); err != nil {
		t.Fatal(err)
	}
	if got, _ := sortingTarget(s.ID, m); got != "电影/第二" {
		t.Fatal(got)
	}
	p.Rules[0].Enabled = true
	saveSortingPolicy(model.DB, s.ID, p)
	if got, _ := sortingTarget(s.ID, m); got != "电影/第一" {
		t.Fatal(got)
	}
	p.Rules[0].Dir = "../bad"
	if validateSortingRules(p.Rules) == nil {
		t.Fatal("必须拒绝目录穿越")
	}
}
