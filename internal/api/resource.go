package api

// ==================== 资源信息结构化解析（CMS 同款变量体系） ====================
//
// 从原始文件名中提取结构化资源信息，支持以下变量（与 CMS 对齐）：
//   {resource_pix}      分辨率    2160p / 1080p / 720p
//   {resource_version}  资源版本  IMAX / HQ / 3D / CC / DC / Extended
//   {resource_source}   来源平台  NF / DSNP / AMZN / MAX / BGLOBAL / UHD
//   {resource_type}     资源质量  BluRay / WEB-DL / HDTV / REMUX
//   {resource_effect}   特效      DV.HDR / DV / HDR10+ / HDR / SDR
//   {video_encode}      视频编码  H265.10bit / x264 / HEVC / REMUX
//   {audio_encode}      音频编码  TrueHD.7.1 / AAC2.0 / DTS-HD.MA.5.1
//   {resource_team}     发布组    TnT / FRDS / LNT / CHDWEB
//   {fps}               帧率      60FPS / 23.976FPS
//   {disc_num}          盘号      Disc1 / D2

import (
	"115-station/internal/model"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ResourceInfo 从文件名中提取的结构化资源信息
type ResourceInfo struct {
	Pix         string // 分辨率
	Version     string // 资源版本（IMAX/HQ/3D/CC/DC/Extended/Unrated/Remastered）
	Source      string // 来源平台（NF/DSNP/AMZN/MAX/HULU/BGLOBAL/UHD等）
	Type        string // 资源质量（BluRay/WEB-DL/HDTV/REMUX）
	Effect      string // 特效（DV.HDR/DV/HDR10+/HDR/SDR）
	VideoEncode string // 视频编码（H265.10bit/x264/HEVC）
	AudioEncode string // 音频编码（TrueHD.7.1/AAC2.0/DTS-HD.MA.5.1）
	Team        string // 发布组（最后一个-后面的部分）
	FPS         string // 帧率（60FPS/23.976FPS）
	DiscNum     string // 盘号（Disc1/D1）
}

var (
	rePix     = regexp.MustCompile(`(?i)\b(4320p|2160p|1440p|1080[pi]|720p|576p|480p|4k|8k)\b`)
	reVersion = regexp.MustCompile(`(?i)\b(IMAX|HQ|3D|CC|DC|EXTENDED|EXT|UNRATED|REMASTERED|THEATRICAL|DIRECTOR.?S.?CUT|COMPLETE|HYBRID|ITUNES)\b`)
	reSource  = regexp.MustCompile(`(?i)\b(NF|NETFLIX|DSNP|DISNEY|AMZN|AMAZON|ATVP|APPLE.?TV|MAX|HBO|HULU|PMTP|PARAMOUNT|PCOK|PEACOCK|BGLOBAL|B.?GLOBAL|CR|CRUNCHYROLL|IQ|IQIYI|YOUKU|TENCENT|MGTV|BILI|UHD|WEB)\b`)
	reType    = regexp.MustCompile(`(?i)\b(BLURAY|BLU.?RAY|BLU.?R|WEB.?DL|WEB.?RIP|HDTV|DVDRIP|DVDSCR|CAM|TS|TC|R5|REMUX|PROPER|REPACK)\b`)
	reEffect  = regexp.MustCompile(`(?i)\b(DV|DOLBY.?VISION|DOVI|HDR10\+?|HDR\+?|HDR|SDR|HLG|SL.?HDR|DOLBY)(?:[.\s_+-]|$)`)
	// VC-1 / MPEG-2 是老蓝光 REMUX 的常见编码，漏了的话改名后整段编码消失（2026-09-28 史酷比）
	reVideo = regexp.MustCompile(`(?i)\b(H\.?26[45]|X26[45]|HEVC|AVC|XVID|DIVX|AV1|VP9|VC-?1|MPEG-?2)\b`)
	reBit   = regexp.MustCompile(`(?i)\b(10bit|8bit|12bit)\b`)
	reAudio = regexp.MustCompile(`(?i)\b(AAC[\d.]*|AC3|EAC3|DD[P+]?[\d.]*|DD[\d.]*|DTS.?HD.?MA[\d.]*|DTS.?HD[\d.]*|DTS.?X[\d.]*|DTS[\d.]*|TRUEHD[\d.]*|ATMOS|FLAC|PCM|LPCM|LPCM[\d.]*|[\d]\.[\d])\b`)
	// 帧率只认两三位整数带可选小数：[\d.]+ 会把前面的声道一起吃进来（「TrueHD.7.1.24FPS」读成 7.1.24FPS）
	reFPS  = regexp.MustCompile(`(?i)\b(\d{2,3}(?:\.\d{1,3})?)\s*FPS\b`)
	reDisc = regexp.MustCompile(`(?i)\b(DISC[\d]+|D[\d])\b`)
	reTeam = regexp.MustCompile(`-([A-Za-z0-9@]+)$`)
)

var (
	// reTechBlob 技术信息块：字母数字连成一片的长段，如 "DVD960x720AVCAAC"。
	// 只在这种段里补分隔符，片名里的英文单词不会长这样
	reTechBlob = regexp.MustCompile(`[A-Za-z0-9]{6,}`)
	// reGluedToken 粘连写法里的画质/编码 token（上面那些规则的无边界版）
	reGluedToken = regexp.MustCompile(`(?i)(H26[45]|X26[45]|HEVC|AVC|XVID|DIVX|VP9|AAC|EAC3|AC3|TRUEHD|DTS|FLAC|2160P|1080[PI]|720P|576P|480P|BLURAY|WEBDL|WEBRIP|HDTV|DVDRIP|REMUX|10BIT|8BIT)`)
)

// unglueTechTokens 把粘在一起的资源 token 用点隔开，让下面那些 \b 边界重新成立。
//
// 115 离线下载落地的文件名会把空格吃掉：ed2k 链接里的
// "Yu-Gi-Oh! Duel Monsters - S01E153 (DVD 960x720 AVC AAC).mkv"
// 落到网盘上是 "...(DVD960x720AVCAAC).mkv" —— AVC 后面紧跟 A、AAC 前面紧跟 C，
// 两边都没有词边界，整段编码信息一个都解析不出来，改出来的名字就比同一部剧
// 其他集少了 ".H264.AAC"（2026-09-22 游戏王 S01E153 实例）。
//
// 只处理「同时含数字和大写字母、长度 ≥6」的连续段：技术块才长这样，
// 《Isaac》《Peacock》这类片名不含数字，不会被误拆出 AAC / CR
func unglueTechTokens(name string) string {
	return reTechBlob.ReplaceAllStringFunc(name, func(run string) string {
		hasDigit, hasUpper := false, false
		for _, r := range run {
			switch {
			case r >= '0' && r <= '9':
				hasDigit = true
			case r >= 'A' && r <= 'Z':
				hasUpper = true
			}
		}
		if !hasDigit || !hasUpper {
			return run
		}
		return reGluedToken.ReplaceAllString(run, ".$1.")
	})
}

// ParseResourceInfo 从文件名解析完整的资源信息
func ParseResourceInfo(filename string) ResourceInfo {
	var ri ResourceInfo
	upper := strings.ToUpper(filename)
	// 粘连的技术块先补回分隔符再匹配；发布组仍按原文件名取
	// （reTeam 认的是「最后一个 - 之后」，补出来的点会把它带偏）
	scan := unglueTechTokens(filename)

	// 分辨率
	if m := rePix.FindStringSubmatch(scan); m != nil {
		ri.Pix = normalizePix(m[1])
	}

	// 资源版本（可能有多个，取全部）
	var versions []string
	for _, m := range reVersion.FindAllStringSubmatch(scan, -1) {
		v := strings.ToUpper(m[1])
		v = strings.ReplaceAll(v, " ", "")
		if !containsStr(versions, v) {
			versions = append(versions, v)
		}
	}
	ri.Version = strings.Join(versions, ".")

	// 来源平台
	if m := reSource.FindStringSubmatch(scan); m != nil {
		ri.Source = normalizeSource(m[1])
	}

	// 资源质量
	if m := reType.FindStringSubmatch(scan); m != nil {
		ri.Type = normalizeType(m[1])
	}
	// Source/Type 去重：WEB-DL 会被 source 的 WEB 前缀抢先命中，造成
	// ".WEB.WEB-DL" 重复——Type 已包含 Source 时丢弃 Source
	if ri.Source != "" && ri.Type != "" && strings.Contains(strings.ToUpper(ri.Type), strings.ToUpper(ri.Source)) {
		ri.Source = ""
	}

	// 特效（可能组合：DV.HDR）
	var effects []string
	for _, m := range reEffect.FindAllStringSubmatch(scan, -1) {
		e := strings.ToUpper(m[1])
		e = strings.ReplaceAll(strings.ReplaceAll(e, "DOLBY VISION", "DV"), "DOLBY", "DV")
		e = strings.ReplaceAll(e, " ", "")
		if e == "HDR" || e == "DV" || e == "SDR" || e == "HLG" || strings.HasPrefix(e, "HDR") || strings.HasPrefix(e, "DV") {
			if !containsStr(effects, e) {
				effects = append(effects, e)
			}
		}
	}
	ri.Effect = strings.Join(effects, ".")

	// 视频编码（含位深）
	videoParts := []string{}
	if m := reVideo.FindStringSubmatch(scan); m != nil {
		videoParts = append(videoParts, normalizeVideoEncode(m[1]))
	}
	if m := reBit.FindStringSubmatch(scan); m != nil {
		videoParts = append(videoParts, m[1])
	}
	if strings.Contains(upper, "REMUX") {
		videoParts = append(videoParts, "REMUX")
	}
	ri.VideoEncode = strings.Join(videoParts, ".")

	// 音频编码（可能组合：TrueHD.7.1 Atmos）
	audioParts := []string{}
	for _, m := range reAudio.FindAllStringSubmatch(scan, -1) {
		// [\d.]* 贪婪会把后续分隔符一并吃进（如 "DDP.7.1."），先去掉尾部
		// 分隔符再归一化，否则 "7.1." 的声道判定失败被丢弃
		a := normalizeAudioEncode(strings.TrimRight(m[1], "."))
		if a != "" && !containsStr(audioParts, a) {
			audioParts = append(audioParts, a)
		}
	}
	if strings.Contains(upper, "ATMOS") {
		has := false
		for _, a := range audioParts {
			if strings.EqualFold(a, "ATMOS") {
				has = true
				break
			}
		}
		if !has {
			audioParts = append(audioParts, "ATMOS")
		}
	}
	ri.AudioEncode = strings.Join(audioParts, ".")

	// 发布组：先查用户配置的名单（能认出 [WiKi]、.FRDS. 这类不在末尾的写法），
	// 名单没命中再退回「最后一个 - 后面的部分」这条通用启发式
	base := filename
	if idx := strings.LastIndex(base, "."); idx > 0 {
		base = base[:idx] // 去扩展名
	}
	if team := matchCustomTeam(base); team != "" {
		ri.Team = team
	} else if m := reTeam.FindStringSubmatch(base); m != nil {
		team := m[1]
		// 排除误匹配（纯数字或太短）
		if len(team) >= 2 && !isAllDigits(team) {
			ri.Team = team
		}
	}

	// 帧率
	if m := reFPS.FindStringSubmatch(scan); m != nil {
		ri.FPS = m[1] + "FPS"
	}

	// 盘号
	if m := reDisc.FindStringSubmatch(scan); m != nil {
		ri.DiscNum = m[1]
	}

	return ri
}

// QualityString 生成完整的画质串（用于重命名）
// 格式：2160p.IMAX.BluRay.DV.HDR.H265.10bit.TrueHD.7.1.Atmos-TnT
func (ri ResourceInfo) QualityString() string {
	var parts []string
	if ri.Pix != "" {
		parts = append(parts, ri.Pix)
	}
	if ri.Version != "" {
		parts = append(parts, ri.Version)
	}
	if ri.Source != "" && ri.Source != "WEB" {
		parts = append(parts, ri.Source)
	}
	if ri.Type != "" {
		parts = append(parts, ri.Type)
	}
	if ri.Effect != "" {
		parts = append(parts, ri.Effect)
	}
	if ri.VideoEncode != "" {
		parts = append(parts, ri.VideoEncode)
	}
	if ri.AudioEncode != "" {
		parts = append(parts, ri.AudioEncode)
	}
	return strings.Join(parts, ".")
}

// FullString 含发布组的完整串
func (ri ResourceInfo) FullString() string {
	q := ri.QualityString()
	if ri.Team != "" {
		if q != "" {
			q += "-" + ri.Team
		} else {
			q = ri.Team
		}
	}
	return q
}

// --- 辅助归一化 ---

func normalizePix(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, "i", "p") // 1080i → 1080p
	if s == "4k" {
		return "2160p"
	}
	if s == "8k" {
		return "4320p"
	}
	return s
}

func normalizeSource(s string) string {
	upper := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), " ", ""))
	switch upper {
	case "NETFLIX":
		return "NF"
	case "DISNEY":
		return "DSNP"
	case "AMAZON":
		return "AMZN"
	case "APPLETV", "APPLE.TV":
		return "ATVP"
	case "HBO":
		return "MAX"
	case "PARAMOUNT":
		return "PMTP"
	case "PEACOCK":
		return "PCOK"
	case "BGLOBAL", "B.GLOBAL":
		return "BGLOBAL"
	case "CRUNCHYROLL":
		return "CR"
	case "IQIYI":
		return "IQ"
	case "TENCENT":
		return "TX"
	case "BILI", "BILIBILI":
		return "BILI"
	default:
		return upper
	}
}

func normalizeType(s string) string {
	upper := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(s, "-", ""), "_", ""))
	switch upper {
	case "BLURAY", "BLU", "BLU-RAY", "BLUR":
		return "BluRay"
	case "WEB-DL", "WEBDL":
		return "WEB-DL"
	case "WEBRIP", "WEB-RIP":
		return "WEBRip"
	case "DVDRIP", "DVD":
		return "DVDRip"
	default:
		return strings.Title(strings.ToLower(s))
	}
}

func normalizeVideoEncode(s string) string {
	upper := strings.ToUpper(strings.ReplaceAll(s, ".", ""))
	switch {
	case strings.Contains(upper, "H264"):
		return "H264"
	case strings.Contains(upper, "H265"):
		return "H265"
	case strings.Contains(upper, "X264"):
		return "x264"
	case strings.Contains(upper, "X265"):
		return "x265"
	case strings.Contains(upper, "HEVC"):
		return "H265"
	case strings.Contains(upper, "AVC"):
		return "H264"
	case strings.Contains(upper, "AV1"):
		return "AV1"
	case strings.Contains(upper, "VP9"):
		return "VP9"
	case strings.Contains(upper, "VC1"), strings.Contains(upper, "VC-1"):
		return "VC1"
	case strings.Contains(upper, "MPEG2"), strings.Contains(upper, "MPEG-2"):
		return "MPEG2"
	case strings.Contains(upper, "XVID"):
		return "XviD"
	default:
		return strings.Title(strings.ToLower(s))
	}
}

func normalizeAudioEncode(s string) string {
	upper := strings.ToUpper(s)
	switch {
	case strings.HasPrefix(upper, "TRUEHD"):
		return "TrueHD" + extractNumSuffix(s, "TrueHD")
	// DTS 家族的分隔符五花八门（DTS-HD.MA.7.1 / DTS-HD-MA / DTSHDMA / DTS.X）。
	// 此前只认 DTS-HD-MA 与 DTS-X 两种：最常见的 DTS-HD.MA.7.1 被改名成「DTS-HD」，MA 与声道一起丢了
	case reDTSMA.MatchString(upper):
		return "DTS-HD.MA" + channelSuffix(reDTSMA.ReplaceAllString(upper, ""))
	case reDTSHD.MatchString(upper):
		return "DTS-HD" + channelSuffix(reDTSHD.ReplaceAllString(upper, ""))
	case reDTSX.MatchString(upper):
		return "DTS.X"
	case strings.HasPrefix(upper, "DTS"):
		return "DTS" + extractNumSuffix(s, "DTS")
	case strings.HasPrefix(upper, "DDP"):
		return "DDP" + extractNumSuffix(s, "DDP")
	case strings.HasPrefix(upper, "DD+"):
		return "DD+" + extractNumSuffix(s, "DD+")
	case strings.HasPrefix(upper, "DD"):
		return "DD" + extractNumSuffix(s, "DD")
	case strings.HasPrefix(upper, "EAC3"):
		return "DDP" + extractNumSuffix(s, "EAC3")
	case strings.HasPrefix(upper, "AAC"):
		return "AAC" + extractNumSuffix(s, "AAC")
	case strings.HasPrefix(upper, "AC3"):
		return "DD" + extractNumSuffix(s, "AC3")
	case upper == "ATMOS":
		return "ATMOS"
	case upper == "FLAC":
		return "FLAC"
	case upper == "PCM" || upper == "LPCM":
		return "LPCM"
	default:
		if isAudioChannel(s) {
			return s // 5.1 / 7.1 / 2.0 等通道数
		}
		return ""
	}
}

// extractNumSuffix 提取编码名后面的数字后缀（如 TrueHD.7.1 → .7.1）
func extractNumSuffix(s, prefix string) string {
	return channelSuffix(strings.TrimPrefix(strings.ToUpper(s), strings.ToUpper(prefix)))
}

// channelSuffix 编码名之后剩下的部分以声道数开头（.7.1 / 7.1）时返回「.7.1」。
// 只取开头那一段：reAudio 的 [\d.]* 会把紧跟着的帧率一起吞进来（DTS.5.1.23.976FPS）
func channelSuffix(rest string) string {
	rest = strings.TrimLeft(rest, ".-_ ")
	if m := reLeadChannel.FindStringSubmatch(rest); m != nil {
		return "." + m[1]
	}
	return ""
}

var reLeadChannel = regexp.MustCompile(`^(\d\.\d)(?:\.|$)`)

var (
	reDTSMA = regexp.MustCompile(`^DTS[-. _]?HD[-. _]?MA`)
	reDTSHD = regexp.MustCompile(`^DTS[-. _]?HD`)
	reDTSX  = regexp.MustCompile(`^DTS[-. _:]?X`)
)

// isAudioChannel 判断是否为声道数（如 5.1、7.1、2.0）
func isAudioChannel(s string) bool {
	return regexp.MustCompile(`^\d\.\d$`).MatchString(s)
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ==================== 自定义发布组名单（「识别规则」页配置） ====================
//
// reTeam 只认「文件名末尾 -GROUP」这一种写法，[WiKi]、.FRDS. 这类位置的发布组取不到，
// 洗版里按 resource_team 匹配的规则就会落空。名单补的正是这一块：
// 名单里的词只要在文件名里作为完整片段出现就算命中。

var (
	customTeams   []string
	customTeamsAt time.Time
	customTeamMu  sync.RWMutex
)

// ParseResourceInfo 每个文件名都会走一遍，不能每次都去读一次配置；
// 缓存 30 秒——改完名单最迟半分钟生效，整理一轮里则是零额外读取
const customTeamsTTL = 30 * time.Second

func releaseGroups() []string {
	customTeamMu.RLock()
	if time.Since(customTeamsAt) < customTeamsTTL {
		defer customTeamMu.RUnlock()
		return customTeams
	}
	customTeamMu.RUnlock()

	customTeamMu.Lock()
	defer customTeamMu.Unlock()
	if time.Since(customTeamsAt) < customTeamsTTL {
		return customTeams // 等锁期间别人已经刷过了
	}
	customTeams = append(loadRecognizeConfig().ReleaseGroups, learnedReleaseGroups(model.DB)...)
	customTeamsAt = time.Now()
	return customTeams
}

// matchCustomTeam 在（去掉扩展名的）文件名里找名单中的发布组。
// 必须是完整片段：否则 "CR" 这种两字母组名会把 "CRUNCHYROLL" 里的前两个字母认成发布组。
// 多条命中取位置最靠后的那条——发布组通常在名字末尾。
func matchCustomTeam(base string) string {
	lower := strings.ToLower(base)
	best, bestIdx := "", -1
	for _, g := range releaseGroups() {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if idx := indexToken(lower, strings.ToLower(g)); idx > bestIdx {
			best, bestIdx = g, idx
		}
	}
	return best
}

// indexToken 找 word 在 s 中作为完整片段出现的位置，没有则 -1
func indexToken(s, word string) int {
	for i := 0; i+len(word) <= len(s); {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return -1
		}
		at := i + j
		if isTeamBoundary(s, at-1) && isTeamBoundary(s, at+len(word)) {
			return at
		}
		i = at + 1
	}
	return -1
}

// isTeamBoundary 字母数字之外的一切都算边界（含字符串首尾与中文等多字节内容）
func isTeamBoundary(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return true
	}
	c := s[i]
	return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}
