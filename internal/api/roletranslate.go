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
 "context"
 "sync"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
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
	// vicetkRoleSkipDetail 每批最多打几条「跳过」明细（ETK 逐条打，本库角色多，封顶免刷屏）
	vicetkRoleSkipDetail = 5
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

// vicetkRoleStats 一轮角色名翻译的计数。口径照 ETK tasks/helpers.py 的
// 「翻译统计汇总」：待翻词条 → 缓存命中 → 实际提交 → 翻译结果，四项分开记，
// 用户一眼能看出「这轮为什么慢/为什么还留着英文」。
// 词条按角色名原文去重计（同一角色在多集/多演员里出现只算一个）。
type vicetkRoleStats struct {
	Pending  int // 待翻词条（去重后的角色名数）
	CacheHit int // 缓存命中（vicetk_role_meta 里已有中文）
	Backoff  int // 查过但失败，退避期内不再试
	Submit   int // 实际提交给 AI 的词条
	Batches  int // 实际分几个批次
	Filled   int // 拿到中文并回填
	Blank    int // AI 没给这一条
	Same     int // 给了但和原文一样
	NoHan    int // 给了但不含汉字
	Failed   int // 请求失败 / 回复不是 JSON
}

// vicetkZhRolesFor 批量取角色名的中文版：先查缓存，未命中的批量送 AI 再写缓存。
// 返回 原文 → 中文 的映射；翻译失败的原语不出现在结果里（NFO 保持原文）。
// 整个函数不含 AI 调用之外的网络与 115 请求，刮削管线内可安全同步调用。
func vicetkZhRolesFor(needs []vicetkRoleNeed) map[string]string {
	out, _ := vicetkZhRolesForStats("", needs)
	return out
}

// vicetkZhRolesForStats vicetkZhRolesFor 的带计数版（日志汇总要用）。
// ctx 是日志里的上下文（片名之类，ETK「上下文: 'title'」同款），空则不带。
func vicetkZhRolesForStats(ctx string, needs []vicetkRoleNeed) (map[string]string, vicetkRoleStats) {
	var st vicetkRoleStats
	out := map[string]string{}
	if len(needs) == 0 || model.DB == nil {
		return out, st
	}

	// 1. 归拢待翻的角色名：空 / 已是中文的跳过，同一 (人物, 角色) 只留一条
	pending := make([]vicetkRoleNeed, 0, len(needs))
	seenNeed := map[string]bool{}
	seenChar := map[string]bool{}
	for _, n := range needs {
		if n.Character == "" || vicetkRoleIsChinese(n.Character) {
			continue // 空角色名或已是中文的不翻
		}
		k := strconv.Itoa(n.TmdbID) + "\x00" + n.Character
		if seenNeed[k] {
			continue
		}
		seenNeed[k] = true
		seenChar[n.Character] = true
		out[n.Character] = "" // 先占位：最终没翻出来时保持原文
		pending = append(pending, n)
	}
	st.Pending = len(seenChar)
	if len(pending) == 0 {
		return out, st
	}

	// 2. 查缓存（一次 IN 查询拿全部）。键带上 tmdb_id：同一角色名在不同演员名下
	// 各记一行，命中关系不再串号
	ids := make([]int, 0, len(pending))
	for _, n := range pending {
		ids = append(ids, n.TmdbID)
	}
	var rows []model.VicetkRoleMeta
	if err := model.DB.Where("tmdb_id IN ?", uniqueInts(ids)).Find(&rows).Error; err == nil {
		cached := map[string]model.VicetkRoleMeta{} // (tmdb_id, character) → 行
		byChar := map[string]model.VicetkRoleMeta{} // character → 行（ETK 语义：翻译按原文文本缓存）
		for _, r := range rows {
			cached[strconv.Itoa(r.TmdbID)+"\x00"+r.Character] = r
			if vicetkRoleIsChinese(r.ZhRole) {
				byChar[r.Character] = r
			}
		}
		still := make([]vicetkRoleNeed, 0, len(pending))
		hit := map[string]bool{}
		for _, n := range pending {
			c, ok := cached[strconv.Itoa(n.TmdbID)+"\x00"+n.Character]
			if !ok {
				// 同一角色名换个人物/没写 tmdbid 的老 NFO：按原文复用，不再花 Token
				c, ok = byChar[n.Character]
			}
			if ok {
				switch {
				case vicetkRoleIsChinese(c.ZhRole):
					out[n.Character] = c.ZhRole
					hit[n.Character] = true
				case c.ZhRole == "" && time.Since(c.FetchedAt) < vicetkRoleRetry:
					st.Backoff++ // 查过但失败，退避期内不重试
				default:
					still = append(still, n) // 退避过期，重新试
				}
				continue
			}
			still = append(still, n)
		}
		st.CacheHit = len(hit)
		pending = still
	}

	// 3. 未命中且不在退避期的，批量送 AI
	// 日志排版对齐 ETK（ai_translator.py / tasks/helpers.py）：➜ 前缀 + [角色名翻译]
	// 标签 + 词条/批次进度 + 收尾「翻译统计汇总」
	if len(pending) == 0 {
		// 全在缓存里：不刷屏，详细模式留一行就够（ETK：所有词条均在缓存中找到）
		vlog("  ➜ [角色名翻译] %s%d 个词条无需调用 AI（缓存命中 %d，退避中 %d）。", ctxLabel(ctx), st.Pending, st.CacheHit, st.Backoff)
		return out, st
	}
	st.Submit = vicetkUniqChars(pending)
	st.Batches = (len(pending) + vicetkRoleBatch - 1) / vicetkRoleBatch
	if st.Batches > 1 {
		log.Printf("  ➜ [角色名翻译] %s数据量较大，已自动分块。共 %d 个词条，分为 %d 个批次，每批最多 %d 个。", ctxLabel(ctx), st.Submit, st.Batches, vicetkRoleBatch)
	} else {
		vlog("  ➜ [角色名翻译] %s开始处理 %d 个词条...", ctxLabel(ctx), st.Submit)
	}
    var mergeMu sync.Mutex
    totalBatches:=st.Batches
    _=runPipelineBatch(context.Background(),(len(pending)+vicetkRoleBatch-1)/vicetkRoleBatch,2,func(index int)error{
        i:=index*vicetkRoleBatch
		end := i + vicetkRoleBatch
		if end > len(pending) {
			end = len(pending)
		}
		no := i/vicetkRoleBatch + 1
		if totalBatches > 1 {
			log.Printf("  ➜ [角色名翻译] %s正在处理批次 %d/%d", ctxLabel(ctx), no, totalBatches)
		}
        localOut:=map[string]string{};localStats:=vicetkRoleStats{}
		vicetkTranslateBatch(pending[i:end], localOut, &localStats)
        mergeMu.Lock();for k,v:=range localOut{out[k]=v};st.Filled+=localStats.Filled;st.Blank+=localStats.Blank;st.Same+=localStats.Same;st.NoHan+=localStats.NoHan;st.Failed+=localStats.Failed;mergeMu.Unlock()
		if totalBatches > 1 {
			log.Printf("  ➜ [角色名翻译] %s批次 %d/%d 完成，成功 %d 个词条。", ctxLabel(ctx), no, totalBatches, localStats.Filled)
		}
        return nil
	})
	vicetkLogRoleStats(ctx, st)
	return out, st
}

// vicetkLogRoleStats 打印四项统计（排版照 ETK tasks/helpers.py 的「翻译统计汇总」）
func vicetkLogRoleStats(ctx string, st vicetkRoleStats) {
	skip := st.Blank + st.Same + st.NoHan
	vlog("[角色名翻译]%s 词条 %d，缓存 %d，退避 %d，提交 %d/%d批，成功 %d，跳过 %d，失败 %d", ctxTail(ctx), st.Pending, st.CacheHit, st.Backoff, st.Submit, st.Batches, st.Filled, skip, st.Failed)
	if st.Failed > 0 {
		log.Printf("[角色名翻译]%s 未完成词条 %d 个；本轮未写入有效翻译，保留待后续补全", ctxTail(ctx), st.Failed)
	}
	if skip > 0 {
		log.Printf("  ➜ 跳过明细: 回空 %d | 与原文相同 %d | 无汉字 %d", st.Blank, st.Same, st.NoHan)
	}
}

// ctxLabel 日志里的上下文前缀：有片名就「《空军一号》」，没有就空串
func ctxLabel(ctx string) string {
	return strings.TrimSpace(ctx)
}

// ctxTail 汇总行尾的上下文：有片名就「（《空军一号》）」，没有就空串
func ctxTail(ctx string) string {
	if ctx = strings.TrimSpace(ctx); ctx == "" {
		return ""
	}
	return "（" + ctx + "）"
}

// vicetkUniqChars 列表里去重后的角色名个数（统计「词条」用）
func vicetkUniqChars(list []vicetkRoleNeed) int {
	seen := map[string]bool{}
	for _, n := range list {
		seen[n.Character] = true
	}
	return len(seen)
}

// vicetkTranslateBatch 一批角色名送 AI 翻译，结果直接写进 out 并落缓存
var roleTranslationSlots=make(chan struct{},2)
func vicetkTranslateBatch(batch []vicetkRoleNeed, out map[string]string, st *vicetkRoleStats) {
 roleTranslationSlots<-struct{}{};defer func(){<-roleTranslationSlots}()
	cfg := loadAIRecognizeCfg()
	if cfg == nil || cfg.URL == "" {
		log.Printf("  ➜ [角色名翻译] AI未启用（未配置接口），角色名保持原文。到「系统配置 → AI 增强识别」填地址即可共用。")
		vicetkCacheRoles(batch, "") // AI 没配也记账：退避期内不重复查询、不刷屏
		st.Failed += vicetkUniqChars(batch)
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

	// 提示词：影视角色名直译，JSON 返回，不给解释。
	// 2026-11-28 强化：职位/身份词（Prosecutor→检察官）、韩文/日文角色名也必须翻，
	// 此前「不确定的保留原文」让 AI 把这些通用词也拒翻了（138 条空退避的主因）
	prompt := "把下面这些影视作品里的角色名（character）翻译成简体中文。" +
		"要求：人名照影视圈通行译法；职位/身份描述词也要翻（Prosecutor → 检察官、" +
		"Interview → 受访者、Film Director → 电影导演）；韩文/日文角色名翻成中文；" +
		"每个词都必须给出中文，实在无法意译的音译。只输出 JSON 对象，键是原文、值是中文，" +
		"不要任何解释，不要保留原文。\n\n" + vicetkJSONList(items)

	messages := []map[string]string{
		{"role": "system", "content": "你是影视元数据翻译助手，只输出 JSON。"},
		{"role": "user", "content": prompt},
	}
	reply, err := aiChat(*cfg, messages, 2000, vicetkRoleTimeout)
	if err != nil {
		log.Printf("  ➜ [角色名翻译] 翻译时发生错误: %v。本批 %d 条保持原文，%s 后重试。", err, len(items), vicetkRoleRetry)
		vicetkCacheRoles(batch, "") // 失败也记缓存（空值），进入退避
		st.Failed += len(items)
		return
	}
	// AI 原样回复只进详细日志（ETK 同款：原始文本 debug 级）
	logTrace("  ➜ [角色名翻译] ○ AI 回复（%d 词条）: %.300s", len(items), strings.ReplaceAll(strings.TrimSpace(reply), "\n", " "))

	// 解析 AI 的 JSON 回复（容忍 ```json 包裹）；解析失败时按 ETK 的做法尝试提取修复
	reply = strings.TrimSpace(reply)
	reply = strings.TrimPrefix(reply, "```json")
	reply = strings.TrimPrefix(reply, "```")
	reply = strings.TrimSuffix(reply, "```")
	reply = strings.TrimSpace(reply)
	parsed := map[string]string{}
	if err := json.Unmarshal([]byte(reply), &parsed); err != nil {
		// ETK 同款兜底：Markdown 代码块里剥 JSON（ai_translator.py _parse_json）
		if s := vicetkExtractJSON(reply); s != "" {
			if e2 := json.Unmarshal([]byte(s), &parsed); e2 == nil {
				log.Printf("  ➜ [角色名翻译] JSON直接解析失败，已从回复中提取 JSON 重新解析成功。")
			}
		}
		if len(parsed) == 0 {
			log.Printf("  ➜ [角色名翻译] 翻译出错：AI 回复不是合法 JSON，本批保持原文: %.120s", reply)
			vicetkCacheRoles(batch, "")
			st.Failed += len(items)
			return
		}
	}

	// 应用结果：只接受「非空、含汉字、≠原文」的翻译；不接受的按 ETK 的
	// 「- ➜ [跳过] 原名: 'x' -> 原因」逐条记（每批封顶几条，免刷屏）
	now := time.Now()
	detail, skipped := 0, 0
	for _, n := range batch {
		zh := strings.TrimSpace(parsed[n.Character])
		reason := ""
		switch {
		case zh == "":
			st.Blank++
			reason = "翻译结果为空"
		case zh == n.Character:
			st.Same++
			reason = "结果与原文相同 (未变)"
		case !vicetkRoleIsChinese(zh):
			st.NoHan++ // AI 回了但不含汉字——排查 AI 偶发英文回复
			reason = fmt.Sprintf("'%s' 未通过中文角色校验", zh)
		default:
			out[n.Character] = zh
			st.Filled++
			vicetkUpsertRoleMeta(model.VicetkRoleMeta{TmdbID: n.TmdbID, Character: n.Character, ZhRole: zh, FetchedAt: now})
			continue
		}
		skipped++
		if detail < vicetkRoleSkipDetail {
			detail++
			log.Printf("    - ➜ [跳过] 原名: '%s' -> %s", n.Character, reason)
		}
		vicetkUpsertRoleMeta(model.VicetkRoleMeta{TmdbID: n.TmdbID, Character: n.Character, ZhRole: "", FetchedAt: now})
	}
	if skipped > detail {
		log.Printf("    - ➜ [跳过] 其余 %d 条同类从略", skipped-detail)
	}
}

// vicetkUpsertRoleMeta 复合主键 upsert（glebarez/sqlite 下 Save 对零值自增主键不可靠，
// 用 recogmemory.go 同款 OnConflict 写法）
func vicetkUpsertRoleMeta(row model.VicetkRoleMeta) {
	if err := model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tmdb_id"}, {Name: "character"}},
		DoUpdates: clause.AssignmentColumns([]string{"zh_role", "fetched_at"}),
	}).Create(&row).Error; err != nil {
		log.Printf("  ➜ [角色名翻译] 写入翻译缓存失败（不影响本次结果）: %v", err)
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
		needs = append(needs, vicetkRoleNeed{TmdbID: id, Character: vicetkRoleContent(a.Role, prefix)})
	}
	zh := vicetkZhRolesFor(needs)
	changed := 0
	for i := range actors {
		original := actors[i].Role
		if z := zh[vicetkRoleContent(original, prefix)]; z != "" {
			actors[i].Role = z
		}
		if vicetkRoleIsChinese(actors[i].Role) {
			actors[i].Role = vicetkWithRolePrefix(actors[i].Role, prefix)
		}
		if actors[i].Role != original {
			changed++
		}
	}
	if changed > 0 {
		vlog("  ➜ [角色名翻译] 翻译完成并已回填：本片 %d 条角色名已中文化（共 %d 条演员）。", changed, len(actors))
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
// （区分「没配置过」与「明确关掉」）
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
	if prefix == "" {
		// ETK _format_actor_role_for_emby 默认行为：角色名中文时加「饰」前缀
		// （用户没填自定义前缀 ≠ 不加前缀；明确不要前缀填一个空格）
		prefix = "饰"
	}
	if role == "" || role == "演员" || role == "配音" {
		return role
	}
	role = vicetkRoleContent(role, prefix)
	if role == "" || role == "演员" || role == "配音" {
		return role
	}
	return prefix + " " + role
}

// vicetkRoleIsChinese 校验角色正文，避免「配 Wild Knuckles」仅凭一个汉字通过。
// 中文角色可带 Q、007 等短代号；完整外文单词仍须翻译。
func vicetkRoleIsChinese(role string) bool {
	role = vicetkRoleContent(role, "")
	if !hasHan(role) || role == "演员" || role == "配音" || role == "配" {
		return false
	}
	for _, word := range roleLatinWords.FindAllString(role, -1) {
		if len(word) > 2 || word != strings.ToUpper(word) {
			return false
		}
	}
	return true
}

var roleLatinWords = regexp.MustCompile(`[A-Za-z]+`)

// vicetkRoleContent 去掉当前显示前缀后再判断/翻译正文，兼容旧版默认前缀。
func vicetkRoleContent(role, prefix string) string {
	role = strings.TrimSpace(role)
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "饰"
	}
	for {
		before := role
		for _, p := range []string{prefix, "饰"} {
			if strings.HasPrefix(role, p+" ") {
				role = strings.TrimSpace(strings.TrimPrefix(role, p+" "))
			}
		}
		if before == role {
			return role
		}
	}
}

// vicetkExtractJSON ETK 兜底（ai_translator.py 同款）：回复不是纯 JSON 时，
// 从 Markdown 代码块 / 花括号片段里剥出最像 JSON 对象的那段。剥不出返回空。
func vicetkExtractJSON(s string) string {
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if j := strings.Index(rest, "```"); j >= 0 {
			return strings.TrimSpace(strings.TrimPrefix(rest[:j], "json"))
		}
	}
	if b := strings.Index(s, "{"); b >= 0 {
		if e := strings.LastIndex(s, "}"); e > b {
			return s[b : e+1]
		}
	}
	return ""
}

// vicetkJSONList 词条列表 → JSON 数组字符串（["a","b"]）。
// 2026-11-28 修复：此前 prompt 用 %+v（Go fmt）格式化 items——[]string 输出
// 成 [a b c]（空格分隔）：词条边界全靠 AI 猜，"Jamie Bennett" 和 "Rufus"
// 被合成一个键。JSON 数组带引号逗号，边界无歧义。
func vicetkJSONList(items []string) string {
	b, err := json.Marshal(items)
	if err != nil {
		return fmt.Sprint(items)
	}
	return string(b)
}
