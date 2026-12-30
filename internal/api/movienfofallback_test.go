package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMovieNFOFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"单版本固定名", []string{"a.strm", "movie.nfo"}, "movie.nfo"},
		{"同名优先", []string{"a.strm", "a.nfo", "movie.nfo"}, "a.nfo"},
		{"多版本不共用", []string{"a.strm", "b.strm", "movie.nfo"}, "a.nfo"},
		{"扩展名大小写", []string{"a.STRM", "movie.nfo"}, "movie.nfo"},
		{"不存在不猜测", []string{"a.strm", "other.nfo"}, "a.nfo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "library", "movie")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("<movie/>"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			r := personRunner{root: root, mapPath: func(p string) string { return p }}
			got, _ := r.titleNFOPath(embyTitleItem{Type: "Movie", Path: filepath.Join(dir, tc.files[0])})
			if got != filepath.Join(dir, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
