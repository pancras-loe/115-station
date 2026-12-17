package api

import (
	"115-station/internal/model"
	"reflect"
	"testing"
)

func TestReleaseGroupRenameMemory(t *testing.T) {
	newTestDB(t, "group-edit.db")
	t.Cleanup(invalidateReleaseGroupCache)
	if err := rememberReleaseGroupNames(model.DB, []string{"Movie-WiKi.mkv"}); err != nil {
		t.Fatal(err)
	}
	if err := renameReleaseGroupMemory(model.DB, "WiKi", "NewGroup"); err != nil {
		t.Fatal(err)
	}
	if err := rememberReleaseGroupNames(model.DB, []string{"Movie-WiKi.mkv"}); err != nil {
		t.Fatal(err)
	}
	if got := learnedReleaseGroups(model.DB); !reflect.DeepEqual(got, []string{"Newgroup"}) {
		t.Fatalf("修改后旧名不应恢复: %v", got)
	}
	if err := renameReleaseGroupMemory(model.DB, "NewGroup", ""); err == nil {
		t.Fatal("空名称必须拒绝")
	}
}

func TestReleaseGroupNormalize(t *testing.T) {
	for _, tt := range []struct{ in, want string }{{"wiki", "Wiki"}, {"WiKi", "Wiki"}, {"FRDS", "Frds"}, {"压制组", "压制组"}} {
		if got := normalizeReleaseGroup(tt.in); got != tt.want {
			t.Errorf("%q = %q want %q", tt.in, got, tt.want)
		}
	}
}

func TestReleaseGroupLearningExtract(t *testing.T) {
	for _, tt := range []struct{ name, want string }{
		{"Movie.2026.1080p.BluRay-WiKi.mkv", "Wiki"},
		{"库/Movie.1080p-FRDS.mkv.strm", "Frds"},
		{"Movie.1080p-TnT#B.mkv", "Tnt"},
		{"Movie.1080p-WEB-DL.mkv", ""},
		{"Movie-1080p.mkv", ""},
		{"Movie-H265.mkv", ""},
		{"Movie-2026.mkv", ""},
		{"Movie.S01E01-S01E02.mkv", ""},
		{"Movie-压制组.mkv", "压制组"},
		{"Movie-WiKi.srt", ""},
	} {
		if got := releaseGroupFromName(tt.name); got != tt.want {
			t.Errorf("%s = %q want %q", tt.name, got, tt.want)
		}
	}
}
func TestReleaseGroupLearningPersistenceAndRemoval(t *testing.T) {
	newTestDB(t, "group-memory.db")
	t.Cleanup(invalidateReleaseGroupCache)
	if err := rememberReleaseGroupNames(model.DB, []string{"Movie-WiKi.mkv", "Other-wiki.mkv", "Movie-FRDS.mkv"}); err != nil {
		t.Fatal(err)
	}
	if got := learnedReleaseGroups(model.DB); !reflect.DeepEqual(got, []string{"Frds", "Wiki"}) {
		t.Fatalf("去重失败: %v", got)
	}
	if err := removeReleaseGroupMemory(model.DB, "wiki"); err != nil {
		t.Fatal(err)
	}
	if err := rememberReleaseGroupNames(model.DB, []string{"Movie-WIKI.mkv"}); err != nil {
		t.Fatal(err)
	}
	if got := learnedReleaseGroups(model.DB); !reflect.DeepEqual(got, []string{"Frds"}) {
		t.Fatalf("移除后不能重新学习: %v", got)
	}
	invalidateReleaseGroupCache()
	if got := ParseResourceInfo("Movie.[FRDS].1080p.mkv").Team; got != "Frds" {
		t.Fatalf("学习名单未用于识别: %s", got)
	}
}
func TestReleaseGroupLearningLedgerAndOriginal(t *testing.T) {
	newTestDB(t, "group-scan.db")
	t.Cleanup(invalidateReleaseGroupCache)
	model.DB.Create(&model.SyncedFile{FileID: "a", Kind: "video", RelPath: "库/Movie-FRDS.mkv.strm"})
	model.DB.Create(&model.OrganizeRecord{Status: "success", Files: marshalRecordFiles([]orgRecordFile{{Kind: "video", Name: "电影.mkv", Orig: "Movie-WiKi.mkv"}})})
	model.DB.Create(&model.OrganizeRecord{Status: "failed", Files: marshalRecordFiles([]orgRecordFile{{Kind: "video", Name: "Movie-FailedGroup.mkv"}})})
	if err := scanReleaseGroupMemory(model.DB); err != nil {
		t.Fatal(err)
	}
	if got := learnedReleaseGroups(model.DB); !reflect.DeepEqual(got, []string{"Frds", "Wiki"}) {
		t.Fatalf("库内及原名学习: %v", got)
	}
}
