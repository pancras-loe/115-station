package api

import (
	"strings"
	"testing"
)

// TestTgIngestCaptionHTML VICETK 入库卡片（ETK 排版）渲染
func TestTgIngestCaptionHTML(t *testing.T) {
	e := mediaNotifEntry{
		Title: "测试影片", Year: "2025", Kind: "剧集",
		Episodes: "E01-E12（全）",
		Overview: strings.Repeat("剧情内容", 60),
	}
	s := tgIngestCaptionHTML(e)
	// 第 1 行：📺 图标 + 粗体标题 + 入库成功
	if !strings.Contains(s, "📺 <b>测试影片（2025） ✨ 入库成功</b>") {
		t.Fatalf("标题行: %q", s)
	}
	// 集数行（🎞️ + code 等宽，ETK 形态 S01E01-E12）
	if !strings.Contains(s, "🎞️ <b>集数</b>: <code>S01E01-E12</code>") {
		t.Fatalf("集数行: %q", s)
	}
	// 时间行（⏰ + code）
	if !strings.Contains(s, "⏰ <b>时间</b>: <code>2026/") {
		t.Fatalf("时间行: %q", s)
	}
	// 剧情行（📝，200 rune 截断）
	if !strings.Contains(s, "📝 <b>剧情</b>: ") {
		t.Fatalf("剧情行: %q", s)
	}
	idx := strings.Index(s, "📝 <b>剧情</b>: ")
	if n := len([]rune(s[idx+len("📝 <b>剧情</b>: "):])); n > 200 {
		t.Fatalf("剧情未截断: %d", n)
	}
	// 电影：无集数行、🎬 图标
	e2 := mediaNotifEntry{Title: "电影X", Year: "1999", Kind: "电影", Overview: "剧情"}
	s2 := tgIngestCaptionHTML(e2)
	if strings.Contains(s2, "集数") || !strings.Contains(s2, "🎬") {
		t.Fatalf("电影形态: %q", s2)
	}
	// 多季形态 S01-S05
	e3 := mediaNotifEntry{Title: "多季剧", Year: "2020", Kind: "剧集"}
	s3 := tgIngestCaptionHTML(e3)
	if !strings.Contains(s3, "S01") {
		t.Fatalf("多季默认行: %q", s3)
	}
}
