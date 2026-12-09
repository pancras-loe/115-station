package api

import (
	"testing"
	"time"
)

func TestPersonPreloadReuseAndNonblocking(t *testing.T) {
	tg := personTarget{Kind: "movie", TmdbID: 123}
	r := &personRunner{}
	entry := &personPreload{ready: make(chan struct{}), credits: &titleCredits{}}
	loads := map[string]*personPreload{tg.key(): entry}
	it := embyTitleItem{ID: "42", Type: "Movie", ProviderIds: map[string]string{"Tmdb": "123"}}
	done := make(chan struct{})
	go func() { r.usePersonPreload(tg, it, loads); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("unfinished preload blocked ingestion")
	}
	if len(r.credits) != 0 {
		t.Fatal("unpublished data read")
	}
	entry.douban = []vicetkDoubanCelebrity{{}}
	close(entry.ready)
	r.usePersonPreload(tg, it, loads)
	if r.credits["Movie:123"] != entry.credits || len(r.douban["42"]) != 1 {
		t.Fatal("ready data not reused")
	}
}

func TestPersonPreloadDeduplicatesTargets(t *testing.T) {
	tg := personTarget{Kind: "movie", TmdbID: 123}
	loads := startPersonPreloads([]personTarget{tg, tg}, nil)
	if len(loads) != 1 {
		t.Fatal("duplicate preload")
	}
	select {
	case <-loads[tg.key()].ready:
	case <-time.After(time.Second):
		t.Fatal("empty preload did not finish")
	}
}
