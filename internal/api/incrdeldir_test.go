package api

import (
	"os"
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

// 增量同步删目录的第四条路：三条定位全落空后，按名定位 + 115 反向确认。
//
// 锁住两件事：
//   - 网盘上这条路径确实没了 → 删本地并清台账
//   - 网盘上这条路径还在（用户删的是工作区里同名的旧目录）→ 一个字都不能动
//
// 后者是 2026-10-17 误删三部片的原样重现，必须有回归测试盯着。
func TestRetiredMoveRequiresBothSidesAbsent(t *testing.T){
 newTestDB(t,"retired-event.db");root:=t.TempDir();h:=&Handler{DB:model.DB};lib:=model.Library{Cid:"root",Local:"影视",Path:"/影视"};model.DB.Create(&lib)
 model.DB.Create(&model.OrganizeRecord{LibID:lib.ID,TmdbID:7191,Status:"success",TargetDir:"电影/科洛弗{tmdb=7191}"})
 d:=newStubDeps();d.childDirs=map[string]string{};ev:=model.SyncEvent{FileCat:"0",FileName:"科洛弗.{tmdbid=7191}"};libs:=incrLibSet{{cid:"root",name:"影视"}}
 if !h.confirmRetiredMove(d,ev,libs,root){t.Fatal("两侧均消失应结束历史事件")}
 local:=filepath.Join(root,"影视/电影/科洛弗{tmdb=7191}");os.MkdirAll(local,0755);if h.confirmRetiredMove(d,ev,libs,root){t.Fatal("本地目录残留不能结束")};os.Remove(local)
 d.childErr=os.ErrPermission;if h.confirmRetiredMove(d,ev,libs,root){t.Fatal("查询失败不能消费")}
}
func TestResolveAlreadyAbsentTitleClearsLedger(t *testing.T){
 root:=t.TempDir();rel:="影视/剧集/伟大的长征(2026){tmdb=297253}";h:=eventTestHandler(t,root,[]model.SyncedFile{{FileID:"v",RelPath:rel+"/video.strm",Kind:"video"}})
 d:=newStubDeps();d.childDirs=map[string]string{"root/剧集":"c1"};libs:=incrLibSet{{cid:"root",name:"影视",abs:"/影视"}}
 _,done:=h.resolveMovedTitle(d,model.SyncEvent{FileCat:"0",FileName:"伟大的长征(2026){tmdb=297253}"},libs,root)
 if !done{t.Fatal("网盘与本地均不存在应完成")};var count int64;h.DB.Model(&model.SyncedFile{}).Count(&count);if count!=0{t.Fatal("残留台账未清理",count)}
}
func TestLocateMovedTitleWithChangedTag(t *testing.T){
 newTestDB(t,"changed-title-tag.db");h:=&Handler{DB:model.DB};rel:="ESrtm/电影/科幻-奇幻/黑夜传说(2003){tmdb=277}/video.strm"
 model.DB.Create(&model.SyncedFile{FileID:"video",RelPath:rel})
 libs:=incrLibSet{{cid:"root",name:"ESrtm"}}
 got,ok:=h.locateDeletedTitleDir("黑夜传说(2003).{tmdbid=277}",libs);if !ok||got.rest!="电影/科幻-奇幻/黑夜传说(2003){tmdb=277}"{t.Fatal("不同标签写法必须找到唯一候选",got,ok)}
 model.DB.Create(&model.SyncedFile{FileID:"other",RelPath:"ESrtm/电影/其他/黑夜传说(2003){tmdb=277}/v.strm"});if _,ok:=h.locateDeletedTitleDir("黑夜传说(2003).{tmdbid=277}",libs);ok{t.Fatal("多候选必须拒绝猜删")}
}
func TestIncrFollowByTitleName(t *testing.T) {
	const rel = "影视/剧集/伟大的长征(2026){tmdb=297253}"
	for _, tc := range []struct {
		name    string
		goneOnPan bool // 115 上这条路径还在不在
		childErr  error
		wantDel   bool
	}{
		{name: "网盘已删，清本地", goneOnPan: true, wantDel: true},
		{name: "网盘还在（删的是别处同名目录），不动", goneOnPan: false},
		{name: "查不了 115，不动", goneOnPan: true, childErr: os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := deepDelTestTree(t, "影视/keep")
			h := eventTestHandler(t, root, []model.SyncedFile{
				{FileID: "v1", RelPath: rel + "/伟大的长征.S01E01/伟大的长征.S01E01.strm", Kind: "video"},
				{FileID: "v2", RelPath: rel + "/伟大的长征.S01E02/伟大的长征.S01E02.strm", Kind: "video"},
			})
			// 本地造出这棵树
			for _, p := range []string{
				rel + "/伟大的长征.S01E01/伟大的长征.S01E01.strm",
				rel + "/伟大的长征.S01E02/伟大的长征.S01E02.strm",
			} {
				full := filepath.Join(root, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			libs := incrLibSet{{cid: "root", name: "影视", abs: "/影视"}}
			d := newStubDeps()
			d.childErr = tc.childErr
			// childDirs 必须显式给：nil 是「查不了」，不是「里面没有」
			d.childDirs = map[string]string{"root/剧集": "c1"}
			if !tc.goneOnPan {
				// 逐级都找得到 → 目录还在
				d.childDirs["c1/伟大的长征(2026){tmdb=297253}"] = "c2"
			}
			// 事件：目录删除，没带可用的父目录
			ev := model.SyncEvent{FileCat: "0", FileName: "伟大的长征(2026){tmdb=297253}"}

			removed,resolved := h.resolveMovedTitle(d, ev, libs, root)
            if tc.childErr!=nil&&resolved{t.Fatal("查询失败应重试")}
            if !tc.goneOnPan&&tc.childErr==nil&&!resolved{t.Fatal("已确认源仍存在不应无限重试")}
            if tc.wantDel&&!resolved{t.Fatal("删除完成应标记事件处理完成")}
			if tc.wantDel {
				if removed == "" {
					t.Fatal("网盘已删但本地没清理")
				}
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
					t.Fatalf("本地目录还在: %v", err)
				}
				var left int64
				h.DB.Model(&model.SyncedFile{}).Where(`rel_path LIKE ?`, rel+"/%").Count(&left)
				if left != 0 {
					t.Fatalf("台账还剩 %d 行", left)
				}
				return
			}
			if removed != "" {
				t.Fatalf("不该清本地，却清了 %s", removed)
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Fatalf("本地目录不该被删: %v", err)
			}
			var left int64
			h.DB.Model(&model.SyncedFile{}).Where(`rel_path LIKE ?`, rel+"/%").Count(&left)
			if left != 2 {
				t.Fatalf("台账行数=%d，预期 2", left)
			}
		})
	}
}
