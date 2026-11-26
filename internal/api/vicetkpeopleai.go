package api

// VICETK：演职人员「中文名 / 中文简介」的 AI 翻译兜底（zh_name_ai / zh_bio_ai 开关）
//
// ETK 行为（core_processor.py 批量翻译 + metadata_provider_db 缓存）：
//   TMDB 上没有中文名/简介时，用大模型把英文名/简介翻成中文，结果落缓存，
//   下次命中即不再调 AI。VICETK 复刻：通用缓存表 VicetkTextMeta（kind+src 主键），
//   退避 24h（同角色名），AI 接口复用「AI 增强识别」配置（loadAIRecognizeCfg）。

import (
	"encoding/json"
	"log"
	"strings"
	"time"

	"115-station/internal/model"

	"gorm.io/gorm/clause"
)

// vicetkTextRetry 翻译失败/无结果的退避时长（与角色名同口径）
const vicetkTextRetry = 24 * time.Hour

// vicetkAiText 把一段文本翻成中文（带缓存 + 退避）。kind = name / bio。
// 返回空 = 没翻出来（AI 未配 / 失败 / 本就中文），调用方保持原文。
func vicetkAiText(kind, src string) string {
	src = strings.TrimSpace(src)
	if src == "" || hasHan(src) {
		return "" // 已是中文或空，不翻
	}
	if model.DB == nil {
		return ""
	}
	// 缓存命中
	var hit model.VicetkTextMeta
	if err := model.DB.Where("kind = ? AND src = ?", kind, src).First(&hit).Error; err == nil {
		if hit.Zh != "" {
			return hit.Zh
		}
		if time.Since(hit.FetchedAt) < vicetkTextRetry {
			return "" // 退避期内，别反复烧 Token
		}
	}

	cfg := loadAIRecognizeCfg()
	if cfg == nil || cfg.URL == "" {
		vicetkCacheText(kind, src, "") // 记账退避
		return ""
	}

	// 按类型给提示词
	inst := "把下面这个影视演员名翻译成简体中文，只输出翻译结果，不要解释。"
	if kind == "bio" {
		inst = "把下面这段英文影视人物简介翻译成简体中文，只输出翻译结果，不要解释。"
	}
	messages := []map[string]string{
		{"role": "system", "content": "你是影视元数据翻译助手。"},
		{"role": "user", "content": inst + "\n\n" + src},
	}
	reply, err := aiChat(*cfg, messages, 800, vicetkRoleTimeout)
	if err != nil {
		log.Printf("  ➜ [AI翻译] 翻译时发生错误: %v（%s）", err, kind)
		vicetkCacheText(kind, src, "")
		return ""
	}
	zh := vicetkStripAIWrap(reply)
	if zh == "" || zh == src || !hasHan(zh) {
		vicetkCacheText(kind, src, "")
		return ""
	}
	vicetkCacheText(kind, src, zh)
	return zh
}

// vicetkStripAIWrap 去掉 AI 回复的引号/代码块/「翻译结果：」等包装
func vicetkStripAIWrap(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// 拆 JSON 数组 / 引号包裹（如 ["苏见明"] 或 "苏见明"）
	if s[0] == '[' {
		var arr []string
		if json.Unmarshal([]byte(s), &arr) == nil && len(arr) > 0 {
			return strings.TrimSpace(arr[0])
		}
	}
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'「」")
	// 去掉常见前缀
	for _, p := range []string{"翻译结果：", "翻译结果:", "中文名：", "中文名:", "译文：", "译文:"} {
		if strings.HasPrefix(s, p) {
			s = strings.TrimSpace(strings.TrimPrefix(s, p))
			break
		}
	}
	return strings.Trim(s, "\"'「」")
}

// vicetkCacheText 写缓存（Zh 空 = 记退避）
func vicetkCacheText(kind, src, zh string) {
	if model.DB == nil {
		return
	}
	row := model.VicetkTextMeta{Kind: kind, Src: src, Zh: zh, FetchedAt: time.Now()}
	if err := model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "kind"}, {Name: "src"}},
		DoUpdates: clause.AssignmentColumns([]string{"zh", "fetched_at"}),
	}).Create(&row).Error; err != nil {
		log.Printf("  ➜ [AI翻译] 写入翻译缓存失败（不影响结果）: %v", err)
	}
}
