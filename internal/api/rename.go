package api

// ==================== 重命名模板引擎（CMS 20+ 变量完整支持） ====================
//
// 模板变量（与 CMS 完全对齐）：
//   {original_name}     原文件名
//   {ext}               扩展名（含.）
//   {title}             TMDB 中文标题
//   {en_title}          TMDB 英文译名；没有时原名是拉丁字母才用原名，否则为空（enTitleOf）
//   {first_letter}      标题拼音首字母（大写）
//   {year}              年份
//   {tmdb_id}           TMDB ID
//   {resource_pix}      分辨率
//   {resource_version}  资源版本（IMAX/HQ/3D/CC/DC等）
//   {resource_source}   来源平台（NF/DSNP/AMZN等）
//   {resource_type}     资源质量（BluRay/WEB-DL/HDTV）
//   {resource_effect}   特效（DV.HDR/DV/HDR/SDR）
//   {video_encode}      视频编码（H265.10bit/x264等）
//   {audio_encode}      音频编码（TrueHD.7.1/AAC2.0等）
//   {resource_team}     发布组
//   {fps}               帧率
//   {season_episode}    季集 SxxExx（双集文件 SxxExx-Exx）
//   {season_num}        季号
//   {episode_num}       集号
//   {disc_num}          盘号
//   {season_name}       季名（TMDB 季信息，可能为空；查询失败时也为空，用在目录模板里要留意）
//   {season_year}       季年份（可能为空）
//   {episode_name}      集名（TMDB 集信息，可能为空；双集文件两集用 & 连接）
//   {custom_regex_match} 自定义正则匹配结果
//
// 支持块语法：{变量非空则输出}，如 {first_letter}/{title} ({year}) [{tmdb_id}]

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"115-station/internal/model"
)

// RenameContext 重命名上下文（包含模板引擎需要的全部数据）
type RenameContext struct {
	OriginalName string
	Ext          string
	Media        *TmdbMedia
	Parsed       *ParsedName
	Resource     ResourceInfo
	SeasonName   string
	SeasonYear   string
	EpisodeName  string
	CustomRegex  string
	// EnTitle {en_title} 的值，模板用到时由 fillEnTitle 填（enTitleOf 的规则）
	EnTitle     string
	AudioTracks string
	Subtitles   string
}

// buildRenameContext 构建重命名上下文
func buildRenameContext(media *TmdbMedia, parsed *ParsedName, originalName string) *RenameContext {
	if parsed == nil {
		parsed = &ParsedName{}
	}
	ctx := &RenameContext{
		OriginalName: originalName,
		Ext:          pathExt(originalName),
		Media:        media,
		Parsed:       parsed,
		Resource:     ParseResourceInfo(originalName),
	}
	ctx.AudioTracks, ctx.Subtitles = renameLanguageLabels(originalName, parsed)
	if parsed != nil && parsed.Media != nil {
		ctx.Resource = parsed.Media.apply(ctx.Resource) // 文件名没写的画质信息由整理时读到的补上
	}
	return ctx
}

// renameLanguageLabels 文件名优先，缺失时从原目录逐级补充；未知语言不按 TMDB 猜测。
func renameLanguageLabels(name string, parsed *ParsedName) (string, string) {
	facts := mediaCopyFactsOf(name)
	if parsed != nil {
		for _, hint := range append([]string{parsed.Source}, parsed.Context...) {
			f := mediaCopyFactsOf(hint)
			if len(facts.Audio) == 0 {
				facts.Audio = f.Audio
			}
			if len(facts.Subtitles) == 0 {
				facts.Subtitles = f.Subtitles
			}
		}
	}
	var langs []string
	words := map[string]string{"国": "国语", "粤": "粤语", "英": "英语", "日": "日语", "韩": "韩语", "法": "法语", "德": "德语", "俄": "俄语"}
	for _, k := range []string{"国", "粤", "英", "日", "韩", "法", "德", "俄"} {
		if facts.Audio[k] {
			langs = append(langs, k)
		}
	}
	audio := ""
	if len(langs) == 1 {
		audio = words[langs[0]] + "音轨"
	} else if len(langs) > 1 {
		audio = strings.Join(langs, "") + "多音轨"
	}
	var subs []string
	for _, k := range []string{"简", "繁"} {
		if facts.Subtitles[k] {
			subs = append(subs, k)
		}
	}
	if len(subs) == 0 && facts.Subtitles["中"] {
		subs = append(subs, "中")
	}
	if facts.Subtitles["英"] {
		subs = append(subs, "英")
	}
	subtitle := ""
	if len(subs) > 0 {
		subtitle = strings.Join(subs, "") + "字幕"
		if subtitle == "中字幕" {
			subtitle = "中文字幕"
		}
	}
	return audio, subtitle
}

// ApplyTemplate 应用重命名模板，替换所有变量
// 支持块语法：{xxx非空则输出xxx包裹的内容}
func (ctx *RenameContext) ApplyTemplate(template string) string {
	result := template

	// 集名要打一次 TMDB，只有模板真的用到才去取（默认模板不用）
	if strings.Contains(template, "{episode_name") {
		ctx.fillEpisodeName()
	}
	if strings.Contains(template, "{season_name") || strings.Contains(template, "{season_year") {
		ctx.fillSeasonInfo()
	}
	if strings.Contains(template, "{en_title") || strings.Contains(template, "{en_name") {
		ctx.fillEnTitle()
	}
	replacements := ctx.allReplacements()
	addExpressionReplacements(template, replacements)

	// 第一步：处理 <> 块语法（变量非空才输出块内容）
	// 格式：<.{resource_pix}> → resource_pix 非空时输出 ".1080p"，空时输出 ""
	// 格式：<-{resource_team}> → resource_team 非空时输出 "-TnT"，空时输出 ""
	result = processBlocks(result, replacements)

	// 第二步：替换普通 {variable}
	for k, v := range replacements {
		result = strings.ReplaceAll(result, k, v)
	}

	// 输出统一清理：
	// 1. (.) 空括号 → 删掉（变量为空时残留）
	// 2. (.xxx) 有值括号 → 改为 .xxx（统一点分隔，不管模板用的什么括号语法）
	// 3. 连续点/横线 → 压缩为单个
	// 4. 首尾多余分隔符 → 去掉
	for strings.Contains(result, "(.)") {
		result = strings.ReplaceAll(result, "(.)", "")
	}
	result = parenValueRe.ReplaceAllString(result, "$1")
	for strings.Contains(result, "..") {
		result = strings.ReplaceAll(result, "..", ".")
	}
	for strings.Contains(result, "--") {
		result = strings.ReplaceAll(result, "--", "-")
	}
	// 连续空格同样压缩：默认模板的 en_title.replace('.', ' ') 会把
	// 「Mr. Peabody & Sherman」里的「点 + 空格」变成两个空格
	for strings.Contains(result, "  ") {
		result = strings.ReplaceAll(result, "  ", " ")
	}
	result = strings.Trim(result, ".-")
	result = strings.TrimSpace(result)

	// [[ ]] 是花括号的字面量转义：变量语法占用了 {}，要在文件名里输出真正的
	// 大括号只能这么写（前端 renderRenameExample 的示例渲染同款规则）。
	// 必须放在变量替换之后——先转义的话，转出来的 { 会被当成变量起始符
	result = strings.ReplaceAll(result, "[[", "{")
	result = strings.ReplaceAll(result, "]]", "}")

	return result
}

// parenValueRe 匹配 (.xxx) 形式（括号内有点+值）→ 提取 .xxx（去掉括号）
var parenValueRe = regexp.MustCompile(`\((\.[\w.-]+)\)`)

// templateExprRe 只开放无副作用的字符串变换，既满足命名清洗需要，也避免把模板变成
// 可执行脚本。replace 使用单引号参数，与前端规则构建器展示的写法保持一致。
var templateExprRe = regexp.MustCompile(`\{([a-z_]+)(?:\.replace\('([^']*)',\s*'([^']*)'\)|\.(lower|upper)\(\))\}`)

func addExpressionReplacements(template string, replacements map[string]string) {
	for _, match := range templateExprRe.FindAllStringSubmatch(template, -1) {
		base, ok := replacements["{"+match[1]+"}"]
		if !ok {
			continue
		}
		value := base
		switch match[4] {
		case "lower":
			value = strings.ToLower(value)
		case "upper":
			value = strings.ToUpper(value)
		default:
			value = strings.ReplaceAll(value, match[2], match[3])
		}
		replacements[match[0]] = value
	}
}

// processBlocks 处理 <> 块语法
// 语法：<任意文字{variable}任意文字> — 块内所有 {variable} 非空时输出整块，有空变量时丢弃整块
// 多变量块：<.{a}{b}> — a 和 b 都非空才输出
// 可嵌套变量：<({resource_effect}).{video_encode}> — effect 和 encode 都非空才输出
func processBlocks(template string, replacements map[string]string) string {
	for {
		// 找最深层的 <...> 块（不包含其他 <）
		start := -1
		replaced := false
		for i := 0; i < len(template); i++ {
			if template[i] == '<' && (i+1 >= len(template) || template[i+1] != '<') {
				start = i
			}
			if template[i] == '>' && start >= 0 {
				block := template[start+1 : i]
				// 检查块内是否有 {variable}
				if !strings.Contains(block, "{") {
					start = -1
					continue
				}
				// 替换块内所有变量
				blockContent := block
				allNonEmpty := true
				for k, v := range replacements {
					if strings.Contains(blockContent, k) {
						if v == "" {
							allNonEmpty = false
							break
						}
						blockContent = strings.ReplaceAll(blockContent, k, v)
					}
				}
				// 还有没有未替换的 {xxx}（可能是嵌套变量）
				if strings.Contains(blockContent, "{") {
					// 保守：假设未替换的变量为空
					allNonEmpty = false
				}
				if allNonEmpty {
					template = template[:start] + blockContent + template[i+1:]
				} else {
					template = template[:start] + template[i+1:]
				}
				// 模板长度已变，当前索引失效——必须从头重扫（原实现 continue
				// 带旧索引继续，插入内容更长时会错配）
				replaced = true
				break
			}
		}
		if replaced {
			continue // 重新从头扫描
		}
		if start >= 0 {
			// 残留未闭合的 '<'（用户模板少写了 '>'）：按字面量剔除并结束。
			// 原实现此处不改 template，外层 for 原样重扫 → 100% CPU 死循环
			template = strings.ReplaceAll(template, "<", "")
		}
		break
	}
	return template
}

// allReplacements 返回全部变量映射
func (ctx *RenameContext) allReplacements() map[string]string {
	return map[string]string{
		// 原始文件信息
		"{audio_tracks}":       ctx.AudioTracks,
		"{subtitles}":          ctx.Subtitles,
		"{original_name}":      ctx.OriginalName,
		"{ext}":                ctx.Ext,
		"{custom_regex_match}": ctx.CustomRegex,

		// TMDB 信息。TMDB 来的文本一律先过 sanitizeName 再进模板（MoviePilot 的
		// __convert_invalid_characters 同一时机）：标题里的「/」不洗会被当成目录分隔符
		// 把片目拆成两层（Fate/Zero），「:」等进了文件名 Windows / SMB 客户端不认。
		// 此前只有部分调用方洗了 Title，en_title 一直原样进文件名
		// （2026-09-28「Scooby-Doo 2: Monsters Unleashed」）。只洗变量值，模板自己的 / 分层不受影响
		"{title}":        sanitizeName(ctx.Media.Title),
		"{en_title}":     sanitizeName(strings.Join(strings.Fields(ctx.EnTitle), ".")),
		"{en_name}":      sanitizeName(strings.Join(strings.Fields(strings.ReplaceAll(ctx.EnTitle, ".", " ")), " ")),
		"{year}":         ctx.Media.Year,
		"{tmdb_id}":      fmt.Sprintf("%d", ctx.Media.TmdbID),
		"{first_letter}": titleFirstLetter(ctx.Media.Title),

		// 资源信息
		"{resource_pix}":     ctx.Resource.Pix,
		"{resource_version}": ctx.Resource.Version,
		"{resource_source}":  ctx.Resource.Source,
		"{resource_type}":    ctx.Resource.Type,
		"{resource_effect}":  ctx.Resource.Effect,
		"{video_encode}":     ctx.Resource.VideoEncode,
		"{audio_encode}":     ctx.Resource.AudioEncode,
		"{resource_team}":    ctx.Resource.Team,
		"{fps}":              ctx.Resource.FPS,
		"{disc_num}":         ctx.Resource.DiscNum,

		// 季集信息
		"{season_episode}": ctx.seasonEpisode(),
		"{season_num}":     fmt.Sprintf("%d", ctx.Parsed.Season),
		"{episode_num}":    fmt.Sprintf("%d", ctx.Parsed.Episode),
		"{season_name}":    sanitizeName(ctx.SeasonName),
		"{season_year}":    ctx.SeasonYear,
		"{episode_name}":   sanitizeName(ctx.EpisodeName),
	}
}

// seasonEpisode 返回 SxxExx 格式；一个文件装两集时是 SxxExx-Exx（Emby 的多集文件写法），
// 只写开始集的话第二集在 Emby 里就成了缺集
func (ctx *RenameContext) seasonEpisode() string {
	if ctx.Parsed.Season >= 0 && ctx.Parsed.Episode > 0 { // S00E09：特别篇
		return fmt.Sprintf("S%02d%s", ctx.Parsed.Season, ctx.Parsed.episodeTag())
	}
	if ctx.Parsed.Season > 0 {
		return fmt.Sprintf("S%02d", ctx.Parsed.Season)
	}
	return ""
}

// episodeNameLookup 取某一集的 TMDB 集名，取不到返回空。包级变量是给测试换假数据用的
var episodeNameLookup = tmdbEpisodeName

// 集名最长保留多少个字：115 文件名有长度上限，片名 + 画质串 + 两集集名很容易顶到
const episodeNameMaxRunes = 60

// reEpisodePlaceholderName TMDB 没有译名时回的占位集名（第 1 集 / Episode 1），写进文件名没有信息量
var reEpisodePlaceholderName = regexp.MustCompile(`(?i)^\s*(?:第\s*\d+\s*[集话話]|Episode\s*\d+|EP?\s*\d+)\s*$`)

// fillEpisodeName 按解析出的季集号填 {episode_name}。双集文件两集的名字用 & 连起来
// （/ 在文件名里不合法）；某一集没有像样的集名就只留有的那个
func (ctx *RenameContext) fillEpisodeName() {
	m, p := ctx.Media, ctx.Parsed
	if ctx.EpisodeName != "" || m == nil || p == nil || m.MediaType != "tv" || m.TmdbID <= 0 || p.Episode <= 0 {
		return
	}
	var names []string
	for _, e := range p.episodeList() {
		if n := strings.TrimSpace(episodeNameLookup(m.TmdbID, p.Season, e)); n != "" && !reEpisodePlaceholderName.MatchString(n) {
			names = append(names, n)
		}
	}
	name := strings.Join(names, " & ")
	if r := []rune(name); len(r) > episodeNameMaxRunes {
		name = strings.TrimSpace(string(r[:episodeNameMaxRunes]))
	}
	ctx.EpisodeName = name
}

// enTitleLookup 取 TMDB 英文译名，取不到返回空。包级变量是给测试换假数据用的
var enTitleLookup = tmdbEnTitle

// fillEnTitle 按 enTitleOf 填 {en_title}
func (ctx *RenameContext) fillEnTitle() {
	m := ctx.Media
	if ctx.EnTitle != "" || m == nil {
		return
	}
	en := ""
	if m.TmdbID > 0 && (m.MediaType == "movie" || m.MediaType == "tv") {
		en = enTitleLookup(m.MediaType, m.TmdbID)
	}
	ctx.EnTitle = enTitleOf(en, m.OriginalTitle)
}

// enTitleOf {en_title} 的取值：TMDB 英文译名优先；没有时原名是拉丁字母写的才用原名，否则留空。
// 原来直接用原名（original_title / original_name），国产、日韩的片子原名就是中文 / 日文 / 韩文，
// 改出来「凡人修仙传.凡人修仙传.S01E197」（2026-10-24）。留空时模板里 <.{en_title…}> 整块不输出
func enTitleOf(en, original string) string {
	if en = strings.TrimSpace(en); en != "" && isLatinTitle(en) {
		return en
	}
	if original = strings.TrimSpace(original); isLatinTitle(original) {
		return original
	}
	return ""
}

// isLatinTitle 名字里的字母全是拉丁字母（带重音的 Amélie 也算），数字与标点不管；一个字母都没有的不算
func isLatinTitle(s string) bool {
	letters := 0
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		if !unicode.Is(unicode.Latin, r) {
			return false
		}
		letters++
	}
	return letters > 0
}

// tmdbEnTitle 英文译名取自详情（识别校验时多半已缓存 30 分钟）。失败按没有译名处理，记一会儿免得每集撞一次超时
func tmdbEnTitle(kind string, id int) string {
	if model.DB == nil {
		return ""
	}
	key := fmt.Sprintf("%s:%d", kind, id)
	if episodeNameRecentlyFailed(key) {
		return ""
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return ""
	}
	d, err := tc.detailOf(kind, id)
	if err != nil {
		episodeNameMarkFailed(key)
		log.Printf("[重命名] ✗ 取 TMDB 英文译名失败 %s=%d: %v（{en_title} 退回原名）", kind, id, err)
		return ""
	}
	if d == nil {
		return ""
	}
	return d.EnTitle
}

// seasonInfoLookup 取某一季的 TMDB 季名与首播日期，取不到返回空。包级变量是给测试换假数据用的
var seasonInfoLookup = tmdbSeasonInfo

// fillSeasonInfo 按解析出的季号填 {season_name} / {season_year}。
// 季名不过滤「第 N 季」：它本来就是合格的季目录名，集名的占位名才没有信息量
func (ctx *RenameContext) fillSeasonInfo() {
	m, p := ctx.Media, ctx.Parsed
	if ctx.SeasonName != "" || ctx.SeasonYear != "" || m == nil || p == nil || m.MediaType != "tv" || m.TmdbID <= 0 || p.Season < 0 {
		return
	}
	if p.Season == 0 && p.Episode == 0 {
		return // 季号没解析出来（0 是缺省值，不是特别篇）
	}
	name, air := seasonInfoLookup(m.TmdbID, p.Season)
	ctx.SeasonName = strings.TrimSpace(name)
	ctx.SeasonYear = dateYear(air)
}

// tmdbSeasonInfo 季名与首播日期取自剧的详情（识别校验时多半已缓存 30 分钟），不单独按季请求
func tmdbSeasonInfo(tvID, season int) (name, airDate string) {
	if model.DB == nil {
		return "", ""
	}
	key := fmt.Sprintf("tv:%d", tvID)
	if episodeNameRecentlyFailed(key) {
		return "", ""
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return "", ""
	}
	d, err := tc.detailOf("tv", tvID)
	if err != nil {
		episodeNameMarkFailed(key)
		log.Printf("[重命名] ✗ 取 TMDB 季信息失败 tv=%d: %v（{season_name} / {season_year} 留空）", tvID, err)
		return "", ""
	}
	if d == nil {
		return "", "" // 条目已不存在（404）
	}
	return d.SeasonNames[season], d.Seasons[season]
}

func episodeNameRecentlyFailed(key string) bool {
	episodeNameFailMu.Lock()
	defer episodeNameFailMu.Unlock()
	at, ok := episodeNameFail[key]
	return ok && time.Since(at) < episodeNameFailTTL
}

func episodeNameMarkFailed(key string) {
	episodeNameFailMu.Lock()
	episodeNameFail[key] = time.Now()
	episodeNameFailMu.Unlock()
}

// 集名 / 季信息查询失败的记一会儿：tmdbSeasonEpisodes 失败不缓存，一季几十集挨个撞超时会把整理拖住
var (
	episodeNameFailMu sync.Mutex
	episodeNameFail   = map[string]time.Time{}
)

const episodeNameFailTTL = 5 * time.Minute

// tmdbEpisodeName 集名走刮削同一份季集缓存（6 小时），同一季只请求一次
func tmdbEpisodeName(tvID, season, ep int) string {
	if model.DB == nil {
		return ""
	}
	key := fmt.Sprintf("%d:%d", tvID, season)
	if episodeNameRecentlyFailed(key) {
		return ""
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return ""
	}
	eps, _, err := tc.tmdbSeasonEpisodes(tvID, season)
	if err != nil {
		episodeNameMarkFailed(key)
		log.Printf("[重命名] ✗ 取 TMDB 集名失败 tv=%d 第 %d 季: %v（{episode_name} 留空）", tvID, season, err)
		return ""
	}
	return eps[ep].Name
}

// LoadRenameTemplates 从配置加载重命名模板（yaml 优先，DB 回退）
func (h *Handler) LoadRenameTemplates() *RenameConfig {
	cfg := defaultRenameConfig()

	v := h.getSettingValue("org-rename")
	if v == "" {
		return cfg // 使用默认
	}

	var saved RenameConfig
	if err := json.Unmarshal([]byte(v), &saved); err == nil {
		mergeRenameConfig(cfg, &saved)
	}
	return cfg
}

// BuildPathWithTemplate 用模板引擎生成完整目标路径
// 返回: 文件夹路径/文件名（不含扩展名已含在文件名模板中）
func (h *Handler) BuildPathWithTemplate(media *TmdbMedia, parsed *ParsedName, originalName string) string {
	ctx := buildRenameContext(media, parsed, originalName)
	tpl := h.LoadRenameTemplates()

	var folder, file string
	switch media.MediaType {
	case "movie":
		folder = ctx.ApplyTemplate(tpl.MovieFolder)
		file = ctx.ApplyTemplate(tpl.MovieFile)
	case "tv":
		folder = ctx.ApplyTemplate(tpl.TVFolder)
		file = ctx.ApplyTemplate(tpl.TVFile)
	default:
		return ""
	}

	return folder + "/" + file
}

// sanitizePath 清理路径中的空段和连续分隔符
//
// 逐段剪首尾的 . - 空格：ApplyTemplate 的 Trim 只够到整串两端，模板里带
// 层级时（默认剧集文件夹是 "标题.年份/Season N"）中间那段缺变量就会留下
// 尾巴，建出 "钢铁侠." 这种目录
func sanitizePath(p string) string {
	parts := strings.Split(p, "/")
	var cleaned []string
	for _, part := range parts {
		part = strings.TrimSpace(part)
		part = strings.TrimSpace(strings.Trim(part, ".-"))
		if part != "" {
			cleaned = append(cleaned, part)
		}
	}
	return strings.Join(cleaned, "/")
}
