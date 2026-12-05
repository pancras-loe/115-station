package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// 从 Emby 的原始 JSON 解出一份 folders，跟线上走的是同一条路（map[string]any，不做结构体裁剪）
func saverFixFolders(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// 该改的改、该跳的跳；改的那个其余字段原样保留
func TestPlanSaverFix(t *testing.T) {
	folders := saverFixFolders(t, `[
	  {"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{
	     "MetadataSavers":["Nfo"],"SaveLocalMetadata":false,"MinResumePct":5,
	     "TypeOptions":[{"Type":"Movie","MetadataFetchers":["TheMovieDb"]}]}},
	  {"Name":"剧集","ItemId":"2","CollectionType":"tvshows","LibraryOptions":{
	     "MetadataSavers":["VICETK NFO"],"SaveLocalMetadata":true}},
	  {"Name":"合集","ItemId":"3","CollectionType":"boxsets","LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"没有选项","ItemId":"4","CollectionType":"movies"},
	  {"Name":"老版本","ItemId":"5","CollectionType":"movies","LibraryOptions":{"SaveLocalMetadata":true}},
	  {"Name":"没 ItemId","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"两个都开","ItemId":"7","CollectionType":"mixed","LibraryOptions":{"MetadataSavers":["Nfo","VICETK NFO"]}}
	]`)
	updates, skipped := planSaverFix(folders, vicetkNfoSaverName, nil)
	if len(updates) != 2 {
		t.Fatalf("要改 2 个（电影 / 两个都开）：%+v", updates)
	}
	var movie embySaverUpdate
	for _, u := range updates {
		if u.Name == "电影" {
			movie = u
		}
	}
	if movie.ID != "1" {
		t.Fatalf("电影的 ItemId：%+v", movie)
	}
	if got := movie.Options["MetadataSavers"].([]string); len(got) != 1 || got[0] != vicetkNfoSaverName {
		t.Fatalf("保存器要只留 %s：%v", vicetkNfoSaverName, got)
	}
	if movie.Options["SaveLocalMetadata"] != true {
		t.Fatalf("要开 SaveLocalMetadata：%+v", movie.Options)
	}
	// 其余字段一个都不能丢（这是「拿原始 JSON 回写」的全部意义）
	if movie.Options["MinResumePct"] != float64(5) {
		t.Fatalf("别的字段丢了：%+v", movie.Options)
	}
	if _, ok := movie.Options["TypeOptions"]; !ok {
		t.Fatalf("TypeOptions 丢了：%+v", movie.Options)
	}
	// 已经是目标状态的算跳过（幂等：连点两次第二次什么都没改）
	wantSkip := map[string]string{
		"剧集":       "已经是只开 VICETK NFO",
		"合集":       "这类库（boxsets）没有元数据保存器",
		"没有选项":     "Emby 没给这个库的媒体库选项",
		"老版本":      "这个库的选项里没有元数据保存器",
		"没 ItemId": "Emby 没给这个库的 ItemId，选项没法回写",
	}
	if len(skipped) != len(wantSkip) {
		t.Fatalf("跳过 %d 个，应 %d 个：%+v", len(skipped), len(wantSkip), skipped)
	}
	for _, s := range skipped {
		if !strings.Contains(s.Reason, wantSkip[s.Name]) {
			t.Fatalf("%s 的跳过原因：%q，应含 %q", s.Name, s.Reason, wantSkip[s.Name])
		}
	}
}

// 输入端不是数组（Emby 给 null）时不炸，按空处理
func TestPlanSaverFixEmpty(t *testing.T) {
	updates, skipped := planSaverFix(nil, vicetkNfoSaverName, nil)
	if len(updates) != 0 || len(skipped) != 0 {
		t.Fatalf("空列表：%+v %+v", updates, skipped)
	}
	if got := jsonAnyStrings(nil); len(got) != 0 {
		t.Fatalf("null 当空：%v", got)
	}
	// JSON 里的数字是 float64：当字符串认；null 丢掉
	if got := jsonAnyStrings([]any{"Nfo", float64(3), nil}); len(got) != 2 || got[1] != "3" {
		t.Fatalf("数字要认、null 丢掉：%v", got)
	}
}

// 不知道 Emby 里该写哪个写法（插件不在）时：一个库都不改，全部记成跳过，绝不硬写本地常量
func TestPlanSaverFixNoSaverName(t *testing.T) {
	folders := saverFixFolders(t, `[
	  {"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"合集","ItemId":"2","CollectionType":"boxsets","LibraryOptions":{"MetadataSavers":[]}}
	]`)
	updates, skipped := planSaverFix(folders, "", nil)
	if len(updates) != 0 {
		t.Fatalf("插件不在时不该改任何库：%+v", updates)
	}
	if len(skipped) != 2 {
		t.Fatalf("每个库都记成跳过：%+v", skipped)
	}
	for _, s := range skipped {
		if !strings.Contains(s.Reason, vicetkNfoSaverName) {
			t.Fatalf("%s 的跳过原因要说清是找不到保存器：%q", s.Name, s.Reason)
		}
	}
}

// 交给 Emby 刮的库不碰：这些库本来就该由 Emby 写本地 NFO，换成 VICETK NFO + SaveLocalMetadata=true
// 是用户没点过的静默行为变更。混库（一个 Emby 库覆盖了刮削方式不同的几个本站库）无法两全，宁可不动
func TestPlanSaverFixSkipsEmbyScrapeLibs(t *testing.T) {
	folders := saverFixFolders(t, `[
	  {"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"剧集","ItemId":"2","CollectionType":"tvshows","LibraryOptions":{"MetadataSavers":["VICETK NFO"]}},
	  {"Name":"动漫","ItemId":"3","CollectionType":"tvshows","LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"纪录","ItemId":"4","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}}
	]`)
	// 名字 → 刮削方式（照着 embyFolderScrapeModes 会给出的东西）
	modes := map[string][]string{
		"电影": {libScrapeOff},                // 全 off：不动
		"剧集": {libScrapeAuto},               // 全本站刮：照改（这里本来是目标状态，会以"已经是"跳过）
		"动漫": {libScrapeOff, libScrapeAuto}, // 混库：不动
		"纪录": nil,                           // 换算不出：照改
	}
	modesOf := func(f map[string]any) []string { return modes[jsonAnyString(f["Name"])] }
	updates, skipped := planSaverFix(folders, vicetkNfoSaverName, modesOf)

	upNames := map[string]bool{}
	for _, u := range updates {
		upNames[u.Name] = true
	}
	if len(updates) != 1 || !upNames["纪录"] {
		t.Fatalf("只该改「纪录」（modes 为空 = 不归本站管，跟随大流）：%+v", updates)
	}
	reason := map[string]string{}
	for _, s := range skipped {
		reason[s.Name] = s.Reason
	}
	if !strings.Contains(reason["电影"], "Emby 刮削") {
		t.Fatalf("全 off 的库要说清是交给 Emby 刮：%q", reason["电影"])
	}
	if !strings.Contains(reason["电影"], "Nfo 写入器") {
		t.Fatalf("全 off 的库要说明保留自带 Nfo：%q", reason["电影"])
	}
	if !strings.Contains(reason["动漫"], "不一致") {
		t.Fatalf("混库要说清刮削方式不一致：%q", reason["动漫"])
	}
	// 全 auto/manual 的库不受这条规则影响（这里只因"已经是目标状态"跳过，不是因刮削方式）
	if !strings.Contains(reason["剧集"], "已经是") {
		t.Fatalf("全本站刮的库不该被刮削方式拦下：%q", reason["剧集"])
	}
}

// 判定顺序：交给 Emby 刮的库**本来就**是只开 VICETK NFO 时，跳过理由必须是「Emby 刮削」那条，
// 不能是「已经是只开 VICETK NFO」——后者会让用户以为这个库达标了，其实是我们主动不动它
// （哪天下决心连 Emby 刮的库也一起换，改动点就在这里）
func TestPlanSaverFixScrapeReasonBeatsIdempotent(t *testing.T) {
	folders := saverFixFolders(t, `[
	  {"Name":"Emby刮且已达标","ItemId":"1","CollectionType":"movies",
	   "LibraryOptions":{"MetadataSavers":["VICETK NFO"],"SaveLocalMetadata":true}}
	]`)
	updates, skipped := planSaverFix(folders, vicetkNfoSaverName,
		func(map[string]any) []string { return []string{libScrapeOff} })
	if len(updates) != 0 {
		t.Fatalf("全 off 的库不该改：%+v", updates)
	}
	if len(skipped) != 1 {
		t.Fatalf("应记成跳过：%+v", skipped)
	}
	if !strings.Contains(skipped[0].Reason, "Emby 刮削") {
		t.Fatalf("理由要说清是「交给 Emby 刮」，不是「已经是目标状态」：%q", skipped[0].Reason)
	}
	if strings.Contains(skipped[0].Reason, "已经是") {
		t.Fatalf("刮削方式的理由要盖过幂等理由：%q", skipped[0].Reason)
	}
}

// 全 auto / 全 manual 的库照改（上半条用例里的「剧集」恰好已是目标状态，这条单独确认真的会写）
func TestPlanSaverFixAllStationScrapeStillFixes(t *testing.T) {
	folders := saverFixFolders(t, `[
	  {"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}}
	]`)
	for _, mode := range [][]string{{libScrapeAuto}, {libScrapeManual}, {libScrapeAuto, libScrapeManual}} {
		updates, skipped := planSaverFix(folders, vicetkNfoSaverName, func(map[string]any) []string { return mode })
		if len(updates) != 1 || len(skipped) != 0 {
			t.Fatalf("modes=%v 应照改：%+v / %+v", mode, updates, skipped)
		}
		if got := updates[0].Options["MetadataSavers"].([]string); len(got) != 1 || got[0] != vicetkNfoSaverName {
			t.Fatalf("modes=%v 写进去的保存器：%v", mode, got)
		}
	}
}

// 接口层：路径映射把 Emby 的目录换回本地、认出这个库是「交给 Emby 刮」的，就别改它。
// 这一条走真 handler（modesOf 由 embyFolderScrapeModes 算），确认接线没错
func TestEmbyLibFixMetadataSaversSkipsOffLibs(t *testing.T) {
	root := filepath.ToSlash(t.TempDir())
	fake := &fakeEmbySavers{raw: `[
	  {"Name":"本站刮","ItemId":"1","CollectionType":"movies","Locations":["/mnt/本站刮"],
	   "LibraryOptions":{"MetadataSavers":["Nfo"]}},
	  {"Name":"Emby刮","ItemId":"2","CollectionType":"movies","Locations":["/mnt/Emby刮"],
	   "LibraryOptions":{"MetadataSavers":["Nfo"]}}
	]`}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	h, router, cfg := mediaLibsSetup(t)
	if err := cfg.SaveSetting("emby", `{"server_url":"`+srv.URL+`","api_key":"k","path_mapping":"`+root+`#/mnt"}`); err != nil {
		t.Fatal(err)
	}
	// 媒体根 + 两个本站库：local 是相对媒体根的目录名（libapiv2 的口径）
	if err := cfg.SaveSetting("full", `{"local_path":"`+root+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := h.saveMediaLibs([]model.Library{
		{ID: 1, Name: "本站刮", Cid: "10", Local: "本站刮", Scrape: libScrapeAuto},
		{ID: 2, Name: "Emby刮", Cid: "20", Local: "Emby刮", Scrape: libScrapeOff},
	}); err != nil {
		t.Fatal(err)
	}
	router.POST("/emby/libraries/fix-metadata-savers", h.EmbyLibFixMetadataSavers)

	code, body := libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusOK {
		t.Fatalf("接口：%d %v", code, body)
	}
	if body["ok"] != float64(1) || len(fake.got) != 1 {
		t.Fatalf("只该改「本站刮」那个：%v，回写 %d 次", body, len(fake.got))
	}
	if fake.got[0]["Id"] != "1" {
		t.Fatalf("改错了库：%v", fake.got[0]["Id"])
	}
	var reason string
	if list, ok := body["skipped"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok && m["name"] == "Emby刮" {
				reason, _ = m["reason"].(string)
			}
		}
	}
	if !strings.Contains(reason, "Emby 刮削") {
		t.Fatalf("「Emby刮」应以「交给 Emby 刮削」跳过，实际 %q", reason)
	}
}

// fakeEmbySavers 假 Emby：一个 GET 列表 + 一个保存器清单 + 一个 POST 回写
type fakeEmbySavers struct {
	mu   sync.Mutex
	raw  string
	got  []map[string]any // 每次回写收到的 body
	fail bool
	// availRaw 覆盖 /Libraries/AvailableOptions 的返回；空 = 默认「装了插件」（清单里有 VICETK NFO）
	availRaw string
}

// fakeEmbyDefaultSavers 装了 Emby.Plugin.Link 的 Emby 的保存器清单
const fakeEmbyDefaultSavers = `{"MetadataSavers":[{"Name":"VICETK NFO"},{"Name":"Nfo"}]}`

func (f *fakeEmbySavers) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/Library/VirtualFolders":
		w.Write([]byte(f.raw))
	case r.URL.Path == "/Libraries/AvailableOptions":
		if f.availRaw != "" {
			w.Write([]byte(f.availRaw))
			return
		}
		w.Write([]byte(fakeEmbyDefaultSavers))
	case r.Method == http.MethodPost && r.URL.Path == "/Library/VirtualFolders/LibraryOptions":
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("boom"))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		f.got = append(f.got, m)
		w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// 端到端：只改目标项、别的字段原样回写；再点一次全部跳过（幂等）
func TestEmbyLibFixMetadataSaversE2E(t *testing.T) {
	fake := &fakeEmbySavers{raw: `[
	  {"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{
	     "MetadataSavers":["Nfo"],"SaveLocalMetadata":false,"MinResumePct":5}},
	  {"Name":"合集","ItemId":"2","CollectionType":"boxsets","LibraryOptions":{"MetadataSavers":[]}}
	]`}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	h, router, cfg := mediaLibsSetup(t)
	if err := cfg.SaveSetting("emby", `{"server_url":"`+srv.URL+`","api_key":"k"}`); err != nil {
		t.Fatal(err)
	}
	router.POST("/emby/libraries/fix-metadata-savers", h.EmbyLibFixMetadataSavers)

	code, body := libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusOK {
		t.Fatalf("接口：%d %v", code, body)
	}
	if body["ok"] != float64(1) {
		t.Fatalf("改 1 个：%v", body)
	}
	if len(fake.got) != 1 {
		t.Fatalf("只回写一次：%d", len(fake.got))
	}
	lo := fake.got[0]["LibraryOptions"].(map[string]any)
	if got := lo["MetadataSavers"].([]any); len(got) != 1 || got[0] != vicetkNfoSaverName {
		t.Fatalf("回写的保存器：%v", got)
	}
	if lo["SaveLocalMetadata"] != true || lo["MinResumePct"] != float64(5) {
		t.Fatalf("其余字段要原样带回：%v", lo)
	}
	if fake.got[0]["Id"] != "1" {
		t.Fatalf("body 要带 Id：%v", fake.got[0])
	}

	// 第二次：库里已经是目标状态，什么都不改
	fake.raw = `[{"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["VICETK NFO"],"SaveLocalMetadata":true}}]`
	fake.got = nil
	code, body = libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusOK || body["ok"] != float64(0) || len(fake.got) != 0 {
		t.Fatalf("幂等：%d %v 回写 %d 次", code, body, len(fake.got))
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "VICETK NFO") {
		t.Fatalf("说清楚结果：%q", msg)
	}

	// Emby 回写失败：算进 failed，不整体报错
	fake.raw = `[{"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}}]`
	fake.fail = true
	fake.got = nil
	code, body = libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusOK || body["ok"] != float64(0) {
		t.Fatalf("失败也要正常返回：%d %v", code, body)
	}
	if failed, _ := body["failed"].([]any); len(failed) != 1 {
		t.Fatalf("记一条失败：%v", body["failed"])
	}
}

// 没配 Emby 直接说清楚
func TestEmbyLibFixMetadataSaversNoEmby(t *testing.T) {
	h, router, _ := mediaLibsSetup(t)
	gin.SetMode(gin.TestMode)
	router.POST("/emby/libraries/fix-metadata-savers", h.EmbyLibFixMetadataSavers)
	code, body := libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "Emby") {
		t.Fatalf("没配 Emby：%d %v", code, body)
	}
}

// 插件没装 / 没启用（AvailableOptions 里没有 VICETK NFO）：400，一个库都不改、零回写。
// 硬写进去 Emby 会存下指向不存在插件的保存器：谁都不写 NFO，界面上却像是设好了
func TestEmbyLibFixMetadataSaversNoPlugin(t *testing.T) {
	fake := &fakeEmbySavers{
		raw:      `[{"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}}]`,
		availRaw: `{"MetadataSavers":[{"Name":"Nfo"},{"Name":"Emby XML"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	h, router, cfg := mediaLibsSetup(t)
	if err := cfg.SaveSetting("emby", `{"server_url":"`+srv.URL+`","api_key":"k"}`); err != nil {
		t.Fatal(err)
	}
	router.POST("/emby/libraries/fix-metadata-savers", h.EmbyLibFixMetadataSavers)

	code, body := libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusBadRequest {
		t.Fatalf("插件不在应 400：%d %v", code, body)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, vicetkNfoSaverName) || !strings.Contains(msg, "插件") {
		t.Fatalf("错误文案要说清是插件没装：%q", msg)
	}
	if len(fake.got) != 0 {
		t.Fatalf("一个库都不该回写：%+v", fake.got)
	}
}

// 插件在、但写法跟本地常量不一样（大小写 / 空格）：回写 body 里要用 Emby 那个写法
func TestEmbyLibFixMetadataSaversUsesEmbySpelling(t *testing.T) {
	const emitSpelling = "  vicetk nfo "
	fake := &fakeEmbySavers{
		raw:      `[{"Name":"电影","ItemId":"1","CollectionType":"movies","LibraryOptions":{"MetadataSavers":["Nfo"]}}]`,
		availRaw: `{"MetadataSavers":[{"Name":"Nfo"},{"Name":"  vicetk nfo "}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	h, router, cfg := mediaLibsSetup(t)
	if err := cfg.SaveSetting("emby", `{"server_url":"`+srv.URL+`","api_key":"k"}`); err != nil {
		t.Fatal(err)
	}
	router.POST("/emby/libraries/fix-metadata-savers", h.EmbyLibFixMetadataSavers)

	code, body := libHTTPDo(t, router, http.MethodPost, "/emby/libraries/fix-metadata-savers", "{}")
	if code != http.StatusOK || body["ok"] != float64(1) {
		t.Fatalf("接口：%d %v", code, body)
	}
	if len(fake.got) != 1 {
		t.Fatalf("应回写一次：%d", len(fake.got))
	}
	lo := fake.got[0]["LibraryOptions"].(map[string]any)
	got := lo["MetadataSavers"].([]any)
	if len(got) != 1 || got[0] != emitSpelling {
		t.Fatalf("回写要用 Emby 给的写法 %q，实际 %v", emitSpelling, got)
	}
}
