package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoTitleMixedDepth(t *testing.T) {
	for _, tc := range []struct{ file, key, kind string }{
		{"影视库/国产剧/国内电视剧/三体(2023)/Season 01/第01集.mkv", "影视库/国产剧/国内电视剧/三体(2023)", "tv"},
		{"影视库/三体(2023)/Season 02/第01集.mkv", "影视库/三体(2023)", "tv"},
		{"影视库/电影/科幻/流浪地球(2019)/1080p/电影.mkv", "影视库/电影/科幻/流浪地球(2019)", ""},
		{"影视库/电影/科幻/无年份电影/电影.mkv", "影视库/电影/科幻/无年份电影", ""},
		{"影视库/剧集/国内/三体/第1季/第01集.strm", "影视库/剧集/国内/三体", "tv"},
	} {
		key, _, _, kind, ok := autoTitleOf(strings.Split(tc.file, "/"), 1, "", nil, nil)
		if !ok || key != tc.key || kind != tc.kind {
			t.Errorf("%s => %q %q %v", tc.file, key, kind, ok)
		}
	}
}
func TestAutoTitleNFO(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "库", "分类", "剧名", "版本")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "库", "分类", "剧名", "tvshow.nfo"), []byte("<tvshow/>"), 0644); err != nil {
		t.Fatal(err)
	}
	key, _, _, kind, ok := autoTitleOf(strings.Split("库/分类/剧名/版本/第一集.mkv", "/"), 1, root, nil, nil)
	if !ok || key != "库/分类/剧名" || kind != "tv" {
		t.Fatal(key, kind, ok)
	}
}
