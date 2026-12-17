package api

import (
	"115-station/internal/model"
	"strings"
	"testing"
)

func enableCopyConfig(t *testing.T, raw string) {
	t.Helper()
	newTestDB(t, "copies.db")
	model.DB.Save(&model.Setting{Key: "org-basic", Value: raw})
}

func TestMediaCopiesBlackWidowExamples(t *testing.T){
 enableCopyConfig(t,`{"multi_resolution":true,"multi_audio":true,"multi_version":true}`)
 names:=[]string{"黑寡妇(2021) - 1080P.英语.中文字幕.BluRay.x264.DTS7.1-DreamHD.mkv","黑寡妇(2021) - 1080P.国语.中文字幕.BluRay.x264.DTS7.1-DreamHD.mkv","黑寡妇(2021) - 1080P.英语.中文字幕.IMAX.x264.DTS7.1-DreamHD.mkv","黑寡妇(2021) - 2160P.国英双语.中文字幕.REMUX.x264.DTS7.1.DV.-DreamHD.mkv","黑寡妇(2021) - 2160P.国英双语.中文字幕.iTunes.WEB-DL.x264.DTS7.1.DV.-DreamHD.mkv"}
 var files []remoteFile;for _,name:=range names{files=append(files,remoteFile{Name:name,Fid:name})};kept,dropped:=selectMediaCopies(files,func(remoteFile)string{return "497698"},nil);if len(kept)!=5||len(dropped)!=0{t.Fatalf("五种版本应全部共存：keep=%d drop=%d",len(kept),len(dropped))}
 c:=mediaCopiesConfig{};if c.relation(mediaCopyFactsOf(names[3]),mediaCopyFactsOf(names[0]))!=3{t.Fatal("关闭多分辨率时应优先高分辨率")}
}
func TestMediaCopiesFacts(t *testing.T) {
	tests := []struct {
		name, pix string
		audio     int
		version   string
	}{
		{"电影.1920x800.国粤多音轨+简繁英字幕.mkv", "1080p", 2, ""},
		{"电影.720p.1920x800.国语音轨.中文字幕.mkv", "1080p", 1, ""},
		{"电影.1080p.国粤音轨.简繁英字幕.mkv", "1080p", 2, ""},
		{"电影.1080P.[粤语音轨].mkv", "1080p", 1, ""},
		{"电影.2160p.[国语配音+中文字幕].mkv", "2160p", 1, ""},
		{"电影.720p.[中英字幕].mkv", "720p", 0, ""},
		{"电影.IMAX.2160p.mkv", "2160p", 0, "IMAX"},
		{"电影.1080p.Directors.Cut.mkv", "1080p", 0, "导演剪辑版"},
		{"电影.1080p.杜比视界.mkv", "1080p", 0, "杜比视界"},
	}
	for _, tt := range tests {
		f := mediaCopyFactsOf(tt.name)
		if f.Pix != tt.pix || len(f.Audio) != tt.audio || f.Versions != tt.version {
			t.Errorf("%s: %+v", tt.name, f)
		}
	}
	n := copyJudgeName("电影.S01E02.mkv", "电影.1080P.国粤多音轨/Season 01")
	f := mediaCopyFactsOf(n)
	if f.Pix != "1080p" || !f.Audio["国"] || !f.Audio["粤"] {
		t.Fatalf("目录线索未保留: %s %+v", n, f)
	}
}

func TestMediaCopiesRelations(t *testing.T) {
	c := mediaCopiesConfig{Resolution: true, Audio: true, Version: true}
	tests := []struct {
		a, b string
		want int
	}{
		{"电影.1080p.粤语音轨", "电影.1080p.国粤多音轨", -1},
		{"电影.1080p.国语配音", "电影.1080p.国粤多音轨", -1},
		{"电影.1080p.国粤多音轨", "电影.1080p.国语配音", 1},
		{"电影.2160p.国语配音", "电影.1080p.国粤多音轨", -2},
		{"电影.1080p.粤语音轨", "电影.1080p.国语配音", -2},
		{"电影.1080p.IMAX.粤语音轨", "电影.1080p.国粤多音轨", -2},
		{"电影.1080p.中英字幕", "电影.1080p.国粤多音轨", 0},
	}
	for _, tt := range tests {
		if r := c.relation(mediaCopyFactsOf(tt.a), mediaCopyFactsOf(tt.b)); r != tt.want {
			t.Errorf("%s / %s = %d, want %d", tt.a, tt.b, r, tt.want)
		}
	}
}

func TestMediaCopiesBatch(t *testing.T) {
	enableCopyConfig(t, `{"multi_resolution":true,"multi_audio":true,"multi_version":true}`)
	videos := []remoteFile{
		{Fid: "a", Name: "电影.1080p.国语配音.mkv"},
		{Fid: "b", Name: "电影.1080p.国粤多音轨.mkv"},
		{Fid: "c", Name: "电影.1080p.粤语配音.mkv"},
		{Fid: "d", Name: "电影.2160p.粤语配音.mkv"},
		{Fid: "e", Name: "电影.1080p.IMAX.国语配音.mkv"},
	}
	kept, dropped := selectMediaCopies(videos, func(remoteFile) string { return "电影" }, nil)
	if len(kept) != 3 || len(dropped) != 2 || kept[0].Fid != "b" {
		t.Fatalf("keep=%+v drop=%+v", kept, dropped)
	}
	out := settleCollisions(kept, func(remoteFile) (string, string) { return "电影/电影.mkv", "" }, nil, nil)
	if len(out.held) != 0 || len(out.keep) != 3 || len(out.variants) != 3 || !out.changed() {
		t.Fatalf("自动保留未接通: %+v", out)
	}
}

func TestMediaCopiesIndependentSwitchesAndSuffixes(t *testing.T) {
	for _, tt := range []struct {
		raw, a, b string
		want      int
	}{
		{`{"multi_resolution":true}`, "电影.720p.国语配音", "电影.1080p.国语配音", -2},
		{`{"multi_resolution":true,"multi_audio":true}`, "电影.1080p.粤语配音", "电影.1080p.国语配音", -2},
		{`{"multi_resolution":true,"multi_version":true}`, "电影.1080p.IMAX", "电影.1080p", -2},
		{`{"multi_resolution":false,"multi_audio":false,"multi_version":false}`, "电影.720p.粤语配音", "电影.1080p.国语配音", -3},
	} {
		enableCopyConfig(t, tt.raw)
		c := loadMediaCopiesConfig()
		if r := c.relation(mediaCopyFactsOf(tt.a), mediaCopyFactsOf(tt.b)); r != tt.want {
			t.Errorf("%s: relation=%d", tt.raw, r)
		}
	}
	enableCopyConfig(t, `{"multi_resolution":true,"multi_audio":true,"multi_version":true}`)
	rows := []model.SyncedFile{
		{FileID: "a", RelPath: "库/电影/电影.strm"},
		{FileID: "b", RelPath: "库/电影/电影#B.strm"},
	}
	lib, targets := libraryClashes(map[string]string{"new": "电影/电影.mkv"}, func(string) []model.SyncedFile { return rows }, nil)
	if len(lib) != 2 {
		t.Fatalf("已有后缀也必须纳入撞名检查: %+v", lib)
	}
	lib[0].CopyHint = "电影.720p.国语配音.mkv"
	lib[1].CopyHint = "电影.1080p.国语配音.mkv"
	out := settleCollisions([]remoteFile{{Fid: "new", Name: "电影.2160p.国语配音.mkv"}}, func(f remoteFile) (string, string) {
		if target := targets[f.Fid]; target != "" {
			return target, ""
		}
		return "电影/电影.mkv", ""
	}, nil, nil, lib...)
	if out.variants["new"] != "C" || len(out.libDrop) != 0 {
		t.Fatalf("第三份应使用空闲后缀 C: %+v", out)
	}
	if n := nextCopyName("电影.mkv", rows); n != "电影#A.mkv" {
		t.Fatalf("空闲后缀: %s", n)
	}
}

func TestMediaCopiesSettingAndOriginalDirectory(t *testing.T) {
	enableCopyConfig(t, `{"multi_resolution":true,"multi_audio":true,"multi_version":false}`)
	media := &TmdbMedia{TmdbID: 42, MediaType: "movie", Title: "电影"}
	rows := []model.SyncedFile{{FileID: "old", RelPath: "库/电影/电影.strm"}}
	model.DB.Create(&model.OrganizeRecord{TmdbID: 42, MediaType: "movie", Source: "电影.国粤多音轨.1920x800/", Files: marshalRecordFiles([]orgRecordFile{{Fid: "old", Name: "电影.mkv", Orig: "video.mkv", Kind: "video"}})})
	names := copyLedgerNames(media, rows)
	facts := mediaCopyFactsOf(names["old"])
	if facts.Pix != "1080p" || !facts.Audio["国"] || !facts.Audio["粤"] {
		t.Fatalf("原目录信息未恢复: %+v / %v", facts, names)
	}
	p := decideWash(media, washFile{Name: "电影.1080p.粤语配音.mkv"}, "", "电影", &washStrategy{Mode: "replace"}, rows, nil, func(string) {})
	if p.decision != washNotBetter || !copyAudioCovered(p.why) {
		t.Fatalf("改名后不能丢失音轨包含关系: %+v", p)
	}
	raw, err := normalizeMediaCopiesSetting(`{"multi_audio":true,"dup_auto_hours":4,"dup_auto_action":"recommend","wash_ask":true}`)
	if err != nil || strings.Contains(raw, "dup_auto") || !strings.Contains(raw, "wash_ask") {
		t.Fatalf("配置迁移: %s %v", raw, err)
	}
	if _, err = normalizeMediaCopiesSetting(`{"multi_audio":"true"}`); err == nil {
		t.Fatal("错误开关类型必须拒绝")
	}
}

func TestMediaCopiesWashProtectsLibrary(t *testing.T) {
	enableCopyConfig(t, `{"multi_resolution":true,"multi_audio":true,"multi_version":true}`)
	media := &TmdbMedia{MediaType: "movie", Title: "电影"}
	old := []model.SyncedFile{{FileID: "old", RelPath: "库/电影/电影.1080p.国粤多音轨.mkv.strm"}}
	plan := decideWash(media, washFile{Name: "电影.1080p.粤语配音.mkv"}, "", "电影", &washStrategy{Mode: "replace"}, old, nil, func(string) {})
	if plan.decision != washNotBetter || len(plan.victims) != 0 {
		t.Fatalf("已有国粤版本不应被单音轨覆盖: %+v", plan)
	}
	plan = decideWash(media, washFile{Name: "电影.2160p.粤语配音.mkv"}, "", "电影", &washStrategy{Mode: "replace"}, old, nil, func(string) {})
	if plan.decision != washSkip || len(plan.victims) != 0 {
		t.Fatalf("不同分辨率应保留: %+v", plan)
	}
	plan = decideWash(media, washFile{Name: "电影.1080p.IMAX.粤语配音.mkv"}, "", "电影", &washStrategy{Mode: "replace"}, old, nil, func(string) {})
	if plan.decision != washSkip || len(plan.victims) != 0 {
		t.Fatalf("不同版本应保留: %+v", plan)
	}
}
