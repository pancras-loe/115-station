package api

// VICETK: 本地影视库测试（vicetklocal.go）

import (
	"os"
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

func TestVicetkBaseName(t *testing.T) {
	cases := map[string]string{
		"电影.strm":     "电影",
		"电影.mkv":      "电影",
		"Movie.MKV":    "Movie",
		"第01集.mp4":    "第01集",
		"无扩展名":         "无扩展名",
		"a.b.strm":     "a.b",
	}
	for in, want := range cases {
		if got := vicetkBaseName(in); got != want {
			t.Errorf("vicetkBaseName(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

func TestVicetkLocalFileID(t *testing.T) {
	a := vicetkLocalFileID("电影/动作/某片/1.mkv")
	b := vicetkLocalFileID("电影/动作/某片/2.mkv")
	if a == b || len(a) < 10 || a[:6] != "local:" {
		t.Errorf("本地 FileID 生成异常: %q vs %q", a, b)
	}
}

func TestVicetkScanLocalLib(t *testing.T) {
	vicetkSharedTestDB(t)
	root := filepath.Join(mediaRoot(), "本地电影")
	vicetkMkTree(t, root, map[string][]string{
		"动作": {"片A (2020) {tmdb=1}/a.mkv"},
		"喜剧": {"片B/b.mp4"},
	})
	lib := model.Library{Name: "本地电影", Kind: vicetkLibKindLocal, Local: "本地电影", Cid: vicetkLocalLibCid("本地电影")}
	added, orphaned, err := vicetkScanLocalLib(lib)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	if added != 2 || orphaned != 0 {
		t.Errorf("首次扫描应新增 2 个视频: added=%d orphaned=%d", added, orphaned)
	}
	// 二次扫描幂等：不重复
	added, _, _ = vicetkScanLocalLib(lib)
	if added != 0 {
		t.Errorf("重扫应零新增: %d", added)
	}
	// 删掉一个文件再扫：置失效
	os.Remove(filepath.Join(root, "喜剧", "片B", "b.mp4"))
	_, orphaned, _ = vicetkScanLocalLib(lib)
	if orphaned != 1 {
		t.Errorf("文件删除后应置 1 个失效: %d", orphaned)
	}
	// 台账里能查到（海报墙数据源）
	var n int64
	model.DB.Model(&model.SyncedFile{}).Where("file_id LIKE 'local:%'").Count(&n)
	if n != 2 {
		t.Errorf("台账应有 2 行: %d", n)
	}
}

func TestVicetkScanPlanLocal(t *testing.T) {
	root := filepath.Join(mediaRoot(), "扫库测试")
	vicetkMkTree(t, root, map[string][]string{
		"电影/动作":   {"片A/a.mkv"},
		"电影/喜剧":   {"片B/b.mp4"},
		"动漫电影":    {"片C/c.mkv"},
		"电视剧/大陆":  {"剧D/d.mkv"},
		"电视剧/港台":  {"剧E/e.mkv"},
	})
	plans, err := vicetkScanPlanLocal(root, 3)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	got := map[string][]string{}
	for _, p := range plans {
		got[p.Name] = p.Cats
	}
	if len(got) != 3 {
		t.Errorf("应识别 3 个库: %+v", got)
	}
	if len(got["电影"]) != 2 {
		t.Errorf("「电影」应有 2 个分类: %+v", got["电影"])
	}
	if len(got["电视剧"]) != 2 {
		t.Errorf("「电视剧」应有 2 个分类: %+v", got["电视剧"])
	}
	if len(got["动漫电影"]) != 0 {
		t.Errorf("「动漫电影」片目平铺应无分类: %+v", got["动漫电影"])
	}
}

// vicetkMkTree 造目录树：dir→files（相对路径带目录会自动建）
func vicetkMkTree(t *testing.T, root string, tree map[string][]string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o777); err != nil {
		t.Fatalf("建根失败: %v", err)
	}
	for dir, files := range tree {
		for _, f := range files {
			p := filepath.Join(root, dir, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
				t.Fatalf("建目录失败: %v", err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o666); err != nil {
				t.Fatalf("造文件失败: %v", err)
			}
		}
	}
}

func TestVicetkLocalNameOfLib(t *testing.T) {
	vicetkSharedTestDB(t)
	// PathCache 命中：FileID=cid 的名字
	model.DB.Create(&model.PathCache{FileID: "cid100", ParentID: "0", Name: "电影", Path: "/ESrtm/电影"})
	if got := vicetkLocalNameOfLib(model.Library{Cid: "cid100"}); got != "电影" {
		t.Errorf("PathCache 命中应得「电影」: %q", got)
	}
	// PathCache 没有 Name 只有 Path
	model.DB.Create(&model.PathCache{FileID: "cid200", ParentID: "0", Path: "/ESrtm/动漫电影"})
	if got := vicetkLocalNameOfLib(model.Library{Cid: "cid200"}); got != "动漫电影" {
		t.Errorf("Path 取末段应得「动漫电影」: %q", got)
	}
	// 兜底：Library.Path 末段
	if got := vicetkLocalNameOfLib(model.Library{Cid: "cid300", Path: "/ESrtm/中文电视剧"}); got != "中文电视剧" {
		t.Errorf("Library.Path 兜底应得「中文电视剧」: %q", got)
	}
	// 都没有 → 空
	if got := vicetkLocalNameOfLib(model.Library{Cid: "cid400"}); got != "" {
		t.Errorf("无候选应返回空: %q", got)
	}
}
