package api

import (
	"strings"
	"testing"
)

// TestTgIngestCaptionHTML VICETK 入库卡片六行模版渲染（TG HTML 模式）
func TestTgIngestCaptionHTML(t *testing.T) {
	e := mediaNotifEntry{
		Title: "测试影片", Year: "2025", Kind: "剧集",
		Episodes: "E01-E12（全）",
		orgMedia: &TmdbMedia{Overview: strings.Repeat("剧情内容", 30)},
	}
	s := tgIngestCaptionHTML(e)
	// 第 2 行：片名+入库成功（粗体）
	if !strings.Contains(s, "<b>测试影片（2025） → 入库成功</b>") {
		t.Fatalf("标题行: %q", s)
	}
	// 第 3 行：季集（紫色标记 + 单季集范围）
	if !strings.Contains(s, "<b>🟣 季集：</b>S01 E01-E12") {
		t.Fatalf("季集行: %q", s)
	}
	// 第 4 行：入库时间（蓝色标记 + 时间格式）
	if !strings.Contains(s, "<b>🔵 入库时间：</b>2026/") {
		t.Fatalf("时间行: %q", s)
	}
	// 第 5 行：红色分隔线
	if !strings.Contains(s, "🔴") {
		t.Fatalf("分隔线: %q", s)
	}
	// 第 6 行：剧情 70 rune 截断
	if !strings.Contains(s, "<b>⚫ 剧情：</b>") {
		t.Fatalf("剧情行: %q", s)
	}
	if n := len([]rune(strings.TrimPrefix(s[strings.Index(s, "⚫ 剧情：</b>")+len("⚫ 剧情：</b>"):], ""))); n > 70 {
		t.Fatalf("剧情未截断: %d", n)
	}
	// 电影：无季集行
	e2 := mediaNotifEntry{Title: "电影X", Year: "1999", Kind: "电影"}
	s2 := tgIngestCaptionHTML(e2)
	if strings.Contains(s2, "季集") {
		t.Fatalf("电影不应有季集行: %q", s2)
	}
	// 多季形态
	e3 := mediaNotifEntry{Title: "多季剧", Year: "2020", Kind: "剧集"}
	s3 := tgIngestCaptionHTML(e3)
	if !strings.Contains(s3, "<b>🟣 季集：</b>S01") {
		t.Fatalf("多季默认行: %q", s3)
	}
}
