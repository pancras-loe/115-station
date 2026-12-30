package api

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"115-station/internal/model"
)

// ==================== 演职人员 AI 中文化（角色名 + 人物名兜底） ====================
//
// 复用「自动整理 → AI 增强识别」的大模型接口（loadAIRecognizeCfg）：
//   A. 角色名 AI 中文化：批量把英文/外文角色名带片名上下文翻译成简体中文，
//      同时回写 Emby（电影 / 剧集 / 季 / 集）与本地 NFO <role>；
//      写回 Emby 始终通过 embyFullItem 取完整 DTO，避免丢失 MediaStreams / MediaSources。
//   B. 人物名 AI 兜底：TMDB 查不到中文名（含找不到 TMDB id）时用 AI 翻译人物名，
//      再走 embyPersonNameTaken 冲突检查后写回 Emby。
//
// 所有翻译结果落 SQLite（RoleTranslationCache），成功长期复用，失败按指数退避，
// 不重复消耗模型额度。

const (
	roleTranslateBatchSize = 20
	roleTranslateTimeout   = 45 * time.Second
	nameTranslateTimeout   = 25 * time.Second
)

// personAIChatHook 测试注入 AI 调用（默认走 aiChat）
var personAIChatHook = aiChat

// personAICfgHook 测试注入 AI 配置（默认走 loadAIRecognizeCfg）
var personAICfgHook = loadAIRecognizeCfg

// ---- 角色名判定与前缀 ----

// roleAbbreviation 2–5 位纯大写英文字母缩写（如 FBI / CIA / CEO / AI）视为无需强翻
func roleAbbreviation(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 2 || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// stripRolePrefix 剥掉开头已有的角色前缀（如 "饰 " 或 "饰"）
func stripRolePrefix(role, prefix string) string {
	s := strings.TrimSpace(role)
	p := strings.TrimSpace(prefix)
	if p == "" || s == "" {
		return s
	}
	if strings.HasPrefix(s, prefix) {
		return strings.TrimSpace(strings.TrimPrefix(s, prefix))
	}
	if strings.HasPrefix(s, p) {
		return strings.TrimSpace(strings.TrimPrefix(s, p))
	}
	return s
}

// roleDisplayReady 角色名内容本身是否已达到展示标准（含汉字或明确大写缩写）
func roleDisplayReady(role, prefix string) bool {
	c := stripRolePrefix(role, prefix)
	return c != "" && (hasHan(c) || roleAbbreviation(c))
}

// applyRolePrefix 给已就绪的角色名补上配置前缀（已有前缀不重复叠加）
func applyRolePrefix(role, prefix string) string {
	c := stripRolePrefix(role, prefix)
	if c == "" {
		return ""
	}
	if prefix == "" {
		return c
	}
	if strings.HasPrefix(role, prefix) {
		return strings.TrimSpace(role)
	}
	return prefix + c
}

// hasAlpha 是否包含任意字母（排除纯数字 / 标点 / 空白）
func hasAlpha(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// roleNeedsTranslate 是否需要送 AI 翻译：非空、含字母、不含汉字、且不是大写缩写
func roleNeedsTranslate(role, prefix string) bool {
	c := stripRolePrefix(role, prefix)
	if c == "" || hasHan(c) || roleAbbreviation(c) || !hasAlpha(c) {
		return false
	}
	return true
}

// ---- 缓存键与退避 ----

func aiTransCacheKey(kind, title, orig string) string {
	raw := kind + ":" + strings.ToLower(strings.TrimSpace(title)) + "|" + strings.ToLower(strings.TrimSpace(orig))
	if len(raw) <= 240 {
		return raw
	}
	sum := sha1.Sum([]byte(raw))
	return kind + ":sha1:" + hex.EncodeToString(sum[:])
}

func aiTransRetryAfter(tries int) time.Duration {
	switch {
	case tries <= 1:
		return 6 * time.Hour
	case tries == 2:
		return 24 * time.Hour
	default:
		return 7 * 24 * time.Hour
	}
}

func loadAITransCache(key string) (row model.RoleTranslationCache, ok bool) {
	if model.DB == nil {
		return row, false
	}
	if err := model.DB.First(&row, "cache_key = ?", key).Error; err != nil {
		return row, false
	}
	return row, true
}

func saveAITransCache(key, kind, title, orig, zh string) {
	if model.DB == nil {
		return
	}
	now := time.Now()
	var row model.RoleTranslationCache
	if model.DB.First(&row, "cache_key = ?", key).Error != nil {
		row = model.RoleTranslationCache{CacheKey: key, Kind: kind}
	}
	row.Title = truncateStr(strings.TrimSpace(title), 250)
	row.Orig = truncateStr(strings.TrimSpace(orig), 250)
	row.UpdatedAt = now
	if zh != "" {
		row.Zh = truncateStr(zh, 250)
		row.Tries = 0
		row.NextAt = time.Time{}
	} else {
		row.Zh = ""
		row.Tries++
		row.NextAt = now.Add(aiTransRetryAfter(row.Tries))
	}
	model.DB.Save(&row)
}

// extractJSONObject 从大模型回复中剥离 Markdown 代码块并截取最外层 JSON 对象
func extractJSONObject(reply string) string {
	s := strings.TrimSpace(reply)
	if strings.HasPrefix(s, "```") {
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[i+1:]
		}
		if j := strings.LastIndex(s, "```"); j >= 0 {
			s = s[:j]
		}
		s = strings.TrimSpace(s)
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

// ---- B：人物名 AI 兜底翻译 ----

// translatePersonNameAI TMDB 查不到中文名时，调 AI 翻译人物姓名（带缓存与退避）
func (r *personRunner) translatePersonNameAI(name string) string {
	orig := strings.TrimSpace(name)
	if orig == "" || hasHan(orig) {
		return ""
	}
	key := aiTransCacheKey("name", "", orig)
	if row, ok := loadAITransCache(key); ok {
		if row.Zh != "" {
			return row.Zh
		}
		if row.NextAt.After(time.Now()) {
			return ""
		}
	}
	cfg := personAICfgHook()
	if cfg == nil {
		if !r.aiNoCfgLogged {
			r.aiNoCfgLogged = true
			log.Printf("[演职人员] ○ 未启用「AI 增强识别」大模型接口，跳过 AI 人名/角色名翻译")
		}
		return ""
	}
	msgs := []map[string]string{
		{
			"role":    "system",
			"content": "你是影视资料编辑。把给定的外国演职员姓名翻译成中国大陆通用的简体中文译名（例如 Tom Hanks -> 汤姆·汉克斯）。只返回严格 JSON：{\"zh\":\"中文译名\"}。如果无法合理音译或不确定，返回 {\"zh\":\"\"}。不要输出任何多余解释。",
		},
		{
			"role":    "user",
			"content": orig,
		},
	}
	reply, err := personAIChatHook(*cfg, msgs, 128, nameTranslateTimeout)
	if err != nil {
		vlog("[演职人员] ○ AI 翻译人名 %q 失败: %v", orig, err)
		saveAITransCache(key, "name", "", orig, "")
		return ""
	}
	var out struct {
		Zh string `json:"zh"`
	}
	zh := ""
	if json.Unmarshal([]byte(extractJSONObject(reply)), &out) == nil {
		cand := cleanPersonName(toSimplified(out.Zh))
		if chineseNameOK(cand) && !strings.EqualFold(cand, orig) {
			zh = cand
		}
	}
	saveAITransCache(key, "name", "", orig, zh)
	return zh
}

// ---- A：角色名批量 AI 翻译 ----

// translateRolesBatchAI 批量翻译同一部片目的英文角色名，返回 原文(trim) -> 简体中文译名
func (r *personRunner) translateRolesBatchAI(title string, roles []string) map[string]string {
	out := map[string]string{}
	if len(roles) == 0 {
		return out
	}
	var pending []string
	seen := map[string]bool{}
	now := time.Now()
	for _, raw := range roles {
		orig := stripRolePrefix(raw, r.cfg.RolePrefix)
		if !roleNeedsTranslate(orig, "") || seen[orig] {
			continue
		}
		seen[orig] = true
		key := aiTransCacheKey("role", title, orig)
		if row, ok := loadAITransCache(key); ok {
			if row.Zh != "" {
				out[orig] = row.Zh
				continue
			}
			if row.NextAt.After(now) {
				continue
			}
		}
		pending = append(pending, orig)
	}
	if len(pending) == 0 {
		return out
	}
	cfg := personAICfgHook()
	if cfg == nil {
		if !r.aiNoCfgLogged {
			r.aiNoCfgLogged = true
			log.Printf("[演职人员] ○ 未启用「AI 增强识别」大模型接口，跳过 AI 角色名翻译")
		}
		return out
	}
	for start := 0; start < len(pending); start += roleTranslateBatchSize {
		if personLane.stopRequested() || stopRequestedGlobal() {
			break
		}
		end := start + roleTranslateBatchSize
		if end > len(pending) {
			end = len(pending)
		}
		batch := pending[start:end]
		got := requestRoleBatchAI(*cfg, title, batch)
		for _, orig := range batch {
			zh := got[orig]
			saveAITransCache(aiTransCacheKey("role", title, orig), "role", title, orig, zh)
			if zh != "" {
				out[orig] = zh
			}
		}
	}
	return out
}

func requestRoleBatchAI(cfg aiRecognizeCfg, title string, batch []string) map[string]string {
	res := map[string]string{}
	listJSON, _ := json.Marshal(batch)
	userMsg := fmt.Sprintf("影视作品：《%s》\n待翻译角色名列表（JSON 数组）：\n%s", title, string(listJSON))
	msgs := []map[string]string{
		{
			"role": "system",
			"content": "你是影视字幕与资料翻译专家。请根据作品名称，将给定的角色名列表翻译为简洁、自然的简体中文角色名。\n" +
				"规则：\n" +
				"1. 严格返回 JSON 对象，键必须与输入的原始角色名完全一致，值为简体中文译名；\n" +
				"2. 不要加“饰”等前缀，也不要夹杂解释；\n" +
				"3. 如果原文含括注如 (voice) / (uncredited) 可译成（配音）/ 去掉无意义标注；\n" +
				"4. 确实无法翻译时值留空字符串 \"\"。",
		},
		{"role": "user", "content": userMsg},
	}
	reply, err := personAIChatHook(cfg, msgs, 1024, roleTranslateTimeout)
	if err != nil {
		vlog("[演职人员] ○ 《%s》AI 批量翻译角色名失败（%d 条）: %v", title, len(batch), err)
		return res
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(extractJSONObject(reply)), &parsed); err != nil {
		vlog("[演职人员] ○ 《%s》AI 角色名响应解析失败: %v", title, err)
		return res
	}
	// 大小写不敏感兜底索引，防止模型偶尔改动大小写
	lowerMap := map[string]string{}
	for k, v := range parsed {
		lowerMap[strings.ToLower(strings.TrimSpace(k))] = v
	}
	for _, orig := range batch {
		rawZh, ok := parsed[orig]
		if !ok {
			rawZh = lowerMap[strings.ToLower(orig)]
		}
		zh := strings.TrimSpace(toSimplified(rawZh))
		zh = stripRolePrefix(zh, "饰")
		if zh != "" && hasHan(zh) && !strings.EqualFold(zh, orig) {
			res[orig] = zh
		}
	}
	return res
}

// ---- Emby 完整 DTO 角色写回（防丢 MediaStreams / MediaSources） ----

// adminUID 懒加载并缓存 Emby 管理员用户 ID（用于 embyFullItem 取完整 DTO）
func (r *personRunner) adminUID() (string, error) {
	if r.uidLoaded {
		return r.uid, r.uidErr
	}
	r.uidLoaded = true
	r.uid, r.uidErr = embyAdminUser(r.base, r.key)
	return r.uid, r.uidErr
}

// resolveRole 对单个原始角色名应用翻译表与前缀，返回目标展示文本及是否发生变化
func (r *personRunner) resolveRole(raw string, roleMap map[string]string) (want string, changed bool) {
	orig := strings.TrimSpace(raw)
	if orig == "" {
		return orig, false
	}
	content := stripRolePrefix(orig, r.cfg.RolePrefix)
	if zh := roleMap[content]; zh != "" {
		content = zh
	}
	if !roleDisplayReady(content, "") {
		return orig, false
	}
	want = applyRolePrefix(content, r.cfg.RolePrefix)
	return want, want != orig
}

// applyRolesToPeople 更新 People 切片中前 MaxCast 位演员（Actor/GuestStar）的 Role，返回实际变更数量
func (r *personRunner) applyRolesToPeople(people []any, roleMap map[string]string) int {
	if !r.cfg.RoleTranslate {
		return 0
	}
	changed := 0
	actors := 0
	for _, raw := range people {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := fmt.Sprint(m["Type"])
		if typ != "Actor" && typ != "GuestStar" {
			continue
		}
		actors++
		if r.cfg.MaxCast > 0 && actors > r.cfg.MaxCast {
			break
		}
		role, _ := m["Role"].(string)
		if want, ok := r.resolveRole(role, roleMap); ok {
			m["Role"] = want
			changed++
		}
	}
	return changed
}

// filterEmptyRolePeople 移除角色名为空的 Actor/GuestStar 引用（导演、编剧原样保留）。
// 防清空守卫：若过滤后一个演员都不剩（如纪录片/综艺在 TMDB 全员无角色名），整条跳过不删。
func filterEmptyRolePeople(people []any) ([]any, int) {
	totalActors, nonEmptyActors := 0, 0
	for _, raw := range people {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := fmt.Sprint(m["Type"])
		if typ != "Actor" && typ != "GuestStar" {
			continue
		}
		totalActors++
		if role, _ := m["Role"].(string); strings.TrimSpace(role) != "" {
			nonEmptyActors++
		}
	}
	if totalActors == 0 || nonEmptyActors == 0 || nonEmptyActors == totalActors {
		return people, 0
	}
	out := make([]any, 0, len(people))
	removed := 0
	for _, raw := range people {
		m, ok := raw.(map[string]any)
		if ok {
			typ := fmt.Sprint(m["Type"])
			if typ == "Actor" || typ == "GuestStar" {
				if role, _ := m["Role"].(string); strings.TrimSpace(role) == "" {
					removed++
					continue
				}
			}
		}
		out = append(out, raw)
	}
	return out, removed
}

// trimCastPeople 按 maxCast 上限裁剪 Actor/GuestStar（导演、编剧原样保留）。maxCast <= 0 不裁剪。
func trimCastPeople(people []any, maxCast int) ([]any, int) {
	if maxCast <= 0 {
		return people, 0
	}
	out := make([]any, 0, len(people))
	actors, removed := 0, 0
	for _, raw := range people {
		m, ok := raw.(map[string]any)
		if ok {
			typ := fmt.Sprint(m["Type"])
			if typ == "Actor" || typ == "GuestStar" {
				actors++
				if actors > maxCast {
					removed++
					continue
				}
			}
		}
		out = append(out, raw)
	}
	return out, removed
}

// peopleRefsNeedPrune 预判 Emby 列表里的 People 是否会被 D1（裁剪上限）或 D2（去空角色）改动
func peopleRefsNeedPrune(people []embyPersonRef, cfg personFillCfg) bool {
	totalActors, nonEmptyActors := 0, 0
	for _, p := range people {
		if p.Type != "Actor" && p.Type != "GuestStar" {
			continue
		}
		totalActors++
		if strings.TrimSpace(p.Role) != "" {
			nonEmptyActors++
		}
	}
	if cfg.DropEmptyRole && totalActors > 0 && nonEmptyActors > 0 && nonEmptyActors < totalActors {
		return true
	}
	if cfg.TrimCast && cfg.MaxCast > 0 && totalActors > cfg.MaxCast {
		return true
	}
	return false
}

// peopleRefsNeedRoleUpdate 预判 Emby 列表里的 People 是否有角色名或演员表需要更新（无变化不拉完整 DTO）
func (r *personRunner) peopleRefsNeedRoleUpdate(people []embyPersonRef, roleMap map[string]string) bool {
	if peopleRefsNeedPrune(people, r.cfg) {
		return true
	}
	if !r.cfg.RoleTranslate {
		return false
	}
	actors := 0
	for _, p := range people {
		if p.Type != "Actor" && p.Type != "GuestStar" {
			continue
		}
		actors++
		if r.cfg.MaxCast > 0 && actors > r.cfg.MaxCast {
			break
		}
		if _, changed := r.resolveRole(p.Role, roleMap); changed {
			return true
		}
	}
	return false
}

// collectTitleRoles 收集一部片目（Emby 主条目 + 剧集季/集）前 MaxCast 位演员的待译角色名
func (r *personRunner) collectTitleRoles(t embyTitleItem, childItems []embyChildBrief) []string {
	var needs []string
	collect := func(people []embyPersonRef) {
		actors := 0
		for _, p := range people {
			if p.Type != "Actor" && p.Type != "GuestStar" {
				continue
			}
			actors++
			if r.cfg.MaxCast > 0 && actors > r.cfg.MaxCast {
				break
			}
			if roleNeedsTranslate(p.Role, r.cfg.RolePrefix) {
				needs = append(needs, p.Role)
			}
		}
	}
	collect(t.People)
	for _, c := range childItems {
		collect(c.People)
	}
	return needs
}

type embyChildBrief struct {
	ID     string          `json:"Id"`
	Name   string          `json:"Name"`
	People []embyPersonRef `json:"People"`
}

func (r *personRunner) listSeriesChildren(seriesID string) []embyChildBrief {
	var out []embyChildBrief
	for start := 0; ; start += 200 {
		q := url.Values{
			"ParentId":         {seriesID},
			"Recursive":        {"true"},
			"IncludeItemTypes": {"Season,Episode"},
			"Fields":           {"People"},
			"StartIndex":       {strconv.Itoa(start)},
			"Limit":            {"200"},
			"EnableUserData":   {"false"},
			"EnableImages":     {"false"},
		}
		var page struct {
			Items []embyChildBrief `json:"Items"`
			Total int              `json:"TotalRecordCount"`
		}
		if err := embyGetJSON(r.base, r.key, "/Items", q, &page); err != nil {
			vlog("[演职人员] ○ 读取季集列表失败（%s）: %v", seriesID, err)
			return out
		}
		out = append(out, page.Items...)
		if len(page.Items) == 0 || start+len(page.Items) >= page.Total {
			return out
		}
	}
}

// writeItemRolesFullDTO 通过 embyFullItem 读取完整 DTO（天然保留 MediaStreams / MediaSources），
// 按顺序执行：角色名中文化 → 移除空角色演员（带防清空守卫）→ 按上限裁剪演员表，
// 写回 Emby 并标记回声抑制。返回 (角色名变更数, 移除的演员引用数)。
func (r *personRunner) writeItemRolesFullDTO(itemID, label string, roleMap map[string]string) (roleChanged, pruned int) {
	uid, err := r.adminUID()
	if err != nil {
		vlog("[演职人员] ○ 无法获取 Emby 管理员用户，跳过演员表写回: %v", err)
		return 0, 0
	}
	item, err := embyFullItem(r.base, r.key, uid, itemID)
	if err != nil {
		vlog("[演职人员] ○ 《%s》读取完整条目失败: %v", label, err)
		return 0, 0
	}
	people, _ := item["People"].([]any)
	roleChanged = r.applyRolesToPeople(people, roleMap)
	if r.cfg.DropEmptyRole {
		var n int
		people, n = filterEmptyRolePeople(people)
		pruned += n
	}
	if r.cfg.TrimCast && r.cfg.MaxCast > 0 {
		var n int
		people, n = trimCastPeople(people, r.cfg.MaxCast)
		pruned += n
	}
	if roleChanged == 0 && pruned == 0 {
		return 0, 0
	}
	item["People"] = people
	if err := embyUpdateItem(r.base, r.key, itemID, item); err != nil {
		vlog("[演职人员] ✗ 《%s》写回 Emby 演员表失败: %v", label, err)
		return 0, 0
	}
	// 写回会触发 Emby 重新入库推送，标记本地路径抑制回声
	if p := item.str("Path"); p != "" && r.mapPath != nil {
		local := filepath.FromSlash(r.mapPath(p))
		if local != "" {
			markEmbyMetaRewrite(local)
		}
	}
	return roleChanged, pruned
}

// syncTitleRoles 角色名中文化与演员表精简主流程：
// 若开启角色名中文化，收集待译角色并批量 AI 翻译；随后按需写回 Emby（主条目 + 剧集季/集），
// 返回角色译名表供随后的 syncTitleNFO 复用
func (r *personRunner) syncTitleRoles(t embyTitleItem) map[string]string {
	needTrim := r.cfg.TrimCast && r.cfg.MaxCast > 0
	if !r.cfg.RoleTranslate && !r.cfg.DropEmptyRole && !needTrim {
		return nil
	}
	var children []embyChildBrief
	if t.Type == "Series" {
		children = r.listSeriesChildren(t.ID)
	}
	var roleMap map[string]string
	if r.cfg.RoleTranslate {
		roleMap = map[string]string{}
		// 优先用豆瓣补源匹配角色名，命中者直接复用，不再送 AI 翻译
		if r.cfg.DoubanCast {
			if cels := r.doubanCastOf(t); len(cels) > 0 {
				fillDoubanRoles := func(people []embyPersonRef) {
					actors := 0
					for _, p := range people {
						if p.Type != "Actor" && p.Type != "GuestStar" {
							continue
						}
						actors++
						if r.cfg.MaxCast > 0 && actors > r.cfg.MaxCast {
							break
						}
						orig := stripRolePrefix(p.Role, r.cfg.RolePrefix)
						if !roleNeedsTranslate(orig, "") || roleMap[orig] != "" {
							continue
						}
						if c, ok := matchDoubanPerson(cels, p.Name, p.Type); ok && hasHan(c.Role) {
							roleMap[orig] = c.Role
						}
					}
				}
				fillDoubanRoles(t.People)
				for _, ch := range children {
					fillDoubanRoles(ch.People)
				}
			}
		}
		needs := r.collectTitleRoles(t, children)
		// 同时把本地 NFO 里已有的英文角色名也纳入同一批翻译（避免 NFO 里有而 Emby 没列全的漏掉）
		if r.nfoSync {
			if nfo, _ := r.titleNFOPath(t); nfo != "" {
				if raw, err := readSmallNFO(nfo); err == nil {
					needs = append(needs, extractNFORoles(raw, r.cfg.MaxCast, r.cfg.RolePrefix)...)
				}
			}
		}
		var aiNeeds []string
		for _, n := range needs {
			orig := stripRolePrefix(n, r.cfg.RolePrefix)
			if roleMap[orig] == "" {
				aiNeeds = append(aiNeeds, orig)
			}
		}
		for k, v := range r.translateRolesBatchAI(t.Name, aiNeeds) {
			roleMap[k] = v
		}
	}

	updatedRoles, prunedCast := 0, 0
	if r.peopleRefsNeedRoleUpdate(t.People, roleMap) {
		rc, pr := r.writeItemRolesFullDTO(t.ID, t.Name, roleMap)
		updatedRoles += rc
		prunedCast += pr
	}
	for _, ch := range children {
		if personLane.stopRequested() || stopRequestedGlobal() {
			break
		}
		if r.peopleRefsNeedRoleUpdate(ch.People, roleMap) {
			rc, pr := r.writeItemRolesFullDTO(ch.ID, t.Name+" / "+ch.Name, roleMap)
			updatedRoles += rc
			prunedCast += pr
		}
	}
	if updatedRoles > 0 {
		r.rolesUpdated += updatedRoles
		vlog("[演职人员] ✓ 《%s》Emby 角色名已中文化 %d 项", t.Name, updatedRoles)
	}
	if prunedCast > 0 {
		r.castTrimmed += prunedCast
		vlog("[演职人员] ✓ 《%s》Emby 演员表已精简 %d 项引用", t.Name, prunedCast)
	}
	return roleMap
}
