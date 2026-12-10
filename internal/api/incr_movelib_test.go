package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ==================== 移出媒体库 = 删除（2026-12-05）====================
//
// 现场：动漫电影/星河战队：入侵 → 网盘根目录。VICETK 的同步根是整个 ESrtm，
// 动漫电影 / 中文电视剧 是它下面的一级分类，所以按同步根判这是「库内改名」：
// 本地 STRM 跟着搬到根目录、Emby 条目当改名清掉、TG 一条删除都没有。
// 这条用例把 Emby 的媒体库目录摆进来，锁住「移出媒体库 → 整树收掉 + 网盘删除通知」

// fakeEmbyVirtualFolders 只认 VirtualFolders 的假 Emby
func fakeEmbyVirtualFolders(t *testing.T, libs []embyMediaFolder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "VirtualFolders") {
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": libs})
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// useEmbyLibs 让增量轮看到一个「本地 = p.LocalPath、Emby = /data」的 Emby 配置
func useEmbyLibs(t *testing.T, localRoot string, libs ...embyMediaFolder) {
	t.Helper()
	srv := fakeEmbyVirtualFolders(t, libs)
	saveEmbySetting(t, nil, map[string]any{
		"kind":            "emby",
		"server_url":      srv.URL,
		"api_key":         "test-key",
		"path_mapping":    localRoot + "#/data",
		"style":           "unix",
		"refresh_enabled": true,
	})
}

// 目录从「电影」搬到同步根（所有媒体库之外）→ 本地旧树整棵收掉 + 按网盘删除通知，
// 而不是搬去根目录当成改名
func TestIncrMoveOutOfEmbyLibraryDeletesTree(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_moveout_lib.db")
	p.NoCoverTail = true // 收尾重画封面另有用例，这里不排
	useEmbyLibs(t, p.LocalPath, embyMediaFolder{ID: "l1", Name: "电影", Locations: []string{"/data/媒体库/电影"}})
	mkTree(t, p.LocalPath, "媒体库/电影/某片/某片.strm", "媒体库/电影/某片/poster.jpg")

	d.cachedAbs["dir-1"] = "/影视/电影/某片" // 旧位置：媒体库里
	d.abs["d2"] = "/影视"                // 新父目录：同步根（Emby 里没有这个库）
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evMove, FileID: "dir-1", Cid: "d2",
			FileName: "某片", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, "媒体库", "电影", "某片")); !os.IsNotExist(err) {
		t.Fatal("移出媒体库后本地旧树应被整棵收掉")
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, "媒体库", "某片")); !os.IsNotExist(err) {
		t.Fatal("不该把目录搬到库根（那是改名，不是移出）")
	}
	if len(d.panDeleted) != 1 {
		t.Fatalf("应按「网盘删除」报一次，实得 %v", d.deleted)
	}
	if d.walkCalls != 0 {
		t.Fatalf("不该回退重遍历，实际遍历了 %d 次", d.walkCalls)
	}
	if sum.Moved != 1 {
		t.Fatalf("应记一次移改，实得 %d", sum.Moved)
	}
}

// 同一个媒体库内部改名 / 挪目录 → 照旧走本地搬迁，绝不能当成移出媒体库删掉
func TestIncrMoveInsideEmbyLibraryRelocates(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_moveinner_lib.db")
	p.NoCoverTail = true
	useEmbyLibs(t, p.LocalPath, embyMediaFolder{ID: "l1", Name: "电影", Locations: []string{"/data/媒体库/电影"}})
	mkTree(t, p.LocalPath, "媒体库/电影/旧名/E01.strm")

	d.cachedAbs["dir-1"] = "/影视/电影/旧名"
	d.abs["d2"] = "/影视/电影"
	d.rel["d2"] = "电影"
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evMove, FileID: "dir-1", Cid: "d2",
			FileName: "新名", FileCat: "0", Time: "100"},
	}}

	if _, err := h.executeIncrementalSyncWith(d, p); err != nil {
		t.Fatal(err)
	}
	if len(d.panDeleted) != 0 {
		t.Fatalf("库内改名不该报网盘删除: %v", d.panDeleted)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, "媒体库", "电影", "新名", "E01.strm")); err != nil {
		t.Fatalf("本地目录应跟着改名: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, "媒体库", "电影", "旧名")); !os.IsNotExist(err) {
		t.Fatal("旧名子树不该残留")
	}
}

// 没配 Emby（或问不到媒体库列表）时不能瞎判：回退老行为（按同步根口径）
func TestIncrMoveOutFallsBackWithoutEmby(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incr_moveout_noemby.db")
	p.NoCoverTail = true
	saveEmbySetting(t, nil, map[string]any{"kind": "emby", "server_url": "", "api_key": ""})
	mkTree(t, p.LocalPath, "媒体库/电影/某片/某片.strm")

	d.cachedAbs["dir-1"] = "/影视/电影/某片"
	d.abs["d2"] = "/影视"
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evMove, FileID: "dir-1", Cid: "d2",
			FileName: "某片", FileCat: "0", Time: "100"},
	}}

	if _, err := h.executeIncrementalSyncWith(d, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, "媒体库", "某片", "某片.strm")); err != nil {
		t.Fatalf("判不了库边界时应沿用同步根口径（库内 = 改走搬迁）: %v", err)
	}
}

// ==================== 封面收尾的合并 ====================

// 连着几轮变动攒成一次重画，且路径去重
func TestIncrCoverTailCoalesces(t *testing.T) {
	incrCoverTail.Lock()
	incrCoverTail.paths = nil
	if incrCoverTail.timer != nil {
		incrCoverTail.timer.Stop()
		incrCoverTail.timer = nil
	}
	incrCoverTail.Unlock()
	t.Cleanup(func() {
		incrCoverTail.Lock()
		incrCoverTail.paths = nil
		if incrCoverTail.timer != nil {
			incrCoverTail.timer.Stop()
			incrCoverTail.timer = nil
		}
		incrCoverTail.Unlock()
	})

	newTestDB(t, "incr_covertail.db")
	root := t.TempDir()
	useEmbyLibs(t, root, embyMediaFolder{ID: "l1", Name: "电影", Locations: []string{"/data/媒体库/电影"}})
	h := &Handler{}
	h.noteIncrCoverChanged([]string{root + "/媒体库/电影/A"})
	h.noteIncrCoverChanged([]string{root + "/媒体库/电影/A", root + "/媒体库/电影/B"})

	incrCoverTail.Lock()
	defer incrCoverTail.Unlock()
	if incrCoverTail.timer == nil {
		t.Fatal("应排上一次延后重画")
	}
	if got := dedupeStrings(incrCoverTail.paths); len(got) != 2 {
		t.Fatalf("变动路径应合并去重成 2 条，实得 %v", got)
	}
}

// 没配 Emby 时不该排任何东西（封面推给谁）
func TestIncrCoverTailSkippedWithoutEmby(t *testing.T) {
	incrCoverTail.Lock()
	incrCoverTail.paths = nil
	if incrCoverTail.timer != nil {
		incrCoverTail.timer.Stop()
		incrCoverTail.timer = nil
	}
	incrCoverTail.Unlock()
	newTestDB(t, "incr_covertail_noemby.db")
	saveEmbySetting(t, nil, map[string]any{"kind": "emby", "server_url": ""})

	(&Handler{}).noteIncrCoverChanged([]string{"/media/ESrtm/动漫电影/A"})
	incrCoverTail.Lock()
	defer incrCoverTail.Unlock()
	if incrCoverTail.timer != nil || len(incrCoverTail.paths) != 0 {
		t.Fatal("没配 Emby 时不该排重画")
	}
}
