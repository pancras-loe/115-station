package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// ==================== QA 独立验证：批量修正的数据完整性 / 误伤面 / 默认值回退 ====================

// realVirtualFolders 测试机上 Emby /Library/VirtualFolders 的真实快照（2026-12-05 抓取）。
// 用它而不是手搓 JSON：手搓的样本很容易漏掉 Emby 真实返回的字段（64 个 LibraryOptions 键）。
func realVirtualFolders(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/emby_virtualfolders_real.json")
	if err != nil {
		t.Fatalf("读真实快照：%v", err)
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("解析真实快照：%v", err)
	}
	if len(out) != 6 {
		t.Fatalf("快照里应有 6 个库：%d", len(out))
	}
	return out
}

// 名字 → 库原始 JSON，方便断言
func folderByName(t *testing.T, folders []map[string]any, name string) map[string]any {
	t.Helper()
	for _, f := range folders {
		if jsonAnyString(f["Name"]) == name {
			return f
		}
	}
	t.Fatalf("快照里没有库 %q", name)
	return nil
}

// R3：真实数据上跑一遍 planSaverFix，改 / 跳的名单和理由要跟预期一致。
func TestPlanSaverFixRealSnapshotRouting(t *testing.T) {
	folders := realVirtualFolders(t)
	updates, skipped := planSaverFix(folders, vicetkNfoSaverName, nil)

	var upNames []string
	for _, u := range updates {
		upNames = append(upNames, u.Name)
	}
	sort.Strings(upNames)
	wantUp := []string{"动漫电影", "动漫连番", "外语电视剧", "中文电视剧"}
	sort.Strings(wantUp)
	if !reflect.DeepEqual(upNames, wantUp) {
		t.Fatalf("要改的库：got %v want %v", upNames, wantUp)
	}

	skipReason := map[string]string{}
	for _, s := range skipped {
		skipReason[s.Name] = s.Reason
	}
	if len(skipReason) != 2 {
		t.Fatalf("应跳过 2 个（电影 / 合集）：%+v", skipped)
	}
	if !strings.Contains(skipReason["电影"], "已经是只开") {
		t.Fatalf("电影应因“已经是目标状态”跳过：%q", skipReason["电影"])
	}
	if !strings.Contains(skipReason["合集"], "boxsets") {
		t.Fatalf("合集应因 collectionType 跳过：%q", skipReason["合集"])
	}
}

// R2 核心：改出来的 Options 必须与 Emby 原始 LibraryOptions 逐字段相等，
// 只有 MetadataSavers / SaveLocalMetadata 两处不同；一个字段都不能丢。
func TestPlanSaverFixRealSnapshotFieldCompleteness(t *testing.T) {
	folders := realVirtualFolders(t)
	updates, _ := planSaverFix(folders, vicetkNfoSaverName, nil)
	if len(updates) == 0 {
		t.Fatal("没有要改的库")
	}
	for _, u := range updates {
		orig := folderByName(t, folders, u.Name)["LibraryOptions"].(map[string]any)

		// (1) 键集合必须完全一致（少一个 = 丢字段；多一个 = 凭空造字段）
		wantKeys := map[string]bool{}
		for k := range orig {
			wantKeys[k] = true
		}
		gotKeys := map[string]bool{}
		for k := range u.Options {
			gotKeys[k] = true
		}
		if !reflect.DeepEqual(wantKeys, gotKeys) {
			t.Fatalf("%s：字段集合变了。丢=%v 多=%v",
				u.Name, diffKeys(wantKeys, gotKeys), diffKeys(gotKeys, wantKeys))
		}

		// (2) 除两项外每个字段逐一相等
		for k, want := range orig {
			if k == "MetadataSavers" || k == "SaveLocalMetadata" {
				continue
			}
			if got := u.Options[k]; !reflect.DeepEqual(got, want) {
				t.Fatalf("%s 的 %s 被改动了：want %#v got %#v", u.Name, k, want, got)
			}
		}

		// (3) 两项被改成了目标值
		if got := u.Options["MetadataSavers"].([]string); len(got) != 1 || got[0] != vicetkNfoSaverName {
			t.Fatalf("%s 保存器：%v", u.Name, got)
		}
		if u.Options["SaveLocalMetadata"] != true {
			t.Fatalf("%s SaveLocalMetadata：%v", u.Name, u.Options["SaveLocalMetadata"])
		}

		// (4) 真发出去的是 JSON：非 ASCII、嵌套结构都要能编码，且字段一个不少
		b, err := json.Marshal(map[string]any{"Id": u.ID, "LibraryOptions": u.Options})
		if err != nil {
			t.Fatalf("%s 编码失败：%v", u.Name, err)
		}
		var round map[string]any
		if err := json.Unmarshal(b, &round); err != nil {
			t.Fatalf("%s 回解失败：%v", u.Name, err)
		}
		lo := round["LibraryOptions"].(map[string]any)
		if len(lo) != len(orig) {
			t.Fatalf("%s 编码后字段数 %d != 原始 %d", u.Name, len(lo), len(orig))
		}
	}
}

// R2 隐患点：浅拷贝导致 TypeOptions 是共享引用。确认 planSaverFix 没有原地改它
// （否则会同时改到 Emby 原 map，虽然本例无害，但一旦有人加“顺手关掉下载器”就会爆）。
func TestPlanSaverFixDoesNotMutateInput(t *testing.T) {
	folders := realVirtualFolders(t)

	// 先把每库原始 LibraryOptions 深拷一份，跑完逐字段比
	before := make(map[string]any, len(folders))
	for _, f := range folders {
		lo, _ := f["LibraryOptions"].(map[string]any)
		b, _ := json.Marshal(lo)
		var cp map[string]any
		_ = json.Unmarshal(b, &cp)
		before[jsonAnyString(f["Name"])] = cp
	}
	// 记住 TypeOptions 的底层切片指针，确认没被替换成新切片
	typeOptPtr := map[string]uintptr{}
	for _, f := range folders {
		if lo, ok := f["LibraryOptions"].(map[string]any); ok {
			if to, ok := lo["TypeOptions"].([]any); ok && len(to) > 0 {
				typeOptPtr[jsonAnyString(f["Name"])] = reflect.ValueOf(to).Pointer()
			}
		}
	}

	_, _ = planSaverFix(folders, vicetkNfoSaverName, nil) // updates 不参与断言，只关心是否污染输入

	for _, f := range folders {
		name := jsonAnyString(f["Name"])
		lo, _ := f["LibraryOptions"].(map[string]any)
		b, _ := json.Marshal(lo)
		var after map[string]any
		_ = json.Unmarshal(b, &after)
		if !reflect.DeepEqual(before[name], after) {
			t.Fatalf("%s 的原始 LibraryOptions 被 planSaverFix 改脏了", name)
		}
		if ptr, ok := typeOptPtr[name]; ok {
			now := reflect.ValueOf(lo["TypeOptions"].([]any)).Pointer()
			if now != ptr {
				t.Fatalf("%s 的 TypeOptions 切片被换掉了（不该发生）", name)
			}
		}
	}
}

// R2 端到端：真实 JSON 喂给假 Emby，捕获实际 POST 的 body，逐字段核对。
func TestFixMetadataSaversRealSnapshotPostBody(t *testing.T) {
	raw, err := os.ReadFile("testdata/emby_virtualfolders_real.json")
	if err != nil {
		t.Fatalf("读快照：%v", err)
	}
	fake := &fakeEmbySavers{raw: string(raw)}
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
	if body["ok"] != float64(4) {
		t.Fatalf("应改 4 个库：%v", body)
	}
	if got := len(fake.got); got != 4 {
		t.Fatalf("应回写 4 次：%d", got)
	}
	if skipped, _ := body["skipped"].([]any); len(skipped) != 2 {
		t.Fatalf("应跳过 2 个：%v", body["skipped"])
	}

	// 每个回写 body 的 LibraryOptions 字段数必须与快照里同名库一致
	orig := map[string]map[string]any{}
	for _, f := range realVirtualFolders(t) {
		lo, _ := f["LibraryOptions"].(map[string]any)
		orig[jsonAnyString(f["Name"])] = lo
	}
	// ItemId -> 库名，用回写 body 里的 Id 对回快照里的名字
	idToName := map[string]string{}
	for _, f := range realVirtualFolders(t) {
		idToName[jsonAnyString(f["ItemId"])] = jsonAnyString(f["Name"])
	}
	for _, g := range fake.got {
		id := jsonAnyString(g["Id"])
		lo := g["LibraryOptions"].(map[string]any)
		target := idToName[id]
		if target == "" {
			// 兜底：LibraryOptions 里没 Id，用 PathInfos 首个路径对
			target = matchByFirstPath(t, orig, lo)
		}
		if target == "" {
			t.Fatalf("回写的库在快照里找不到（Id=%s）", id)
		}
		if len(lo) != len(orig[target]) {
			t.Fatalf("%s：回写字段数 %d != 原始 %d", target, len(lo), len(orig[target]))
		}
		for k, want := range orig[target] {
			if k == "MetadataSavers" || k == "SaveLocalMetadata" {
				continue
			}
			if !reflect.DeepEqual(lo[k], want) {
				t.Fatalf("%s 的 %s 回写变了：want %#v got %#v", target, k, want, lo[k])
			}
		}
	}
}

// matchByFirstPath 用 PathInfos / Location 的首个路径把回写 body 对回快照里的库
func matchByFirstPath(t *testing.T, orig map[string]map[string]any, lo map[string]any) string {
	t.Helper()
	firstPath := ""
	if pis, ok := lo["PathInfos"].([]any); ok && len(pis) > 0 {
		if pi, ok := pis[0].(map[string]any); ok {
			firstPath = jsonAnyString(pi["Path"])
		}
	}
	if firstPath == "" {
		return ""
	}
	for name, o := range orig {
		if pis, ok := o["PathInfos"].([]any); ok && len(pis) > 0 {
			if pi, ok := pis[0].(map[string]any); ok && jsonAnyString(pi["Path"]) == firstPath {
				return name
			}
		}
	}
	return ""
}

// ==================== R5：默认值回退路径 ====================

// avail 读到了、但清单里没有 VICETK NFO：必须回退成空保存器（非 nil）+ SaveLocalMetadata=false，并带一条提醒
func TestBuildEmbyLibOptionsExFallbackNoVicetkSaver(t *testing.T) {
	avail := &embyAvailOpts{MetadataSavers: []embyOptInfo{{Name: "Nfo"}, {Name: "Emby XML"}}}
	opts, warns := buildEmbyLibOptionsEx(avail, embyLibMovies, "station", []string{"/m/x"}, embyLibOptsReq{})

	savers, ok := opts["MetadataSavers"].([]string)
	if !ok {
		t.Fatalf("MetadataSavers 类型不对：%#v", opts["MetadataSavers"])
	}
	if savers == nil {
		t.Fatal("回退时 MetadataSavers 是 nil（Emby 可能不收），应为空数组")
	}
	if len(savers) != 0 {
		t.Fatalf("回退时不该开任何保存器：%v", savers)
	}
	if opts["SaveLocalMetadata"] != false {
		t.Fatalf("回退时 SaveLocalMetadata 应为 false：%v", opts["SaveLocalMetadata"])
	}
	if len(warns) != 1 || !strings.Contains(warns[0], vicetkNfoSaverName) {
		t.Fatalf("回退要带一条提醒：%v", warns)
	}

	// 发出去是 JSON：空数组编码成 []，不是 null
	b, _ := json.Marshal(opts["MetadataSavers"])
	if string(b) != "[]" {
		t.Fatalf("空保存器编码成 %s，应为 []", b)
	}
}

// avail==nil（读不到 AvailableOptions）：照写 VICETK NFO + SaveLocalMetadata=true，无提醒
func TestBuildEmbyLibOptionsExNoAvail(t *testing.T) {
	opts, warns := buildEmbyLibOptionsEx(nil, embyLibTV, "station", []string{"/m/tv"}, embyLibOptsReq{})
	if got := opts["MetadataSavers"].([]string); len(got) != 1 || got[0] != vicetkNfoSaverName {
		t.Fatalf("读不到清单时应照写 %s：%v", vicetkNfoSaverName, got)
	}
	if opts["SaveLocalMetadata"] != true {
		t.Fatalf("读不到清单时 SaveLocalMetadata 应为 true：%v", opts["SaveLocalMetadata"])
	}
	if len(warns) != 0 {
		t.Fatalf("读不到清单不该有提醒：%v", warns)
	}
}

// 清单里有 VICETK NFO：用它自己的写法（大小写/空格以 Emby 为准），开 SaveLocalMetadata。
//
// 注意：这条在未修时是**故意红着的**（QA 2026-12-05 报的 R5 一致性问题）——
// embySaverName 的文档注释写明「拿 Emby 自己的写法而不是本地字面量」，
// 交给 Emby 刮那条分支也确实用了返回的 name，但本站刮削这条分支把返回值丢了、硬写常量。
// 真机当前恰好就叫 "VICETK NFO"，所以零影响；一旦插件改写法就静默失效。
// 修好（用 name）后此用例自动转绿；若决定不修，把它改成断言现状即可。
func TestBuildEmbyLibOptionsExUsesEmbySpelling(t *testing.T) {
	avail := &embyAvailOpts{MetadataSavers: []embyOptInfo{{Name: "Nfo"}, {Name: "  vicetk nfo "}}}
	opts, warns := buildEmbyLibOptionsEx(avail, embyLibMovies, "station", nil, embyLibOptsReq{})
	got := opts["MetadataSavers"].([]string)
	if len(got) != 1 || got[0] != "  vicetk nfo " {
		t.Fatalf("应回用 Emby 给的写法：%v", got)
	}
	if len(warns) != 0 {
		t.Fatalf("找到了不该有提醒：%v", warns)
	}
}

// 交给 Emby 刮（scrape=off）且勾了「让 Emby 写 NFO」：仍用自带 Nfo（旧行为不变）
func TestBuildEmbyLibOptionsExEmbyScrapeKeepsNfo(t *testing.T) {
	avail := &embyAvailOpts{MetadataSavers: []embyOptInfo{{Name: "Nfo"}, {Name: vicetkNfoSaverName}}}
	opts, _ := buildEmbyLibOptionsEx(avail, embyLibMovies, embyScrapeOff, nil, embyLibOptsReq{SaveNfo: true})
	got := opts["MetadataSavers"].([]string)
	if len(got) != 1 || got[0] != "Nfo" {
		t.Fatalf("交给 Emby 刮时应仍开自带 Nfo：%v", got)
	}
	if opts["SaveLocalMetadata"] != true {
		t.Fatalf("勾了写 NFO 时 SaveLocalMetadata 应为 true：%v", opts["SaveLocalMetadata"])
	}
}

// ==================== 小工具 ====================

func diffKeys(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
