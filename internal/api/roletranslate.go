package api

// VICETK: 角色名中文化（移植自 emby-toolkit 的 AI 翻译能力）
//
// TMDB credits.cast 里的 character 是原文（「Forrest Gump」），115-station 刮削写 NFO
// 时照抄 —— Emby 里角色名全程英文。这里在写 NFO 前把它翻译成中文：
//
//	管线：nfoActorsOf（scrape.go，挂钩单行）→ applyVicetkZhRoles
//	      → 查 VicetkRoleMeta 缓存 → 未命中的批量送 AI（复用 aiChat，OpenAI 兼容协议）
//	      → 写缓存 → 替换 Role 字段
//
// 防重复翻译（ETK 同思想、115-station 同实现）：翻译过一次就落 VicetkRoleMeta 表，
// ZhRole 为空 = 查过但失败，按 FetchedAt 退避（VICETK_ROLE_RETRY 24 小时内不再试），
// 同一部片反复重刮、同一角色多集出现都不再消耗 Token。
//
// 开关：Setting 键 vicetk.role_translate（"on" 才启用，默认关）。AI 配置复用
// 「AI 增强识别」那一套（loadAIRecognizeCfg）—— 用户不用再填一遍地址。

import (
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"115-station/internal/model"

	"gorm.io/gorm/clause"
)

const (
	// vicetkRoleTranslateSetting 功能开关的 Setting 键
	vicetkRoleTranslateSetting = "vicetk.role_translate"
	// vicetkRoleRetry 翻译失败的退避窗口：24 小时内不重试
	vicetkRoleRetry = 24 * time.Hour
	// vicetkRoleBatch 每次请求最多带几条角色名（短文本，50 条以内一次请求足够）
	vicetkRoleBatch = 40
	// vicetkRoleTimeout 单次 AI 请求超时
	vicetkRoleTimeout = 60 * time.Second
)

// vicetkRoleTranslateEnabled 读开关。Setting 里存 "on" 才开，其余（含没配）都关
func vicetkRoleTranslateEnabled() bool {
	if model.DB == nil {
		return false
	}
	var row model.Setting
	if err := model.DB.Select("value").Where("key = ?", vicetkRoleTranslateSetting).First(&row).Error; err != nil {
		return false
	}
	return strings.TrimSpace(row.Value) == "on"
}

// vicetkRoleNeed 带缓存的翻译任务：原文 + 人物 ID
type vicetkRoleNeed struct {
	TmdbID    int
	Character string
}

// vicetkZhRolesFor 批量取角色名的中文版：先查缓存，未命中的批量送 AI 再写缓存。
// 返回 原文 → 中文 的映射；翻译失败的原语不出现在结果里（NFO 保持原文）。
// 整个函数不含 AI 调用之外的网络与 115 请求，刮削管线内可安全同步调用。
func vicetkZhRolesFor(needs []vicetkRoleNeed) map[string]string {
	out := map[string]string{}
	if len(needs) == 0 || model.DB == nil {
		return out
	}

	// 1. 查缓存（一次 IN 查询拿全部）
	pending := make([]vicetkRoleNeed, 0, len(needs))
	for _, n := range needs {
		if n.Character == "" || hasHan(n.Character) {
			continue // 空角色名或已是中文的不翻
		}
		out[n.Character] = "" // 先占位：最终没翻出来时保持原文
		pending = append(pending, n)
	}
	if len(pending) == 0 {
		return out
	}

	ids := make([]int, 0, len(pending))
	for _, n := range pending {
		ids = append(ids, n.TmdbID)
	}
	var rows []model.VicetkRoleMeta
	if err := model.DB.Where("tmdb_id IN ?", uniqueInts(ids)).Find(&rows).Error; err == nil {
		cached := map[string]model.VicetkRoleMeta{}
		for _, r := range rows {
			cached[r.Character] = r
		}
		still := make([]vicetkRoleNeed, 0, len(pending))
		for _, n := range pending {
			if hit, ok := cached[n.Character]; ok {
				if hit.ZhRole != "" {
					out[n.Character] = hit.ZhRole
				} else if time.Since(hit.FetchedAt) < vicetkRoleRetry {
					// 查过但失败，退避期内不重试
				} else {
					still = append(still, n) // 退避过期，重新试
				}
			} else {
				still = append(still, n)
			}
		}
		pending = still
	}

	// 2. 未命中且不在退避期的，批量送 AI
	for i := 0; i < len(pending); i += vicetkRoleBatch {
		end := i + vicetkRoleBatch
		if end > len(pending) {
			end = len(pending)
		}
		vicetkTranslateBatch(pending[i:end], out)
	}
	return out
}

// vicetkTranslateBatch 一批角色名送 AI 翻译，结果直接写进 out 并落缓存
func vicetkTranslateBatch(batch []vicetkRoleNeed, out map[string]string) {
	cfg := loadAIRecognizeCfg()
	if cfg == nil || cfg.URL == "" {
		log.Printf("[VICETK角色] ○ 未配置 AI 接口，角色名保持原文（到「AI 增强识别」填地址即可共用）")
		vicetkCacheRoles(batch, "") // AI 没配也记账：退避期内不重复查询、不刷屏
		return
	}

	// 原文列表（去重）
	uniq := map[string]bool{}
	items := make([]string, 0, len(batch))
	for _, n := range batch {
		if !uniq[n.Character] {
			uniq[n.Character] = true
			items = append(items, n.Character)
		}
	}

	// 提示词：影视角色名直译，JSON 返回，不给解释
	prompt := fmt.Sprintf(
		"把下面这些影视作品里的角色名（character）翻译成简体中文。"+
			"要求：人名照影视圈通行译法，称号保留（如 Captain → 上尉/队长按知名译法）；"+
			"不确定的保留原文。只输出 JSON 对象，键是原文、值是中文，不要任何解释。\n\n%+v", items)

	messages := []map[string]string{
		{"role": "system", "content": "你是影视元数据翻译助手，只输出 JSON。"},
		{"role": "user", "content": prompt},
	}
	reply, err := aiChat(*cfg, messages, 2000, vicetkRoleTimeout)
	if err != nil {
		log.Printf("[VICETK角色] ✗ AI 翻译失败（%v），本批 %d 条保持原文，%s 后重试", err, len(items), vicetkRoleRetry)
		vicetkCacheRoles(batch, "") // 失败也记缓存（空值），进入退避
		return
	}

	// 解析 AI 的 JSON 回复（容忍 ```json 包裹）
	reply = strings.TrimSpace(reply)
	reply = strings.TrimPrefix(reply, "```json")
	reply = strings.TrimPrefix(reply, "```")
	reply = strings.TrimSuffix(reply, "```")
	reply = strings.TrimSpace(reply)
	parsed := map[string]string{}
	if err := json.Unmarshal([]byte(reply), &parsed); err != nil {
		log.Printf("[VICETK角色] ✗ AI 回复不是合法 JSON，本批保持原文: %.120s", reply)
		vicetkCacheRoles(batch, "")
		return
	}

	// 应用结果：只接受「非空、含汉字、≠原文」的翻译
	now := time.Now()
	for _, n := range batch {
		zh := strings.TrimSpace(parsed[n.Character])
		if zh == "" || zh == n.Character || !hasHan(zh) {
			zh = ""
		}
		if zh != "" {
			out[n.Character] = zh
		}
		vicetkUpsertRoleMeta(model.VicetkRoleMeta{TmdbID: n.TmdbID, Character: n.Character, ZhRole: zh, FetchedAt: now})
	}
}

// vicetkUpsertRoleMeta 复合主键 upsert（glebarez/sqlite 下 Save 对零值自增主键不可靠，
// 用 recogmemory.go 同款 OnConflict 写法）
func vicetkUpsertRoleMeta(row model.VicetkRoleMeta) {
	if err := model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tmdb_id"}, {Name: "character"}},
		DoUpdates: clause.AssignmentColumns([]string{"zh_role", "fetched_at"}),
	}).Create(&row).Error; err != nil {
		log.Printf("[VICETK角色] ○ 缓存写入失败（不影响本次结果）: %v", err)
	}
}

// vicetkCacheRoles 整批按失败记账（ZhRole 空 + FetchedAt=now，进入退避）
func vicetkCacheRoles(batch []vicetkRoleNeed, _ string) {
	now := time.Now()
	for _, n := range batch {
		vicetkUpsertRoleMeta(model.VicetkRoleMeta{TmdbID: n.TmdbID, Character: n.Character, ZhRole: "", FetchedAt: now})
	}
}

// applyVicetkZhRoles 挂钩入口：给 nfoActorsOf 的结果替换 Role 字段。
// 开关关闭时原样返回，零开销。
// VICETK（2026-11-26）：翻译开关与「饰/配」前缀移到演职人员配置（personfill）里
// 独立控制——personFillCfg.RoleTranslate 开才翻、RolePrefix 非空才加前缀；
// 全局 vicetk.role_translate 键保留兼容（personfill 未存过旧开关时回退它）。
func applyVicetkZhRoles(actors []nfoActor) []nfoActor {
	if len(actors) == 0 {
		return actors
	}
	on, prefix := vicetkPeopleRoleCfg()
	if !on {
		return actors
	}
	needs := make([]vicetkRoleNeed, 0, len(actors))
	for _, a := range actors {
		id := 0
		if a.TmdbID != "" {
			if v, err := strconv.Atoi(a.TmdbID); err == nil {
				id = v
			}
		}
		needs = append(needs, vicetkRoleNeed{TmdbID: id, Character: a.Role})
	}
	zh := vicetkZhRolesFor(needs)
	if len(zh) == 0 {
		return actors
	}
	changed := 0
	for i := range actors {
		if z, ok := zh[actors[i].Role]; ok && z != "" {
			actors[i].Role = vicetkWithRolePrefix(z, prefix)
			changed++
		}
	}
	if changed > 0 {
		log.Printf("[VICETK角色] ✓ 本片 %d 条角色名已中文化（共 %d 条演员）", changed, len(actors))
	}
	return actors
}

// uniqueInts 去重保序
func uniqueInts(in []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// vicetkPeopleRoleCfg VICETK（2026-11-26）：读演职人员配置里的角色翻译开关与前缀。
// 返回 (翻译开?, 前缀)。personfill Setting 里存了 role_translate 用它；没存过
// （升级上来的旧库）回退全局 vicetk.role_translate 键，行为不突变。
// 前缀为空 = 不加。读不到 h 时用全局单例（模型 DB + notifyConfigSource）。
func vicetkPeopleRoleCfg() (bool, string) {
	var c personFillCfg
	if model.DB != nil {
		if h := vicetkHandler(); h != nil {
			c = h.loadPersonFillCfg()
		}
	}
	if !c.RoleTranslate {
		// 旧库回退：personfill 没存新字段时按全局开关走（明确关掉的不回退）
		if !rawHasPersonfillRoleKey() && vicetkRoleTranslateEnabled() {
			return true, c.RolePrefix
		}
		return false, ""
	}
	return true, strings.TrimSpace(c.RolePrefix)
}

// rawHasPersonfillRoleKey personfill Setting 的 JSON 里有没有 role_translate 键
//（区分「没配置过」与「明确关掉」）
func rawHasPersonfillRoleKey() bool {
	if model.DB == nil {
		return false
	}
	var row model.Setting
	if err := model.DB.Select("value").Where("key = ?", personFillSetting).First(&row).Error; err != nil {
		return false
	}
	return strings.Contains(row.Value, "role_translate")
}

// vicetkWithRolePrefix VICETK：给角色名加显示前缀（ETK _format_actor_role_for_emby 同款语义）。
// prefix 非空统一用它；空格隔开（「饰 角色名」）。已经是中文的角色名直接加前缀；
// role 为空或「演员/配音」这类通用占位不加。
func vicetkWithRolePrefix(role, prefix string) string {
	role = strings.TrimSpace(strings.TrimSpace(role))
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || role == "" || role == "演员" || role == "配音" {
		return role
	}
	return prefix + " " + role
}
