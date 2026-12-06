package api

import (
	"testing"
	"time"

	"115-station/internal/model"
)

// TestVicetkAiText 覆盖：已中文不翻、无 AI 退避、缓存命中、strip 包装
func TestVicetkAiText(t *testing.T) {
	vicetkRoleTestDB(t)

	// 已中文不翻
	if got := vicetkAiText("name", "雷佳音"); got != "" {
		t.Errorf("中文名应直接跳过，得到 %q", got)
	}
	// 无 AI 配置：返回空并记退避
	if got := vicetkAiText("name", "Tom Hanks"); got != "" {
		t.Errorf("AI 未配置应返回空，得到 %q", got)
	}
	var row model.VicetkTextMeta
	if err := model.DB.Where("kind='name' AND src='Tom Hanks'").First(&row).Error; err != nil {
		t.Errorf("应记退避缓存: %v", err)
	}
	// 缓存命中（手工写一条中文）
	model.DB.Create(&model.VicetkTextMeta{Kind: "name", Src: "Brad Pitt", Zh: "布拉德·皮特", FetchedAt: time.Now()})
	if got := vicetkAiText("name", "Brad Pitt"); got != "布拉德·皮特" {
		t.Errorf("缓存命中应返回中文，得到 %q", got)
	}
}

func TestVicetkStripAIWrap(t *testing.T) {
	cases := map[string]string{
		`"苏见明"`:           "苏见明",
		`["苏见明"]`:         "苏见明",
		"翻译结果：苏见明":          "苏见明",
		"```苏见明```":         "苏见明",
		`「苏见明」`:           "苏见明",
	}
	for in, want := range cases {
		if got := vicetkStripAIWrap(in); got != want {
			t.Errorf("strip(%q)=%q 期望 %q", in, got, want)
		}
	}
}
