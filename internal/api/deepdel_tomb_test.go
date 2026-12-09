package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// 只清本地：Emby 里删掉一部剧，本地 STRM 树与台账跟着没，但网盘源文件一个不动，
// 同时留墓碑挡住下一次全量同步把它生成回来。
//
// 2026-12-02 现场：Emby 删《伟大的长征》，严格守卫按「非剧/季布局」拦下，
// 用户只能手删。这里锁住新行为：只清本地这一档必须真的删得掉。
func TestDeepDelLocalMirrorDeletesWithoutPan(t *testing.T) {
	root := deepDelTestTree(t, "影视/keep")
	rel := "影视/剧集/伟大的长征(2026){tmdb=297253}"
	h := eventTestHandler(t, root, []model.SyncedFile{
		{FileID: "v1", RelPath: rel + "/伟大的长征.S01E01/伟大的长征.S01E01.strm", Kind: "video"},
		{FileID: "v2", RelPath: rel + "/伟大的长征.S01E02/伟大的长征.S01E02.strm", Kind: "video"},
		{FileID: "n1", RelPath: rel + "/tvshow.nfo", Kind: "asset"},
	})
	// 只清本地：pan_source 不开（默认就是 false）
	h.DB.Model(&model.Setting{}).Where("key = ?", "deepdel").
		Update("value", `{"enabled":true,"notify":false}`)

	// 造出本地目录（模拟 Emby 删条目时留下的残树）
	for _, p := range []string{
		rel + "/伟大的长征.S01E01/伟大的长征.S01E01.strm",
		rel + "/伟大的长征.S01E02/伟大的长征.S01E02.strm",
		rel + "/tvshow.nfo",
	} {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res, err := h.runLocalMirrorDelete([]model.SyncedFile{
		{FileID: "v1", RelPath: rel + "/伟大的长征.S01E01/伟大的长征.S01E01.strm", Kind: "video"},
		{FileID: "v2", RelPath: rel + "/伟大的长征.S01E02/伟大的长征.S01E02.strm", Kind: "video"},
	}, "emby_webhook")
	if err != nil {
		t.Fatalf("只清本地失败: %v", err)
	}
	if res.Videos != 2 {
		t.Fatalf("视频数=%d，预期 2", res.Videos)
	}
	// 整个标题目录都该没了（含 Emby / 刮削写的 nfo）
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("标题目录还在: %v", err)
	}
	// 台账清空
	var left int64
	h.DB.Model(&model.SyncedFile{}).Where(`rel_path LIKE ?`, rel+"/%").Count(&left)
	if left != 0 {
		t.Fatalf("台账还剩 %d 行", left)
	}
	// 墓碑必须留下，否则下一次全量同步会把整部剧生成回来
	var tombs []model.DeepDeleteTombstone
	h.DB.Find(&tombs)
	if len(tombs) != 1 || tombs[0].RelPath != rel || tombs[0].Kind != "dir" {
		t.Fatalf("墓碑不对: %+v", tombs)
	}
}

// 两片共享演员时，删除片目只清该片副本；人物缓存、翻译和另一片头像应可继续复用。
func TestDeepDelPreservesSharedPeople(t *testing.T) {
	root := deepDelTestTree(t, "影视/keep")
	gone, kept := "影视/电影/A{tmdb=101}", "影视/电影/B{tmdb=102}"
	row := model.SyncedFile{FileID: "delete-a", RelPath: gone + "/a.strm", Kind: "video"}
	h := eventTestHandler(t, root, []model.SyncedFile{row, {FileID: "keep-b", RelPath: kept + "/b.strm", Kind: "video"}})
	for _, record := range []any{
		&model.PersonMeta{TmdbID: 31, Name: "Tom Hanks", ZhName: "汤姆·汉克斯", ProfilePath: "/tom.jpg", FetchedAt: time.Now()},
		&model.VicetkRoleMeta{TmdbID: 31, Character: "Doctor", ZhRole: "医生", FetchedAt: time.Now()},
		&model.EmbyPersonMark{PersonID: "shared-person", TmdbID: 31, Name: "汤姆·汉克斯", State: "no_zh"},
	} {
		if err := h.DB.Save(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{row.RelPath, gone + "/.actors/汤姆·汉克斯.jpg", kept + "/b.strm", kept + "/.actors/汤姆·汉克斯.jpg"} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("retained-content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	previousConfig := notifyConfigSource
	notifyConfigSource = &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	t.Cleanup(func() { notifyConfigSource = previousConfig })
	fetches := 0
	fetchAvatar := func() ([]byte, error) {
		fetches++
		return []byte("shared-avatar"), nil
	}
	if _, err := cachedPersonImage("tmdb", "h632/tom.jpg", fetchAvatar); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runLocalMirrorDelete([]model.SyncedFile{row}, reasonEmbyWebhook); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(gone))); !os.IsNotExist(err) {
		t.Fatalf("目标片目未删除: %v", err)
	}
	for _, rel := range []string{kept + "/b.strm", kept + "/.actors/汤姆·汉克斯.jpg"} {
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil || string(data) != "retained-content" {
			t.Fatalf("共享演员的另一片副本受损: %s %v", rel, err)
		}
	}
	if data, err := personTMDBImage("h632", "/tom.jpg"); err != nil || string(data) != "shared-avatar" || fetches != 1 {
		t.Fatalf("删除后未复用全局头像缓存: %q fetches=%d err=%v", data, fetches, err)
	}
	var keptFile model.SyncedFile
	if err := h.DB.First(&keptFile, "file_id = ?", "keep-b").Error; err != nil || keptFile.RelPath != kept+"/b.strm" {
		t.Fatalf("另一片同步记录受损: %+v %v", keptFile, err)
	}
	var person model.PersonMeta
	if err := h.DB.First(&person, "tmdb_id = ?", 31).Error; err != nil || person.ProfilePath != "/tom.jpg" {
		t.Fatalf("人物缓存丢失: %+v %v", person, err)
	}
	var role model.VicetkRoleMeta
	if err := h.DB.First(&role, "tmdb_id = ? AND character = ?", 31, "Doctor").Error; err != nil || role.ZhRole != "医生" {
		t.Fatalf("翻译缓存丢失: %+v %v", role, err)
	}
	var mark model.EmbyPersonMark
	if err := h.DB.First(&mark, "person_id = ?", "shared-person").Error; err != nil {
		t.Fatal(err)
	}
	if names := cachedZhNames([]int{31}); names[31] != "汤姆·汉克斯" {
		t.Fatalf("新影片不能复用中文名: %v", names)
	}
	// 命中人物缓存时，即使没有可用 TMDB 客户端也应直接返回。
	if cached, err := loadPersonMeta(nil, 31, func() { t.Error("删除影片后重新请求人物资料") }); err != nil || cached.ZhName != person.ZhName {
		t.Fatalf("新影片未复用人物资料: %+v %v", cached, err)
	}
}

// 墓碑三类命中：目录前缀、文件全等、以及不该命中的兄弟文件
func TestDeepDelTombstoneHit(t *testing.T) {
	set := tombstoneSet{
		dirs:  []string{"影视/剧集/伟大的长征(2026){tmdb=297253}"},
		files: []string{"影视/电影/A/a.strm"},
	}
	for rel, want := range map[string]bool{
		"影视/剧集/伟大的长征(2026){tmdb=297253}/伟大的长征.S01E01.strm": true,
		"影视/剧集/伟大的长征(2026){tmdb=297253}/S01/x.strm":        true,
		"影视/剧集/伟大的长征(2026){tmdb=297253}":                   true,
		// 同前缀的另一部剧不能被连带（「…297253」是「…2972530」的前缀）
		"影视/剧集/伟大的长征(2026){tmdb=2972530}/a.strm": false,
		"影视/电影/A/a.strm":                         true,
		// 文件墓碑要求完全相等，同目录的别的集照常生成
		"影视/电影/A/b.strm":     false,
		"影视/电影/A/a.strm.bak": false,
	} {
		if got := set.hit(rel); got != want {
			t.Errorf("hit(%q) = %v，预期 %v", rel, got, want)
		}
	}
}

// 证据判断：分类目录不能通过，标题目录（每集一个子目录的布局）要通过
func TestDeepDelTitleEvidence(t *testing.T) {
	mk := func(rels ...string) []model.SyncedFile {
		out := make([]model.SyncedFile, 0, len(rels))
		for _, r := range rels {
			out = append(out, model.SyncedFile{RelPath: r, Kind: "video"})
		}
		return out
	}
	for _, tc := range []struct {
		name string
		dir  string
		rows []model.SyncedFile
		want bool
	}{
		{
			name: "标题目录带 tmdb 标签",
			dir:  "伟大的长征(2026){tmdb=297253}",
			rows: mk("影视/剧集/伟大的长征(2026){tmdb=297253}/a.mkv.strm"),
			want: true,
		},
		{
			name: "每集一个子目录且子目录带集号、目录名无标签",
			dir:  "某剧",
			rows: mk("影视/剧集/某剧/某剧.S01E01/某剧.S01E01.mkv.strm"),
			want: true,
		},
		{
			name: "直系 tvshow.nfo",
			dir:  "某剧",
			rows: mk("影视/剧集/某剧/tvshow.nfo", "影视/剧集/某剧/x.mkv.strm"),
			want: true,
		},
		{
			name: "直系季目录",
			dir:  "某剧",
			rows: mk("影视/剧集/某剧/Season 01/e1.mkv.strm"),
			want: true,
		},
		{
			name: "中文季目录",
			dir:  "某剧",
			rows: mk("影视/剧集/某剧/第一季/e1.mkv.strm"),
			want: true,
		},
		{
			name: "分类目录：子目录是标题目录，一条证据都不占",
			dir:  "剧集",
			rows: mk("影视/剧集/某剧/tvshow.nfo", "影视/剧集/某剧/Season 01/e1.mkv.strm"),
			want: false,
		},
		{
			name: "空目录",
			dir:  "某剧",
			rows: nil,
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := deepDelTitleEvidence(tc.rows, tc.dir); got != tc.want {
				t.Fatalf("deepDelTitleEvidence(%q) = %v，预期 %v", tc.dir, got, tc.want)
			}
		})
	}
}

// 恢复入口：只清本地的删除留下墓碑，点「恢复」要把这次删除的墓碑清干净，
// 且不能顺手把别的片子的墓碑也清了。
func TestRestoreDeepDeleteClearsTombstones(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := deepDelTestTree(t, "影视/keep")
	rel := "影视/剧集/某剧"
	other := "影视/剧集/别的剧"
	h := eventTestHandler(t, root, []model.SyncedFile{
		{FileID: "v1", RelPath: rel + "/e1.mkv.strm", Kind: "video"},
	})
	for _, d := range []string{rel, other} {
		full := filepath.Join(root, filepath.FromSlash(d))
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(full, "tvshow.nfo"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.saveTombstone(rel, "dir", "某剧", reasonEmbyWebhook); err != nil {
		t.Fatal(err)
	}
	if err := h.saveTombstone(other, "dir", "别的剧", reasonEmbyWebhook); err != nil {
		t.Fatal(err)
	}
	rec := model.DeepDeleteRecord{
		Reason: reasonEmbyWebhook, Title: "某剧", Status: "done",
		RelPaths: `["` + rel + `/e1.mkv.strm"]`, Fids: "[]",
	}
	if err := h.DB.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/records/:id/restore", h.RestoreDeepDelete)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/records/%d/restore", rec.ID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("恢复失败：%d %s", w.Code, w.Body.String())
	}
	// 断言按路径查而不是数条数：同一包里别的用例也在同一个库上留过墓碑
	var mine, theirs int64
	h.DB.Model(&model.DeepDeleteTombstone{}).Where("rel_path = ?", rel).Count(&mine)
	h.DB.Model(&model.DeepDeleteTombstone{}).Where("rel_path = ?", other).Count(&theirs)
	if mine != 0 {
		t.Fatalf("恢复后「某剧」的墓碑还在")
	}
	if theirs != 1 {
		t.Fatalf("不该动别的剧的墓碑，实际剩 %d 条", theirs)
	}
}

// 只清本地只管 Emby 事件：整理记录上点「深度删除」始终连网盘一起删
func TestDeepDelLocalOnlyOnlyForEmbyEvents(t *testing.T) {
	h := eventTestHandler(t, "", nil)
	for _, tc := range []struct {
		name, reason, cfg string
		want              bool
	}{
		{"Emby 事件 + 开关关", reasonEmbyWebhook, `{"enabled":true}`, true},
		{"Emby 事件 + 开关开", reasonEmbyWebhook, `{"enabled":true,"pan_source":true}`, false},
		{"整理记录 + 开关关", reasonManualRec, `{"enabled":true}`, false},
		{"整理记录 + 开关开", reasonManualRec, `{"enabled":true,"pan_source":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.DB.Model(&model.Setting{}).Where("key = ?", "deepdel").Update("value", tc.cfg)
			if got := h.deepDelLocalOnly(tc.reason); got != tc.want {
				t.Fatalf("deepDelLocalOnly(%q) = %v，预期 %v", tc.reason, got, tc.want)
			}
		})
	}
}
