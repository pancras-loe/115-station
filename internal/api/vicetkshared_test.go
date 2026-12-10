package api

// VICETK: 统一待整理目录测试（vicetkshared.go）
//
// 覆盖：共享根追加（首个 run、去重）、跨库路由（规则 library 键 / 媒体类型映射 /
// 兜底）、useLib 切库同步 libID。

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

func vicetkSharedTestDB(t *testing.T) {
	t.Helper()
	prev := model.DB
	t.Cleanup(func() { model.DB = prev })
	db, err := model.InitDB(filepath.Join(t.TempDir(), "shared.db"))
	if err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	model.DB = db
	t.Cleanup(func() {
		if sqlDB, e := db.DB(); e == nil {
			sqlDB.Close()
		}
	})
}

func vicetkSetShared(cid string) {
	model.DB.Create(&model.Setting{Key: vicetkSharedPendingSetting, Value: cid})
}

func vicetkSetTypeMap(m map[string]string) {
	b, _ := json.Marshal(m)
	model.DB.Create(&model.Setting{Key: vicetkTypeLibMapSetting, Value: string(b)})
}

func TestVicetkSharedDisabledByDefault(t *testing.T) {
	vicetkSharedTestDB(t)
	if vicetkSharedPendingEnabled() {
		t.Error("未配置时共享模式应关闭")
	}
	runs := []orgRun{{cfg: &OrgConfig{Pending: "lib-pending"}}}
	if vicetkAppendSharedPending(runs) {
		t.Error("未启用时不应追加共享根")
	}
}

func TestVicetkAppendSharedPendingFirstRun(t *testing.T) {
	vicetkSharedTestDB(t)
	vicetkSetShared("shared-cid")
	runs := []orgRun{
		{cfg: &OrgConfig{Pending: "lib1-pending", Library: "lib1"}},
		{cfg: &OrgConfig{Pending: "lib2-pending", Library: "lib2"}},
	}
	if !vicetkAppendSharedPending(runs) {
		t.Fatal("应追加共享根")
	}
	got := runs[0].cfg
	if got.Pending != "shared-cid" || got.ShareCid != "shared-cid" {
		t.Errorf("首个 run 的扫描根应为共享目录: %+v", got)
	}
	if got.Library != "lib1" {
		t.Errorf("Library 应保持首库不变: %+v", got)
	}
	// 第二个 run 不受影响
	if runs[1].cfg.Pending != "lib2-pending" {
		t.Errorf("其他 run 不应被改: %+v", runs[1].cfg)
	}
}

func TestVicetkAppendSharedSkipsDup(t *testing.T) {
	vicetkSharedTestDB(t)
	vicetkSetShared("lib1-pending") // 共享根恰是首库转存目录
	runs := []orgRun{{cfg: &OrgConfig{Pending: "lib1-pending"}}}
	// 首个 run 扫描根已是共享根：返回 true（已覆盖），但不得改写 cfg
	if !vicetkAppendSharedPending(runs) {
		t.Fatal("首 run 已是共享根应返回 true（覆盖状态）")
	}
	if runs[0].cfg.Pending != "lib1-pending" {
		t.Errorf("首 run 配置不应被改写: %+v", runs[0].cfg)
	}
}

func TestVicetkRouteLibByRuleLibrary(t *testing.T) {
	vicetkSharedTestDB(t)
	routeVal, ok := vicetkRouteLibFor(&OrgConfig{}, "movie", "电影")
	if !ok || routeVal != "电影" {
		t.Errorf("规则的 library 键应直接作为路由值: %q %v", routeVal, ok)
	}
}

func TestVicetkRouteLibByTypeMap(t *testing.T) {
	vicetkSharedTestDB(t)
	vicetkSetTypeMap(map[string]string{"movie": "电影", "tv": "电视剧"})
	routeVal, ok := vicetkRouteLibFor(&OrgConfig{}, "tv", "")
	if !ok || routeVal != "电视剧" {
		t.Errorf("媒体类型映射应生效: %q %v", routeVal, ok)
	}
	// 规则 library 优先于映射表
	routeVal, ok = vicetkRouteLibFor(&OrgConfig{}, "tv", "外语电视剧")
	if !ok || routeVal != "外语电视剧" {
		t.Errorf("规则 library 应优先于映射表: %q %v", routeVal, ok)
	}
}

func TestVicetkRouteLibNoFallback(t *testing.T) {
	vicetkSharedTestDB(t)
	if _, ok := vicetkRouteLibFor(&OrgConfig{}, "movie", ""); ok {
		t.Error("无规则 library 也无映射表时应返回 false（保持 PinLib 原行为）")
	}
}

func TestVicetkPickLibRoutesByMediaType(t *testing.T) {
	vicetkSharedTestDB(t)
	// 库表：电影、电视剧 两个库
	movieLib := model.Library{Name: "电影", Account: acctMain, Cid: "cid-movie", Local: "电影", Sort: 0}
	tvLib := model.Library{Name: "电视剧", Account: acctMain, Cid: "cid-tv", Local: "电视剧", Sort: 1}
	model.DB.Create(&movieLib)
	model.DB.Create(&tvLib)
	vicetkSetShared("shared-pending")
	vicetkSetTypeMap(map[string]string{"movie": "电影", "tv": "电视剧"})

	cfg := &OrgConfig{
		Library: movieLib.Cid, LibID: movieLib.ID, PinLib: true, Pending: "shared-pending",
		OtherLibs: []string{tvLib.Cid}, // 跨库路由的 roots：主库 + OtherLibs
	}
	sink := &orgSink{}
	ctx := &orgCtx{cfg: cfg, sink: sink, held: map[string]*awaitingRef{}, mediaType: "tv"}

	// 规则没写 library、媒体类型是 tv → 应路由到「电视剧」库
	category, err := ctx.classify(&TmdbMedia{TmdbID: 99, MediaType: "tv", Title: "某剧"})
	if err != nil {
		t.Fatalf("classify 失败: %v", err)
	}
	_ = category
	if sink.cur != tvLib.Cid {
		t.Errorf("共享模式下 tv 应落电视剧库: sink.cur=%q 期望 %q", sink.cur, tvLib.Cid)
	}
	if sink.libID != tvLib.ID {
		t.Errorf("useLib 应同步 libID: %d 期望 %d", sink.libID, tvLib.ID)
	}
}

func TestVicetkPickLibPinLibWithoutShared(t *testing.T) {
	vicetkSharedTestDB(t)
	movieLib := model.Library{Name: "电影", Account: acctMain, Cid: "cid-movie", Local: "电影", Sort: 0}
	model.DB.Create(&movieLib)
	// 未开共享模式 → PinLib 原行为，始终落主库
	cfg := &OrgConfig{Library: movieLib.Cid, LibID: movieLib.ID, PinLib: true, Pending: "own-pending"}
	sink := &orgSink{}
	ctx := &orgCtx{cfg: cfg, sink: sink, held: map[string]*awaitingRef{}, mediaType: "tv"}
	if _, err := ctx.classify(&TmdbMedia{TmdbID: 100, MediaType: "tv", Title: "某剧"}); err != nil {
		t.Fatalf("classify 失败: %v", err)
	}
	if sink.cur != "" {
		t.Errorf("未开共享模式应保持主库（cur 空）: %q", sink.cur)
	}
}
