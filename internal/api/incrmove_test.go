package api

import (
	"os"
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

// 「移动 / 改名 = 删除旧位置 > 新增新位置」——增量同步这一侧的两半。
//
// 用户的口径：网盘内媒体目录里的影片目录移动、改名、文件增减都算增量；
// 其中移动与改名等价于「先删旧、再建新」。旧的那一半原来只在「同步一个目录」里做，
// 增量同步没有，于是目录一改名就留一颗幽灵：新位置 STRM 是好的，
// 旧位置的 STRM 与空目录还在，海报墙继续显示一部已经搬走的剧。

// writeRelFile 在 root 下按 / 分隔的相对路径造一个文件（redoclean_test.go 的
// writeTestFile 收的是完整路径，这里包一层免得每处都 FromSlash）
func writeRelFile(t *testing.T, root, rel string) {
	t.Helper()
	writeTestFile(t, filepath.Join(root, filepath.FromSlash(rel)))
}

// 整部剧被移出媒体库（搬进冗余 / 已存在 / 普通目录）：本地只剩「删除」这一半。
//
// 不处理的话，海报墙会一直显示这部已经不在库里的剧，失效 STRM 检测也找不到它 ——
// 台账还在、本地文件也还在，看起来一切正常。
func TestIncrUnknownMoveRemainsPending(t *testing.T){
 h,d,p:=newIncrTestEnv(t,"unknown-move.db");d.abs["o1"]="/其他/冗余";d.pages=[][]lifeEvent{{{ID:"unresolved-1",Type:evMove,FileID:"unknown-dir",Cid:"o1",FileName:"国际机场(系列)",FileCat:"0",Time:"100"}}}
 sum,e:=h.executeIncrementalSyncWith(d,p);if e!=nil{t.Fatal(e)};var event model.SyncEvent;h.DB.Where("event_id = ?","unresolved-1").First(&event);if event.Status!="pending"||sum.PendingLeft!=1{t.Fatalf("未定位的移动事件不能消费: %+v %+v",event,sum)}
}
func TestIncrMoveDirOutOfLibraryDeletesLocal(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_moveout.db")
	const oldRel = "媒体库/剧集/X"
	for _, rel := range []string{oldRel + "/Season 1/E01.strm", oldRel + "/tvshow.nfo"} {
		writeRelFile(t, p.LocalPath, rel)
	}
	if err := h.DB.Create(&model.SyncedFile{
		FileID: "f1", PickCode: "pc1", RelPath: oldRel + "/Season 1/E01.strm", Kind: "video",
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 路径缓存记着它原来在库内；新位置在库外
	d.cachedAbs["dirX"] = "/影视/剧集/X"
	d.abs["o1"] = "/其他/冗余"
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evMove, FileID: "dirX", Cid: "o1", FileName: "X", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, filepath.FromSlash(oldRel))); !os.IsNotExist(err) {
		t.Fatalf("移出媒体库后本地旧目录还在: %v", err)
	}
	var left int64
	h.DB.Model(&model.SyncedFile{}).Where("file_id = ?", "f1").Count(&left)
	if left != 0 {
		t.Fatalf("台账里还留着这部已经搬走的剧（%d 行）", left)
	}
	if sum.Moved == 0 {
		t.Fatalf("账单里该记一笔移改：%+v", sum)
	}
	// 整部剧被挪出媒体库 = 库里少了这部片：要推「网盘删除/移出媒体库」通知。
	// （2026-12-05 用户口径：把片子挪去 云下载 后 TG 一条都没有，回来问「删库怎么没通知」。
	//  库内改名/移动仍是回声，只有「移出库」这一半算删除）
	if len(d.panDeleted) == 0 {
		t.Fatalf("移出媒体库应推网盘删除通知（库里少了这部片）: %+v", d.panDeleted)
	}
}

// 目录改名、且路径缓存里没有旧位置时，靠台账 fid 把旧位置收掉。
//
// 这是缓存不可靠时的主路径（缓存过期、重启、升级前就在库里的老目录）：
// 115 改名不改 file_id，同名同 fid 出现在新路径上，台账里记的旧路径就是别删的地方。
func TestIncrRenameDirRebuildsAndCleansOld(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_rename.db")
	const (
		oldRel = "媒体库/剧集/X"
		newRel = "媒体库/剧集/Y"
	)
	writeRelFile(t, p.LocalPath, oldRel+"/Season 1/E01.strm")
	writeRelFile(t, p.LocalPath, oldRel+"/tvshow.nfo")
	if err := h.DB.Create(&model.SyncedFile{
		FileID: "f1", PickCode: "pc1", RelPath: oldRel + "/Season 1/E01.strm", Kind: "video",
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 缓存里没有 dirX → movedFrom 为空，只能靠台账认出旧位置
	d.rel["dirX"] = "剧集/Y"
	d.walkFiles["dirX"] = []remoteFile{{Fid: "f1", Name: "E01.mkv", PickCode: "pc1"}}
	d.applyHook = func(videos, assets []remoteFile, localPath, domain, format, dirLabel string) applyStats {
		return applySyncResults(h.DB, nil, videos, assets, localPath, domain, format, false, false, dirLabel, tombstoneSet{})
	}
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evFolderRename, FileID: "dirX", Cid: "d1", FileName: "Y", FileCat: "0", Time: "100"},
	}}

	if _, err := h.executeIncrementalSyncWith(d, p); err != nil {
		t.Fatal(err)
	}
	// 「新增」那一半：新位置该有 STRM
	if _, err := os.Stat(filepath.Join(p.LocalPath, filepath.FromSlash(newRel+"/E01.strm"))); err != nil {
		t.Fatalf("改名后新位置没有生成 STRM: %v", err)
	}
	// 「删除」那一半：旧 STRM 与旧目录都该没了
	if _, err := os.Stat(filepath.Join(p.LocalPath, filepath.FromSlash(oldRel))); !os.IsNotExist(err) {
		t.Fatalf("旧目录还残留着（海报墙会一直显示旧名字）: %v", err)
	}
	// 台账只剩新路径这一行
	var rows []model.SyncedFile
	h.DB.Where("file_id = ?", "f1").Find(&rows)
	if len(rows) != 1 || rows[0].RelPath != newRel+"/E01.strm" {
		t.Fatalf("台账应只留新路径一行，实际: %+v", rows)
	}
}

// 目录整体搬到库里另一个分类：本地目录跟着搬，且旧分类下不留壳。
func TestIncrMoveDirInsideLibraryRelocates(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_movein.db")
	const (
		oldRel = "媒体库/剧集/X"
		newRel = "媒体库/电影/X"
	)
	writeRelFile(t, p.LocalPath, oldRel+"/E01.strm")
	if err := h.DB.Create(&model.SyncedFile{
		FileID: "f1", PickCode: "pc1", RelPath: oldRel + "/E01.strm", Kind: "video",
	}).Error; err != nil {
		t.Fatal(err)
	}
	d.cachedAbs["dirX"] = "/影视/剧集/X"
	d.abs["move1"] = "/影视/电影"
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evMove, FileID: "dirX", Cid: "move1", FileName: "X", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, filepath.FromSlash(newRel+"/E01.strm"))); err != nil {
		t.Fatalf("本地目录没跟着搬到新分类: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, filepath.FromSlash(oldRel))); !os.IsNotExist(err) {
		t.Fatalf("旧分类下还留着壳: %v", err)
	}
	var rows []model.SyncedFile
	h.DB.Where("file_id = ?", "f1").Find(&rows)
	if len(rows) != 1 || rows[0].RelPath != newRel+"/E01.strm" {
		t.Fatalf("台账没换到新前缀: %+v", rows)
	}
	if sum.Moved == 0 {
		t.Fatalf("账单里该记一笔移改：%+v", sum)
	}
}

// cleanStaleAfterMove 只认「同一个 fid 换了路径」：没有换路径的一个都不能删。
//
// 这条锁住它是「删除 > 新增」里可靠的那一半 —— 不按名字猜、不按前缀扫，
// 所以库内同名同前缀的别的片子不会被连带。
func TestCleanStaleAfterMoveOnlyTouchesMovedFids(t *testing.T) {
	h, _, _ := newIncrTestEnv(t, "incr_cleanstale.db")
	root := t.TempDir()
	const lib = "媒体库"
	for _, rel := range []string{
		lib + "/剧集/A/E01.strm",
		lib + "/剧集/A/E02.strm",
		lib + "/剧集/A2/E01.strm", // 同前缀的另一部剧，不能连带
	} {
		writeRelFile(t, root, rel)
	}
	before := map[string]string{
		"f1": lib + "/剧集/A/E01.strm",
		"f2": lib + "/剧集/A/E02.strm",
		"f3": lib + "/剧集/A2/E01.strm",
	}
	after := map[string]string{
		"f1": lib + "/剧集/B/E01.strm", // 只有它换了位置
		"f2": lib + "/剧集/A/E02.strm", // 没换
		"f3": lib + "/剧集/A2/E01.strm",
	}
	deleted, moved, echo := h.cleanStaleAfterMove(root, lib, before, after)
	if moved != 1 || len(deleted) != 1 {
		t.Fatalf("只该清掉换了位置的那一个，实际 moved=%d deleted=%v", moved, deleted)
	}
	if !echo[lib+"/剧集/B/E01.strm"] {
		t.Fatalf("换了位置的 fid 要算 echo（同一部片换了名字，不该再交给自动刮削）: %v", echo)
	}
	// 路径原样重建的不算 echo：本地 STRM 被删掉后重新同步就是这个形态，
	// 这时片目目录往往整个丢了，正是最需要重新刮的时候。
	// 严格「old != now」才认，否则刮削会被误挡（实测：手动删一个 strm 再同步，刮削一次都没跑）
	if echo[lib+"/剧集/A/E02.strm"] {
		t.Fatalf("路径没变的重建不该算 echo: %v", echo)
	}
	for rel, want := range map[string]bool{
		lib + "/剧集/A/E01.strm":  false, // 换走了 → 删
		lib + "/剧集/A/E02.strm":  true,  // 没换 → 留
		lib + "/剧集/A2/E01.strm": true,  // 同前缀的邻居 → 留
	} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if got := err == nil; got != want {
			t.Errorf("%s 存在=%v，预期 %v", rel, got, want)
		}
	}
}

// 旧路径还被台账里别的行占着时不能删（同基名换写法、两个文件互换路径）
func TestCleanStaleAfterMoveKeepsSharedPath(t *testing.T) {
	h, _, _ := newIncrTestEnv(t, "incr_cleanstale_shared.db")
	root := t.TempDir()
	const lib = "媒体库"
	writeRelFile(t, root, lib+"/剧集/A/E01.strm")
	// 台账里这一行仍占着旧路径（别的 fid）
	if err := h.DB.Create(&model.SyncedFile{
		FileID: "f9", PickCode: "pc9", RelPath: lib + "/剧集/A/E01.strm", Kind: "video",
	}).Error; err != nil {
		t.Fatal(err)
	}
	deleted, moved, _ := h.cleanStaleAfterMove(root, lib,
		map[string]string{"f1": lib + "/剧集/A/E01.strm"},
		map[string]string{"f1": lib + "/剧集/B/E01.strm"})
	if moved != 0 || len(deleted) != 0 {
		t.Fatalf("旧路径有别的行占着时不该删，实际 moved=%d deleted=%v", moved, deleted)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(lib+"/剧集/A/E01.strm"))); err != nil {
		t.Fatalf("文件被误删: %v", err)
	}
}
