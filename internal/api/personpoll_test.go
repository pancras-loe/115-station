package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPersonReusesRolesOnlyFromTitleNFO(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "movie")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "film.nfo"), []byte(`<movie><actor><name>演员甲</name><role>饰 主角</role></actor></movie>`), 0644); err != nil {
		t.Fatal(err)
	}
	r := &personRunner{root: root, mapPath: func(p string) string { return p }}
	roles := r.existingNFORoles(embyTitleItem{Type: "Movie", Path: filepath.ToSlash(filepath.Join(dir, "film.strm"))})
	if roles["演员甲"] != "饰 主角" {
		t.Fatal(roles)
	}
	if len(r.existingNFORoles(embyTitleItem{Type: "Movie", Path: "/outside/film.strm"})) != 0 {
		t.Fatal("must not read another title")
	}
}

func TestPersonIngestPollingDoesNotMissReadyWindow(t *testing.T) {
	waits := personIngestPollSchedule()
	if waits[len(waits)-1] != 10*time.Minute {
		t.Fatal(waits)
	}
	previous := time.Duration(0)
	for _, at := range waits {
		maxGap := 30 * time.Second
		if at <= 2*time.Minute {
			maxGap = 10 * time.Second
		}
		if at <= previous || at-previous > maxGap {
			t.Fatalf("poll gap %s -> %s", previous, at)
		}
		previous = at
	}
	ready := 100 * time.Second
	for _, at := range waits {
		if at >= ready {
			if at-ready > 10*time.Second {
				t.Fatal("ready title waits too long")
			}
			return
		}
	}
	t.Fatal("no ready check")
}
