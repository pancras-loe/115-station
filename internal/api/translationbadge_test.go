package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMountPathShortPreservesUTF8(t *testing.T) {
	p := "/挂载/" + strings.Repeat("中文片名字幕", 15) + ".mkv"
	got := mountPathShort(p)
	if !utf8.ValidString(got) || strings.ContainsRune(got, '\ufffd') || !strings.HasSuffix(p, strings.TrimPrefix(got, "…")) {
		t.Fatal(got)
	}
}

func TestTranslationBadgeVerifiedOnly(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "片目")
	os.MkdirAll(dir, 0755)
	nfo := filepath.Join(dir, "movie.nfo")
	os.WriteFile(nfo, []byte("<movie/>"), 0644)
	marker := nfo + ".vicetk-translation.json"
	for _, tc := range []struct {
		state, issues string
		want          bool
	}{{"verified", "[]", true}, {"pending", "[]", false}, {"verified", "[\"缺译\"]", false}} {
		raw := `{"scope":"translation","state":"` + tc.state + `","issues":` + `"` + strings.ReplaceAll(tc.issues, `"`, `\"`) + `"}`
		if err := os.WriteFile(marker, []byte(raw), 0644); err != nil {
			t.Fatal(err)
		}
		if got := localTitleTranslationVerified(root, "片目"); got != tc.want {
			t.Fatalf("%s got=%v", raw, got)
		}
	}
}
