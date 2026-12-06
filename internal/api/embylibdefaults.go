package api

// ==================== P5 一期：63 项库默认配置（模板层） ====================
//
// 规格：Emby.Plugin.Link/docs/p5-workpackage-libdefaults.md（rev1，含 Link 2.0 delta）
// 来源：docs/emby-lib-defaults-design.md（rev3，38 行矩阵）+ link2 §16.2 的 fetcher 数组改写。
//
// 与建库路径（buildEmbyLibOptionsEx）的关系：同一个模板的两条出口。
// 建库 = 对 avail.DefaultLibraryOptions 从零套模板；apply-defaults = 对存量库的
// LibraryOptions 就地合并。两者共用本文件的矩阵与合并函数，保证「新建库」和
// 「批量改老库」终态一致。
//
// 铁律（四条锚定硬事实，规格 §1）：
//   F-P5-1 只操作 map[string]any（embyVirtualFoldersRaw 的原始 JSON）——
//          裁剪结构体会把其余 64 个字段清空，绝不引入
//   F-P5-2 写保存器/获取器名前用 availOptions 校验，名字不存在 FAIL 带 reason
//   F-P5-3 checkEmbyLib 不读 MetadataSavers，本端点自带 verify 回读
//   F-P5-4 VICETK Provider 未注册 → 400 零回写（在 api 层做，见 embylibdefaultsapi.go）

import (
	"sort"
	"strings"
)

// embyDefaultsTemplateVersion 模板版本。fetcher 数组按 Link 2.0 delta 改写过
// （rev3 的模板可能曾在某测试机跑过），版本号 +1 才允许重套。规格 Q 表已批准 =2
const embyDefaultsTemplateVersion = 2

// vicetkImageFetcherName 跨包契约（P5 §3.1）：必须与 T04 VicetkImageProvider.Name
// 逐字一致（真机 B1 铁证：白名单加此名后 Providers 立即出现）。T04 改名必须走
// 「本表 + embyTypeDesired + template_version+1」三处联动
const vicetkImageFetcherName = "VICETK Images"

// embyDefaultsMatrix G1/G3 顶层字段目标值（矩阵 38 行中「全部」适用的 15 键）。
// 不含 TypeOptions（G2f）与保存器组（G2s，受 Policy.SaveSavers 控制）。
// Realtime 不在此表：建库按参数（nil=不写）；批量默认不动（裁决 2）
func embyDefaultsMatrix() map[string]any {
	return map[string]any{
		"PreferredMetadataLanguage":               "zh-CN", // 清单 1：写代码 "zh-CN"，不是 "Chinese Simplified"
		"MetadataCountryCode":                     "CN",    // 清单 2
		"PreferredImageLanguage":                  "zh-CN", // 清单 3
		"EnableEmbeddedTitles":                    false,   // 清单 4
		"ExcludeFromSearch":                       false,   // 清单 6
		"MergeTopLevelFolders":                    false,   // 清单 7（真机中文电视剧是 true，会改回）
		"EnablePlexIgnore":                        false,   // 清单 8（Q-2：4.10.2 有此字段，显式写关闭）
		"ImportCollections":                       true,    // 清单 24（顶层字段，不是 boxsets 库的选项）
		"EnableAdultMetadata":                     false,   // 清单 25（真机电影库是 true，会改回）
		"DownloadImagesInAdvance":                 false,   // 清单 37（D4 裁决）
		"AutoGenerateChapters":                    true,    // 清单 38（只生成章节标记不抽帧；竞争提示见 T02 MapChapters）
		"EnableChapterImageExtraction":            false,   // 现有代码硬关（清单没要求开，保持）
		"ExtractChapterImagesDuringLibraryScan":   false,   // 同上
		"EnableMarkerDetection":                   false,   // 同上
		"EnableMarkerDetectionDuringLibraryScan":  false,   // 同上
		"EnableTrickplayImageExtraction":          false,   // Jellyfin 缩略进度图：对整片抽帧，STRM 反复取 115 直链
		"ExtractTrickplayImagesDuringLibraryScan": false,
		"EnableChapterImageExtractionOld":         nil, // 占位删除（见 applyEmbyDefaults 里的白名单过滤）
	}
}

// embyDefaultsTopKeys 受管顶层键集合（含变长处理的两键）。verify 与指纹都用它
func embyDefaultsTopKeys() map[string]bool {
	return map[string]bool{
		"PreferredMetadataLanguage": true, "MetadataCountryCode": true, "PreferredImageLanguage": true,
		"EnableEmbeddedTitles": true, "ExcludeFromSearch": true, "MergeTopLevelFolders": true,
		"EnablePlexIgnore": true, "ImportCollections": true, "EnableAdultMetadata": true,
		"DownloadImagesInAdvance": true, "AutoGenerateChapters": true,
		"AutoGenerateChapterIntervalMinutes": true,
		"EnableChapterImageExtraction":       true, "ExtractChapterImagesDuringLibraryScan": true,
		"EnableMarkerDetection": true, "EnableMarkerDetectionDuringLibraryScan": true,
		"EnableTrickplayImageExtraction": true, "ExtractTrickplayImagesDuringLibraryScan": true,
		"DisabledLocalMetadataReaders": true,                            // 清单 9/10（反向存储）
		"MetadataSavers":               true, "SaveLocalMetadata": true, // G2s
		"EnableRealtimeMonitor": true, // force_realtime 时受管；默认不动（矩阵 5）
	}
}

// embyTypeSet 影视库参与的 TypeOptions 类型（Person/BoxSet/其它不新增不修改）
var embyTypeSet = map[string]bool{"Movie": true, "Series": true, "Season": true, "Episode": true}

// embyLibScopeType collectionType → 参与（规格 §3.4：movies/tvshows/""→mixed 参与，其余跳过）
func embyLibScopeType(ctype string) string {
	c := strings.ToLower(strings.TrimSpace(ctype))
	switch c {
	case "movies", "tvshows", "":
		return c // 归一后返回（trim+lower；""→mixed 语义在本函数返回 ""，调用方按 mixed 走）
	}
	return "" // boxsets/playlists/... → 空串表示不在范围
}

// embyTypeNames 该库要写的 TypeOptions 类型集（按 collectionType 裁剪）。
// 类型集优先取 avail.TypeOptions（IsNewLibrary=true 时精确）；读不到用兜底集
func embyTypeNames(scope string, avail *embyAvailOpts) []string {
	var out []string
	if avail != nil {
		for _, t := range avail.TypeOptions {
			if embyTypeSet[t.Type] && embyTypeInScope(t.Type, scope) {
				out = append(out, t.Type)
			}
		}
	}
	if len(out) == 0 {
		// 兜底：读不到 avail（接口失败由 api 层拦），按 ScopeType 给标准集
		if scope == "movies" {
			out = []string{"Movie"}
		} else if scope == "tvshows" {
			out = []string{"Series", "Season", "Episode"}
		} else {
			out = []string{"Movie", "Series", "Season", "Episode"}
		}
	}
	sort.Strings(out)
	return out
}

// embyTypeDesired 每类型启用的 fetcher 白名单（Link 2.0 delta 后的值，规格 §3 表）。
// 返回 meta / img 两组；顺序即清单优先级（VICETK 在前 = 本地确定性来源优先）
func embyTypeDesired(typeName string) (meta, img []string) {
	switch typeName {
	case "Movie":
		return []string{vicetkNfoSaverName, "TheMovieDb"}, []string{vicetkImageFetcherName, "TheMovieDb"}
	default: // Series / Season / Episode：delta 后与 Movie 同构（U6 已解：读取器 Order=-100，NFO 放首位无副作用）
		return []string{vicetkNfoSaverName, "TheMovieDb"}, []string{vicetkImageFetcherName, "TheMovieDb"}
	}
}

// embyTypeInScope 类型是否属于该 scope（movies→Movie；tvshows→Series/Season/Episode；mixed/空→全部）
func embyTypeInScope(typeName, scope string) bool {
	switch scope {
	case "movies":
		return typeName == "Movie"
	case "tvshows":
		return typeName != "Movie"
	}
	return true
}

// embyOptName av 的 fetcher 实际注册名（忽略大小写找 want；没有返回空串）
func embyOptName(list []embyOptInfo, want string) string {
	for _, f := range list {
		if strings.EqualFold(strings.TrimSpace(f.Name), strings.TrimSpace(want)) {
			return f.Name
		}
	}
	return ""
}

// embyOrderFetchers FetcherOrder 生成：清单启用项（按清单序）++ 库原 order 剩余 ++ avail 剩余。
// 去重忽略大小写与前后空格
func embyOrderFetchers(on, curOrder []string, avail []embyOptInfo) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(list []string) {
		for _, s := range list {
			key := strings.ToLower(strings.TrimSpace(s))
			if key != "" && !seen[key] {
				seen[key] = true
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	add(on)
	add(curOrder)
	for _, f := range avail {
		add([]string{f.Name})
	}
	return out
}

// strListAny Emby JSON 的数组字段 → []string（容错各种形态）
func strListAny(v any) []string {
	out := []string{}
	switch list := v.(type) {
	case []any:
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, list...)
	}
	return out
}

// mergeEmbyTypeOptions 对存量库 TypeOptions 数组按 Type 就地合并（绝不整体替换）。
//
//	cur：库里原 TypeOptions（[]any，原始 JSON 原样进来）
//	types：本库要写的类型集（embyTypeNames 结果）
//	avail：可用 fetcher 清单（校验用）
//	saversOn：是否套 G2s（Policy.SaveSavers；只影响 fetcher 不影响 Savers——Savers 在顶层）
//
// 返回合并后的数组（[]any，每项是复制出来改过目标字段的 map，其余字段原样）、
// 变化字段名（TypeOptions.<Type>.<Field> 形态）、警告。
// 受管字段只写 avail 里真实存在的名字（F-P5-2）；不存在的记 warn 不硬写。
func mergeEmbyTypeOptions(cur []any, types []string, avail *embyAvailOpts, fetchers bool) (out []any, fields []string, warns []string) {
	typeSet := map[string]bool{}
	for _, t := range types {
		typeSet[t] = true
	}
	seen := map[string]bool{}
	for _, item := range cur {
		m, ok := item.(map[string]any)
		if !ok {
			out = append(out, item) // 非 map（理论不会）：原样保留
			continue
		}
		typ, _ := m["Type"].(string)
		if !typeSet[typ] {
			out = append(out, item) // Person / BoxSet / 其它：原样保留（保 ImageOptions）
			continue
		}
		seen[typ] = true
		nm := make(map[string]any, len(m))
		for k, v := range m {
			nm[k] = v
		}
		if fetchers {
			metaW, imgW := embyTypeDesired(typ)
			var availMeta, availImg []embyOptInfo
			if avail != nil {
				for _, t := range avail.TypeOptions {
					if t.Type == typ {
						availMeta, availImg = t.MetadataFetchers, t.ImageFetchers
						break
					}
				}
			}
			// 受管字段只写真实存在的名字（F-P5-2）；缺失的名字记 warn 不硬写
			metaOn := []string{}
			for _, want := range metaW {
				if avail == nil {
					metaOn = append(metaOn, want) // 无清单可校验：本地字面量兜底（与建库路径同口径）
					continue
				}
				if got := embyOptName(availMeta, want); got != "" {
					metaOn = append(metaOn, got)
				} else {
					warns = append(warns, "Emby 的 "+typ+" 元数据下载器清单里没有 "+want+"，已跳过该项")
				}
			}
			imgOn := []string{}
			for _, want := range imgW {
				if avail == nil {
					imgOn = append(imgOn, want)
					continue
				}
				if got := embyOptName(availImg, want); got != "" {
					imgOn = append(imgOn, got)
				} else {
					warns = append(warns, "Emby 的 "+typ+" 图像获取器清单里没有 "+want+"，已跳过该项")
				}
			}
			var curMeta, curImg, curMetaOrder, curImgOrder []string
			curMeta = strListAny(m["MetadataFetchers"])
			curImg = strListAny(m["ImageFetchers"])
			curMetaOrder = strListAny(m["MetadataFetcherOrder"])
			curImgOrder = strListAny(m["ImageFetcherOrder"])

			newMeta := embyOrderFetchers(metaOn, nil, nil)          // 启用清单（白名单序）
			newMetaOrder := embyOrderFetchers(metaOn, curMetaOrder, availMeta) // 全序 = 启用项 + 原序剩余 + avail 剩余
			newImg := embyOrderFetchers(imgOn, nil, nil)
			newImgOrder := embyOrderFetchers(imgOn, curImgOrder, availImg)

			if !strSliceEqualFold(curMeta, newMeta) {
				nm["MetadataFetchers"] = newMeta
				fields = append(fields, "TypeOptions."+typ+".MetadataFetchers")
			}
			if !strSliceEqualFold(curMetaOrder, newMetaOrder) {
				nm["MetadataFetcherOrder"] = newMetaOrder
				fields = append(fields, "TypeOptions."+typ+".MetadataFetcherOrder")
			}
			if !strSliceEqualFold(curImg, newImg) {
				nm["ImageFetchers"] = newImg
				fields = append(fields, "TypeOptions."+typ+".ImageFetchers")
			}
			if !strSliceEqualFold(curImgOrder, newImgOrder) {
				nm["ImageFetcherOrder"] = newImgOrder
				fields = append(fields, "TypeOptions."+typ+".ImageFetcherOrder")
			}
		}
		out = append(out, nm)
	}
	// 库里缺、但类型集里有的类型：新增一项（ImageOptions 取 avail 的 DefaultImageOptions）
	for _, typ := range types {
		if seen[typ] {
			continue
		}
		nm := map[string]any{"Type": typ}
		if fetchers {
			metaW, imgW := embyTypeDesired(typ)
			var availMeta, availImg []embyOptInfo
			var defImg jsonRaw
			if avail != nil {
				for _, t := range avail.TypeOptions {
					if t.Type == typ {
						availMeta, availImg = t.MetadataFetchers, t.ImageFetchers
						defImg = t.DefaultImageOptions
						break
					}
				}
			}
			metaOn := []string{}
			for _, want := range metaW {
				if avail == nil || embyOptName(availMeta, want) != "" {
					metaOn = append(metaOn, want)
				}
			}
			imgOn := []string{}
			for _, want := range imgW {
				if avail == nil || embyOptName(availImg, want) != "" {
					imgOn = append(imgOn, want)
				}
			}
			nm["MetadataFetchers"] = metaOn
			nm["MetadataFetcherOrder"] = embyOrderFetchers(metaOn, nil, availMeta)
			nm["ImageFetchers"] = imgOn
			nm["ImageFetcherOrder"] = embyOrderFetchers(imgOn, nil, availImg)
			if len(defImg) > 0 && string(defImg) != "null" {
				nm["ImageOptions"] = defImg
			}
			fields = append(fields, "TypeOptions."+typ)
		}
		out = append(out, nm)
	}
	sortTypeOptions(out)
	return out, fields, warns
}

// jsonRaw 兼容别名（embyAvailOpts 里 DefaultImageOptions 是 json.RawMessage）
type jsonRaw = []byte

// extraIn 原数组里有、新数组里没有的项（保序），拼到 order 尾部
func extraIn(cur, on []string) []string {
	seen := map[string]bool{}
	for _, s := range on {
		seen[strings.ToLower(strings.TrimSpace(s))] = true
	}
	out := []string{}
	for _, s := range cur {
		key := strings.ToLower(strings.TrimSpace(s))
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}

// strSliceEqualFold 忽略大小写与前后空格比较（与 embySaverName 同口径）
func strSliceEqualFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(strings.TrimSpace(a[i]), strings.TrimSpace(b[i])) {
			return false
		}
	}
	return true
}

// sortTypeOptions TypeOptions 数组按 Type 排序（Emby 返回顺序不稳定，稳定输出利于幂等 diff）
func sortTypeOptions(items []any) {
	sort.SliceStable(items, func(i, j int) bool {
		mi, _ := items[i].(map[string]any)
		mj, _ := items[j].(map[string]any)
		si, _ := mi["Type"].(string)
		sj, _ := mj["Type"].(string)
		return si < sj
	})
}

// embyDefaultsPolicy 一套默认配置的适用范围与开关（零值 = 最保守）
type embyDefaultsPolicy struct {
	Realtime   *bool // nil = 不写 EnableRealtimeMonitor；非 nil = 写成该值
	SaveSavers bool  // true = 套 G2s（MetadataSavers/SaveLocalMetadata）
	Fetchers   bool  // true = 套 G2f；false = 全留（回退旧行为）
}

// applyEmbyDefaults 对一个库的 LibraryOptions 就地套模板。
//
//	raw：原始 LibraryOptions（map[string]any，白名单外字段原样保留——F-P5-1）
//	scope：movies / tvshows / mixed（""）
//	scrape：本站库的刮削方式（station/off/...，只影响 warn 文案）
//	avail：可用清单（nil = 无法校验，本地字面量兜底）
//
// 返回改后的 options（浅拷贝 + 受管字段替换）、变化字段名、警告。
// 白名单外字段一个都不动（N-3 纪律）。
func applyEmbyDefaults(raw map[string]any, scope, scrape string, avail *embyAvailOpts, pol embyDefaultsPolicy) (out map[string]any, fields []string, warns []string) {
	out = make(map[string]any, len(raw)+2)
	for k, v := range raw {
		out[k] = v
	}
	setIf := func(key string, want any) {
		if cur, ok := out[key]; !ok || !anyEqual(cur, want) {
			out[key] = want
			fields = append(fields, key)
		}
	}
	// G1 顶层字段
	setIf("PreferredMetadataLanguage", "zh-CN")
	setIf("MetadataCountryCode", "CN")
	setIf("PreferredImageLanguage", "zh-CN")
	setIf("EnableEmbeddedTitles", false)
	setIf("ExcludeFromSearch", false)
	setIf("MergeTopLevelFolders", false)
	setIf("EnablePlexIgnore", false) // Q-2：显式写关闭
	setIf("ImportCollections", true)
	setIf("EnableAdultMetadata", false)
	setIf("DownloadImagesInAdvance", false)
	setIf("AutoGenerateChapters", true)
	if _, ok := out["AutoGenerateChapterIntervalMinutes"]; !ok {
		out["AutoGenerateChapterIntervalMinutes"] = 5 // 清单 38：缺失补 5
		fields = append(fields, "AutoGenerateChapterIntervalMinutes")
	}
	setIf("EnableChapterImageExtraction", false)
	setIf("ExtractChapterImagesDuringLibraryScan", false)
	setIf("EnableMarkerDetection", false)
	setIf("EnableMarkerDetectionDuringLibraryScan", false)
	// Jellyfin 独有的缩略进度图（Emby 4.10 LibraryOptions 无此二键，POST 后回读 None）：
	// 仍然写入（写 Jellyfin 兼容口径），但**不记 fields、不参与幂等判定**——
	// 否则 Emby 不落库 → 每次重跑都「有变化」→ 永远不幂等（收官窗口实测）。
	// checkEmbyLib 仍会从真库读这两个键报「开着抽帧」的问题（scrapeprovider.go 读的是
	// bool 零值，Emby 侧恒 false → 恒不报，语义一致）
	out["EnableTrickplayImageExtraction"] = false
	out["ExtractTrickplayImagesDuringLibraryScan"] = false
	// G3：Realtime（nil = 不写，批量默认不动——裁决 2）
	if pol.Realtime != nil {
		setIf("EnableRealtimeMonitor", *pol.Realtime)
	}
	// G1 清单 9/10：DisabledLocalMetadataReaders 剔除 VICETK NFO 与 Nfo（反向存储）
	curDisabled := strListAny(raw["DisabledLocalMetadataReaders"])
	newDisabled := []string{}
	changedReaders := false
	for _, r := range curDisabled {
		if strings.EqualFold(strings.TrimSpace(r), vicetkNfoSaverName) || strings.EqualFold(strings.TrimSpace(r), "Nfo") {
			changedReaders = true
			continue
		}
		newDisabled = append(newDisabled, r)
	}
	if changedReaders {
		out["DisabledLocalMetadataReaders"] = newDisabled
		fields = append(fields, "DisabledLocalMetadataReaders")
	} else if curDisabled == nil {
		out["DisabledLocalMetadataReaders"] = []string{}
	}
	// G2s：保存器组
	if pol.SaveSavers {
		var saverName string
		if avail != nil {
			saverName = embySaverName(avail.MetadataSavers, vicetkNfoSaverName)
		} else {
			saverName = vicetkNfoSaverName // 无清单可校验：本地字面量兜底
		}
		if saverName != "" {
			curSavers := strListAny(raw["MetadataSavers"])
			if !strSliceEqualFold(curSavers, []string{saverName}) {
				out["MetadataSavers"] = []string{saverName}
				fields = append(fields, "MetadataSavers")
			}
			if cur, ok := raw["SaveLocalMetadata"].(bool); !ok || !cur {
				out["SaveLocalMetadata"] = true
				fields = append(fields, "SaveLocalMetadata")
			}
		} else {
			warns = append(warns, "Emby 里没找到 "+vicetkNfoSaverName+" 保存器，这个库没开元数据保存器")
		}
	}
	// G2f：TypeOptions fetcher 组
	if pol.Fetchers {
		types := embyTypeNames(scope, avail)
		curTO, _ := raw["TypeOptions"].([]any)
		toOut, fields2, warns2 := mergeEmbyTypeOptions(curTO, types, avail, true)
		fields = append(fields, fields2...)
		warns = append(warns, warns2...)
		out["TypeOptions"] = toOut
	}
	// 清单 16/19/22 的 Image Capture warn（M 组里没有此项，落到 I 组处理——去重后每库一条）
	if scope == "tvshows" || scope == "mixed" || scope == "movies" {
		// 规格 §3：Image Capture 在 M 组里按白名单静默跳过（M 里本来就没有）；
		// Series/Season 两侧都没有 → 每库一条去重 warn
		warns = append(warns, "Emby 的剧集/播出季没有 Image Capture 图像获取器，已跳过")
	}
	return out, dedupeStrings(fields), dedupeStrings(warns)
}

// anyEqual 数值/字符串/布尔的浅比较（JSON 解出的 float64 与字面量 int 比较）
func anyEqual(cur, want any) bool {
	switch w := want.(type) {
	case bool:
		cb, ok := cur.(bool)
		return ok && cb == w
	case string:
		cs, ok := cur.(string)
		return ok && cs == w
	case int:
		switch cf := cur.(type) {
		case float64:
			return cf == float64(w)
		case int:
			return cf == w
		}
		return false
	}
	return false
}

// appliedFingerprint 只取受管字段的指纹（写进 state，二期 tick 读同一份）。
// 不存整份 LibraryOptions：防 state 随 Emby 版本膨胀、防用户改动被误判成「我们写的」
func appliedFingerprint(opts map[string]any) map[string]any {
	fp := map[string]any{}
	for k := range embyDefaultsTopKeys() {
		if v, ok := opts[k]; ok {
			fp[k] = normalizeFingerprintValue(v)
		}
	}
	if tos, ok := opts["TypeOptions"].([]any); ok {
		var fpTypes []any
		for _, item := range tos {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["Type"].(string)
			if !embyTypeSet[typ] {
				continue
			}
			fpTypes = append(fpTypes, map[string]any{
				"Type":                 typ,
				"MetadataFetchers":     normalizeFingerprintValue(m["MetadataFetchers"]),
				"MetadataFetcherOrder": normalizeFingerprintValue(m["MetadataFetcherOrder"]),
				"ImageFetchers":        normalizeFingerprintValue(m["ImageFetchers"]),
				"ImageFetcherOrder":    normalizeFingerprintValue(m["ImageFetcherOrder"]),
			})
		}
		if fpTypes != nil {
			sort.SliceStable(fpTypes, func(i, j int) bool {
				mi, _ := fpTypes[i].(map[string]any)
				mj, _ := fpTypes[j].(map[string]any)
				si, _ := mi["Type"].(string)
				sj, _ := mj["Type"].(string)
				return si < sj
			})
			fp["TypeOptions"] = fpTypes
		}
	}
	return fp
}

// normalizeFingerprintValue 数组统一成 []string（JSON 进来是 []any，指纹要稳定）
func normalizeFingerprintValue(v any) any {
	switch val := v.(type) {
	case []any:
		out := []string{}
		for _, item := range val {
			if s, ok := item.(string); ok {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		out := []string{}
		for _, s := range val {
			out = append(out, strings.TrimSpace(s))
		}
		return out
	}
	return v
}
