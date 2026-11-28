package api

// VICETK（2026-11-28）：演员名 AI 中文化兜底（刮削写 NFO 路径）。
//
// nfoActorsOf 原来只查 PersonMeta 缓存（TMDB 中文名）；TMDB 没中文名的
// 外国演员（Da Bing）、韩文谚文名（이동진，unicode.Han 不认）写进 NFO
// 就是外文。这里在刮削时把没中文名的一批人名送 AI 翻译，结果落
// PersonMeta 缓存（下次直接命中，不发 AI）。
//
// 开关与角色名翻译同源（vicetkPeopleRoleCfg）——AI 没配 / 开关关时零请求。

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"115-station/internal/model"

	"gorm.io/gorm/clause"
)

// vicetkFillZhNames 给 cachedZhNames 没命中的人补 AI 中文名。
// zh 是「已缓存的中文名」（不完整）；cast 用来拿「原名 + id」。
// 返回补全后的 zh（新翻译的已写库）。
func vicetkFillZhNames(zh map[int]string, cast []tmdbCastMember) map[int]string {
	if model.DB == nil || len(cast) == 0 {
		return zh
	}
	// 开关与 AI 配置同角色名翻译
	on, _ := vicetkPeopleRoleCfg()
	if !on {
		return zh
	}
	cfg := loadAIRecognizeCfg()
	if cfg == nil {
		return zh
	}
	// 要翻的：缓存没中文名 + 名字非中文（英文/韩文/日文都翻）
	pending := make([]tmdbCastMember, 0, 8)
	for _, c := range cast {
		if c.ID == 0 || c.Name == "" {
			continue
		}
		if zh[c.ID] != "" || hasHan(c.Name) {
			continue
		}
		// 韩文谚文/日文假名也算要翻的（unicode.Han 只认汉字）
		pending = append(pending, c)
	}
	if len(pending) == 0 {
		return zh
	}
	// PersonMeta 里已记过空退避的不重翻（24h）
	var rows []model.PersonMeta
	ids := make([]int, 0, len(pending))
	for _, c := range pending {
		ids = append(ids, c.ID)
	}
	model.DB.Select("tmdb_id", "zh_name", "fetched_at").Where("tmdb_id IN ?", ids).Find(&rows)
	backoff := map[int]bool{}
	for _, r := range rows {
		if r.ZhName == "" && time.Since(r.FetchedAt) < 24*time.Hour {
			backoff[r.TmdbID] = true
		}
	}
	items := make([]string, 0, len(pending))
	byName := map[string]tmdbCastMember{}
	for _, c := range pending {
		if backoff[c.ID] {
			continue
		}
		if _, dup := byName[c.Name]; !dup {
			byName[c.Name] = c
			items = append(items, c.Name)
		}
	}
	if len(items) == 0 {
		return zh
	}

	// 提示词：任何语言的人名都给中文（含韩文谚文/日文假名/拉丁名）
	prompt := fmt.Sprintf(
		"把下面这些影视演员的名字翻译成简体中文（中文演员名用规范汉字写法，"+
			"外国演员名用通行中文译名，韩文/日文名翻成对应汉字）。"+
			"要求：人名按影视圈通行译法；只输出 JSON 对象，键是原名、值是中文，不要解释。\n\n%+v", items)
	messages := []map[string]string{
		{"role": "system", "content": "你是影视元数据翻译助手，只输出 JSON。"},
		{"role": "user", "content": prompt},
	}
	reply, err := aiChat(*cfg, messages, 2000, 60*time.Second)
	if err != nil {
		log.Printf("  ➜ [演员名翻译] ○ AI 翻译失败（本批 %d 人保持原名）: %v", len(items), err)
		return zh
	}
	reply = strings.TrimSpace(reply)
	reply = strings.TrimPrefix(reply, "```json")
	reply = strings.TrimPrefix(reply, "```")
	reply = strings.TrimSuffix(reply, "```")
	parsed := map[string]string{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(reply)), &parsed); err != nil {
		if s := vicetkExtractJSON(reply); s != "" {
			_ = json.Unmarshal([]byte(s), &parsed)
		}
		if len(parsed) == 0 {
			log.Printf("  ➜ [演员名翻译] ○ AI 回复不是 JSON（本批保持原名）: %.80s", reply)
			return zh
		}
	}
	now := time.Now()
	filled := 0
	for name, c := range byName {
		z := strings.TrimSpace(parsed[name])
		if z == "" || z == name || !hasHan(z) {
			z = "" // 翻译无效 → 记空退避
		} else {
			zh[c.ID] = z
			filled++
		}
		model.DB.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "tmdb_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"zh_name", "fetched_at"}),
		}).Create(&model.PersonMeta{TmdbID: c.ID, Name: c.Name, ZhName: z, FetchedAt: now})
	}
	if filled > 0 {
		log.Printf("  ➜ [演员名翻译] ✓ 本批 %d/%d 个演员名已中文化", filled, len(byName))
	}
	return zh
}
