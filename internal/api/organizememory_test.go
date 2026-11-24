package api

// VICETK: 分类记忆测试（organizememory.go）
//
// 覆盖：命中沿用、没整理过返回 nil、库被删记忆失效、状态过滤（只认 success + dir）。

import (
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

func vicetkMemoryTestDB(t *testing.T) {
	t.Helper()
	prev := model.DB
	t.Cleanup(func() { model.DB = prev })
	db, err := model.InitDB(filepath.Join(t.TempDir(), "mem.db"))
	if err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	model.DB = db
	// SQLite 连接不关会导致 t.TempDir() 清理失败（Windows 文件占用）
	t.Cleanup(func() {
		if sqlDB, e := db.DB(); e == nil {
			sqlDB.Close()
		}
	})
}

func vicetkSeedLib(t *testing.T) model.Library {
	t.Helper()
	lib := model.Library{Name: "电影", Account: acctMain, Cid: "lib-1", Local: "电影", SchemeID: 0, Sort: 0}
	if err := model.DB.Create(&lib).Error; err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	return lib
}

func vicetkSeedRecord(tmdbID int, status, kind string) {
	model.DB.Create(&model.OrganizeRecord{
		Source: "某剧/", SourceKind: kind, Status: status,
		TmdbID: tmdbID, MediaType: "tv", Category: "动漫番剧",
		TargetDir: "电影/动漫番剧/某剧 (2020)", TargetCid: "dir-9", LibCid: "", LibID: 0,
	})
}

func TestVicetkRecallCategoryMemoryHit(t *testing.T) {
	vicetkMemoryTestDB(t)
	vicetkSeedLib(t)
	vicetkSeedRecord(42, "success", "dir")

	mem := vicetkRecallCategoryMemory(42, "tv")
	if mem == nil {
		t.Fatal("命中过整理记录，不该返回 nil")
	}
	if mem.Category != "动漫番剧" || mem.TargetDir != "电影/动漫番剧/某剧 (2020)" {
		t.Errorf("记忆内容不对: %+v", mem)
	}
}

func TestVicetkRecallCategoryMemoryMiss(t *testing.T) {
	vicetkMemoryTestDB(t)
	vicetkSeedLib(t)
	if mem := vicetkRecallCategoryMemory(999, "tv"); mem != nil {
		t.Error("没整理过的片不该有记忆")
	}
	// failed 状态不算
	vicetkSeedRecord(43, "failed", "dir")
	if mem := vicetkRecallCategoryMemory(43, "tv"); mem != nil {
		t.Error("failed 记录不该命中")
	}
	// 文件级条目不算（ETK 同口径：只按目录条目沿用）
	vicetkSeedRecord(44, "success", "file")
	if mem := vicetkRecallCategoryMemory(44, "tv"); mem != nil {
		t.Error("file 级记录不该命中（文件级分类记忆按 ETK 口径禁用）")
	}
}

func TestVicetkRecallCategoryMemoryLibGone(t *testing.T) {
	vicetkMemoryTestDB(t)
	// 不建库：记录的 LibCid 空=主库，但媒体库表是空的 → 记忆失效
	vicetkSeedRecord(45, "success", "dir")
	if mem := vicetkRecallCategoryMemory(45, "tv"); mem != nil {
		t.Error("媒体库表为空时记忆应失效")
	}
}

func TestVicetkRecallCategoryMemoryLocalMismatch(t *testing.T) {
	vicetkMemoryTestDB(t)
	// 库的本地根改成「剧集」，记忆里的目录是「动漫番剧/...」开头不匹配 → 失效
	lib := model.Library{Name: "剧集", Account: acctMain, Cid: "lib-2", Local: "剧集", Sort: 0}
	model.DB.Create(&lib)
	vicetkSeedRecord(46, "success", "dir")
	if mem := vicetkRecallCategoryMemory(46, "tv"); mem != nil {
		t.Errorf("本地根不匹配应失效，得到 %+v", mem)
	}
}

func TestVicetkClassifyMemoryOverridesRules(t *testing.T) {
	vicetkMemoryTestDB(t)
	lib := vicetkSeedLib(t) // Local = "电影"

	// 记录 TargetDir 以库 Local 开头（vicetkSeedRecord 已对齐），记忆应命中并沿用
	vicetkSeedRecord(47, "success", "dir")

	// enterLib 会解引用 sink.useLib，测试用最小 orgSink（不落盘、无网盘操作）
	cfg := &OrgConfig{Library: lib.Cid, PinLib: true}
	sink := &orgSink{}
	ctx := &orgCtx{cfg: cfg, sink: sink, held: map[string]*awaitingRef{}}
	media := &TmdbMedia{TmdbID: 47, MediaType: "tv", Title: "某剧", Year: "2020"}
	category, err := ctx.classify(media)
	if err != nil {
		t.Fatalf("classify 失败: %v", err)
	}
	if category != "动漫番剧" {
		t.Errorf("应沿用记忆分类「动漫番剧」，得到 %q", category)
	}
	if sink.cur != "" {
		t.Errorf("主库时 sink.cur 应为空串，得到 %q", sink.cur)
	}
}
