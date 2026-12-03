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

			removed := h.followByTitleName(d, ev, libs, root)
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
