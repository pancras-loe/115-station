package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareEmptySyncRoot(t *testing.T) {
	root := t.TempDir()
	if err := prepareSyncLibraryRoot(root, "网盘库/新建空库"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "网盘库", "新建空库"))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty root missing: %v", err)
	}
	for _, rel := range []string{"", "../escape", "a/../../escape", "a\\..\\escape"} {
		if err := prepareSyncLibraryRoot(root, rel); err == nil {
			t.Fatalf("unsafe path accepted: %s", rel)
		}
	}
}
