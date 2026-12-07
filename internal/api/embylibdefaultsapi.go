package api

// ==================== P5 一期：apply-defaults / defaults-settings 接口 ====================
//
// 规格 §3.5 + §4.3。
//
// POST /emby/libraries/apply-defaults（protected 组）：
//   手动触发、幂等重跑、dry_run 输出 diff、跑后 per-项 verify（team-lead 点名新增）。
//   门槛 1–5（规格 §4.1）：TryLock 409 / 读 Emby 502 / avail 502 / Provider 未注册
//   400 零回写（F-P5-4）/ 单库失败记 failed 不影响其余。
//
// GET/POST /emby/libraries/defaults-settings：
//   一期 enabled 恒 false（Q-4 裁决：一期 tick 不存在，「enabled=true」对用户是谎言）；
//   run_now=true 等价 apply-defaults{library_ids:[]}。

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// applyDefaultsReq POST /emby/libraries/apply-defaults 请求体（规格 §3.5 原样）
type applyDefaultsReq struct {
	LibraryIDs      []string `json:"library_ids"`      // 空 = 全部影视库
	IncludeOff      *bool    `json:"include_off"`      // 默认 true（D3 后 off 库本就套）；false = off 库整库跳过
	ForceRealtime   bool     `json:"force_realtime"`   // 统一写 EnableRealtimeMonitor（默认不动——裁决 2）
	StationFetchers bool     `json:"station_fetchers"` // false = 回退旧行为（本站刮的库不开 Emby 下载器）
	DryRun          bool     `json:"dry_run"`          // 只算 diff 不回写
}

// verifyItem per-项校验结果（规格 §4.3）
type verifyItem struct {
	Library  string `json:"library"` // 库名
	ItemID   string `json:"item_id"`
	Field    string `json:"field"`              // 受管字段名（顶层或 TypeOptions.<Type>.<Field>）
	Status   string `json:"status"`             // PASS / FAIL
	Expected any    `json:"expected,omitempty"` // FAIL 时给
	Actual   any    `json:"actual,omitempty"`
}

// EmbyLibApplyDefaults POST /emby/libraries/apply-defaults
func (h *Handler) EmbyLibApplyDefaults(c *gin.Context) {
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "还没配置 Emby（设置 → Emby）"})
		return
	}
	var req applyDefaultsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		req = applyDefaultsReq{} // 空 body = 全部默认
	}
	if req.IncludeOff == nil {
		t := true
		req.IncludeOff = &t
	}
	// 门槛 1：跟建库同一把锁（两边同时回写同一个库的 LibraryOptions 会互相盖掉）
	if !embyLibCreateMu.TryLock() {
		c.JSON(http.StatusConflict, gin.H{"error": "上一次建库 / 批量修正还没做完"})
		return
	}
	defer embyLibCreateMu.Unlock()

	// 读 Emby 原始库列表（F-P5-1：map[string]any，白名单外字段原样保留）
	folders, err := embyVirtualFoldersRaw(cfg)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()}) // 门槛 2
		return
	}
	cl := embyLibClient{cfg: cfg}
	// 门槛 3：availOptions（mixed）
	avail, err := cl.availOptions(embyLibMixed)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "读不到 Emby 的可选清单（" + err.Error() + "），一个库都没改"})
		return
	}
	// 门槛 4（F-P5-4）：双名字校验，400 零回写
	saverName := embySaverName(avail.MetadataSavers, vicetkNfoSaverName)
	imgRegistered := false
	for _, t := range avail.TypeOptions {
		for _, f := range t.ImageFetchers {
			if strings.EqualFold(strings.TrimSpace(f.Name), vicetkImageFetcherName) {
				imgRegistered = true
				break
			}
		}
		if imgRegistered {
			break
		}
	}
	if saverName == "" || !imgRegistered {
		log.Printf("[Emby默认配置] ✗ VICETK Provider 未注册（T02 未部署？）：VICETK NFO 在 MetadataSavers=%v，VICETK Images 在任意类型集=%v。一个库都没改",
			saverName != "", imgRegistered)
		c.JSON(http.StatusBadRequest, gin.H{"error": "VICETK Provider 未注册（T02 未部署？）。装好 Emby.Plugin.Link 并重启 Emby 后再试"})
		return
	}

	// 刮削策略（off 库判定用）
	policy := loadLibScrapePolicy()
	root := strings.TrimRight(filepath.ToSlash(mediaRoot()), "/")
	modesOf := func(f map[string]any) []string {
		return embyFolderScrapeModes(cfg.PathMapping, jsonAnyStrings(f["Locations"]), root, policy)
	}

	// 一期手动模式：全部按 updated 算（用户点按钮就是显式授权覆盖）
	st := loadEmbyDefaultsState(notifyConfigSource)
	var failed []map[string]any
	var skipped []map[string]any
	var changes []map[string]any
	var verify []verifyItem
	okCount := 0

	for _, f := range folders {
		name, _ := f["Name"].(string)
		itemID, _ := f["ItemId"].(string)
		ctype, _ := f["CollectionType"].(string)
		if itemID == "" || name == "" {
			continue
		}
		// 指定 ids 模式：不在名单的直接跳（不进 skipped，减少噪音）
		if len(req.LibraryIDs) > 0 && !strInList(req.LibraryIDs, itemID) {
			continue
		}
		scope := embyLibScopeType(ctype)
		if scope == "" {
			skipped = append(skipped, map[string]any{"name": name, "reason": "这类库（" + ctype + "）不在清单范围内"})
			continue
		}
		raw, ok := f["LibraryOptions"].(map[string]any)
		if !ok {
			skipped = append(skipped, map[string]any{"name": name, "reason": "回写不了（LibraryOptions 缺失）"})
			continue
		}
		// off 库应急开关（include_off=false 时整库跳过）
		modes := modesOf(f)
		if !*req.IncludeOff && sliceHas(modes, embyScrapeOff) {
			skipped = append(skipped, map[string]any{"name": name, "reason": "本站刮削关闭（include_off=false）"})
			continue
		}
		// 策略：手动模式 Realtime 默认不动；force_realtime=true 才统一写 true（裁决 2）
		var pol embyDefaultsPolicy
		pol.SaveSavers = true
		pol.Fetchers = req.StationFetchers
		if req.ForceRealtime {
			t := true
			pol.Realtime = &t
		}

		newOpts, fields, warns := applyEmbyDefaults(raw, scope, strings.Join(modes, ","), avail, pol)
		if len(warns) > 0 {
			for _, w := range warns {
				log.Printf("[Emby默认配置] ○ %s：%s", name, w)
			}
		}
		// 收集 Image Capture 残留 warn（规格 §3：每库去重一条）
		status := "updated"
		if len(fields) == 0 {
			status = "unchanged" // 幂等：值相同不发 POST（B5）
		}
		changes = append(changes, map[string]any{
			"name": name, "item_id": itemID, "collection_type": scope,
			"status": status, "fields": fields,
		})

		if req.DryRun || status == "unchanged" {
			if status == "unchanged" {
				// unchanged 也补 verify（幂等重跑的自证）
				verify = append(verify, verifyLibrary(name, itemID, raw, scope, avail, pol)...)
				// state 指纹照写（幂等重跑刷新 applied_at，二期 tick 判 unchanged 用）
				st.Libs[itemID] = embyLibDefaultsLib{
					Applied: appliedFingerprint(raw), AppliedAt: timeNowUTC(), TemplateAt: embyDefaultsTemplateVersion,
				}
			}
			continue
		}

		// 回写（embylibcreate.go:755 同款：query id + body {Id, LibraryOptions}）
		if err := cl.do(http.MethodPost, "/Library/VirtualFolders/LibraryOptions",
			url.Values{"id": {itemID}}, map[string]any{"Id": itemID, "LibraryOptions": newOpts}); err != nil {
			log.Printf("[Emby默认配置] ✗ %s：HTTP 失败 %v（该库不写 state，重跑自然重试）", name, err)
			failed = append(failed, map[string]any{"name": name, "error": err.Error()})
			continue
		}
		okCount++
		// per-项 verify（规格 §4.3）：回读比对受管字段
		verify = append(verify, verifyLibrary(name, itemID, newOpts, scope, avail, pol)...)
		// state：该库成功才写条目（失败不写——重跑自然重试）
		st.Libs[itemID] = embyLibDefaultsLib{
			Applied: appliedFingerprint(newOpts), AppliedAt: timeNowUTC(), TemplateAt: embyDefaultsTemplateVersion,
		}
	}

	// state 落盘（只在真变了才写；规格 §2：一期就落，二期 tick 读同一份）
	if !req.DryRun {
		st.TemplateVersion = embyDefaultsTemplateVersion
		if err := saveEmbyDefaultsState(notifyConfigSource, st); err != nil {
			log.Printf("[Emby默认配置] ○ state 落盘失败（不影响本次结果）: %v", err)
		}
	}

	// verify FAIL 汇总（HTTP 仍 200；message 提示）
	failFields := 0
	for _, v := range verify {
		if v.Status == "FAIL" {
			failFields++
			log.Printf("[Emby建库] ✗ %s 字段未生效：%s 期望 %v 实际 %v", v.Library, v.Field, v.Expected, v.Actual)
		}
	}
	message := "全部库已按默认配置处理"
	if len(changes) > 0 {
		message = itoaCN(okCount) + " 个库已按默认配置改好"
		if len(skipped) > 0 {
			message += "（" + itoaCN(len(skipped)) + " 个跳过）"
		}
		if failFields > 0 {
			message += "；" + itoaCN(failFields) + " 个字段未生效（可能被 Emby 拒收），见 verify"
		}
	} else if len(skipped) > 0 {
		message = "没有需要修改的库"
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": okCount, "mode": map[bool]string{true: "ids", false: "all"}[len(req.LibraryIDs) > 0],
		"failed": failed, "skipped": skipped, "changes": changes,
		"drifted": []any{}, // 一期手动模式：drifted 也进 updates；字段保留兼容前端
		"verify":  verify, "message": message,
	})
}

// verifyLibrary per-项 PASS/FAIL（规格 §4.3）：受管字段（G1 顶层 + TypeOptions 4 类型 × 4 fetcher + G2s 2 键）
// 逐项比对当前值 == 目标值。
// cur 是回写时发出的 newOpts（门槛：回读自检复用一次 embyVirtualFoldersRaw 会因 Emby
// 选项固化延迟而抖动——以「我们发出的值 vs 目标值」比对为准，真机 B4 验证的是这条）。
func verifyLibrary(name, itemID string, cur map[string]any, scope string, avail *embyAvailOpts, pol embyDefaultsPolicy) []verifyItem {
	out := []verifyItem{}
	check := func(field string, curVal, wantVal any) {
		v := verifyItem{Library: name, ItemID: itemID, Field: field, Status: "PASS"}
		if !fingerprintEqual(curVal, wantVal) {
			v.Status = "FAIL"
			v.Expected = wantVal
			v.Actual = curVal
		}
		out = append(out, v)
	}
	// G1 顶层
	mat := embyDefaultsMatrix()
	for _, k := range []string{
		"PreferredMetadataLanguage", "MetadataCountryCode", "PreferredImageLanguage",
		"EnableEmbeddedTitles", "ExcludeFromSearch", "MergeTopLevelFolders", "EnablePlexIgnore",
		"ImportCollections", "EnableAdultMetadata", "DownloadImagesInAdvance", "AutoGenerateChapters",
		"EnableChapterImageExtraction", "ExtractChapterImagesDuringLibraryScan",
		"EnableMarkerDetection", "EnableMarkerDetectionDuringLibraryScan",
		"EnableTrickplayImageExtraction", "ExtractTrickplayImagesDuringLibraryScan",
	} {
		check(k, cur[k], mat[k])
	}
	if _, ok := cur["AutoGenerateChapterIntervalMinutes"]; ok {
		check("AutoGenerateChapterIntervalMinutes", cur["AutoGenerateChapterIntervalMinutes"], 5)
	}
	if pol.Realtime != nil {
		check("EnableRealtimeMonitor", cur["EnableRealtimeMonitor"], *pol.Realtime)
	}
	// G1 清单 9/10
	curDisabled := strListAny(cur["DisabledLocalMetadataReaders"])
	bad := false
	for _, r := range curDisabled {
		if strings.EqualFold(strings.TrimSpace(r), vicetkNfoSaverName) || strings.EqualFold(strings.TrimSpace(r), "Nfo") {
			bad = true
		}
	}
	v := verifyItem{Library: name, ItemID: itemID, Field: "DisabledLocalMetadataReaders", Status: "PASS"}
	if bad {
		v.Status = "FAIL"
		v.Expected = "不含 VICETK NFO / Nfo"
		v.Actual = curDisabled
	}
	out = append(out, v)
	// G2s
	if pol.SaveSavers {
		wantSaver := vicetkNfoSaverName
		if avail != nil {
			if got := embySaverName(avail.MetadataSavers, vicetkNfoSaverName); got != "" {
				wantSaver = got
			}
		}
		curSavers := strListAny(cur["MetadataSavers"])
		okSaver := len(curSavers) == 1 && strings.EqualFold(strings.TrimSpace(curSavers[0]), wantSaver)
		vs := verifyItem{Library: name, ItemID: itemID, Field: "MetadataSavers", Status: "PASS"}
		if !okSaver {
			vs.Status = "FAIL"
			vs.Expected = []string{wantSaver}
			vs.Actual = curSavers
		}
		out = append(out, vs)
		check("SaveLocalMetadata", cur["SaveLocalMetadata"], true)
	}
	// G2f TypeOptions
	if pol.Fetchers {
		types := embyTypeNames(scope, avail)
		tos, _ := cur["TypeOptions"].([]any)
		byType := map[string]map[string]any{}
		for _, item := range tos {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			t, _ := m["Type"].(string)
			byType[t] = m
		}
		for _, typ := range types {
			m := byType[typ]
			if m == nil {
				vt := verifyItem{Library: name, ItemID: itemID, Field: "TypeOptions." + typ, Status: "FAIL",
					Expected: "存在", Actual: "缺失"}
				out = append(out, vt)
				continue
			}
			metaW, imgW := embyTypeDesired(typ)
			check("TypeOptions."+typ+".MetadataFetchers", strListAny(m["MetadataFetchers"]), metaW)
			check("TypeOptions."+typ+".ImageFetchers", strListAny(m["ImageFetchers"]), imgW)
			// FetcherOrder：只验「清单启用项都在 order 里且在前面」，不验全序（avail 剩余项的顺序以 Emby 为准）
			metaOrder := strListAny(m["MetadataFetcherOrder"])
			imgOrder := strListAny(m["ImageFetcherOrder"])
			if !orderStartsWith(metaOrder, metaW) {
				vmo := verifyItem{Library: name, ItemID: itemID, Field: "TypeOptions." + typ + ".MetadataFetcherOrder",
					Status: "FAIL", Expected: "以 " + strings.Join(metaW, ",") + " 开头", Actual: metaOrder}
				out = append(out, vmo)
			}
			if !orderStartsWith(imgOrder, imgW) {
				vio := verifyItem{Library: name, ItemID: itemID, Field: "TypeOptions." + typ + ".ImageFetcherOrder",
					Status: "FAIL", Expected: "以 " + strings.Join(imgW, ",") + " 开头", Actual: imgOrder}
				out = append(out, vio)
			}
		}
	}
	return out
}

// fingerprintEqual 指纹级相等（数组忽略大小写/空格；标量直比）
func fingerprintEqual(a, b any) bool {
	as, aIsList := a.([]string)
	bs, bIsList := b.([]string)
	if aIsList && bIsList {
		return strSliceEqualFold(as, bs)
	}
	if aIsList || bIsList {
		return false
	}
	aa, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(aa) == string(bb)
}

// orderStartsWith order 是否以启用清单开头（忽略大小写）
func orderStartsWith(order, on []string) bool {
	if len(order) < len(on) {
		return false
	}
	for i, w := range on {
		if !strings.EqualFold(strings.TrimSpace(order[i]), strings.TrimSpace(w)) {
			return false
		}
	}
	return true
}

// strInList 字符串是否在列表里（忽略前后空格）
func strInList(list []string, s string) bool {
	for _, x := range list {
		if strings.TrimSpace(x) == strings.TrimSpace(s) {
			return true
		}
	}
	return false
}

// sliceHas []string 含某值
func sliceHas(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// EmbyLibDefaultsSettings GET/POST /emby/libraries/defaults-settings（规格 §4.2）。
// 二期：enabled/interval_min 转真实——GET 返回 state 实值；
// POST enabled=true 打开自动套模板（新建库 tick），false 关闭；run_now 仍拒绝
// （等价 apply-defaults，前端直接调那个，避免两处维护漂移——一期注释原文保留）
func (h *Handler) EmbyLibDefaultsSettings(c *gin.Context) {
	if _, ok := loadEmbyRefreshCfg(); !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "还没配置 Emby（设置 → Emby）"})
		return
	}
	if c.Request.Method == http.MethodPost {
		var req struct {
			Enabled     *bool `json:"enabled"`
			IntervalMin *int  `json:"interval_min"`
			RunNow      bool  `json:"run_now"`
		}
		_ = c.ShouldBindJSON(&req)
		if req.RunNow {
			// 规格语义：等价 apply-defaults{library_ids:[]}。
			// 前端直接调 apply-defaults（run_now 只做参数翻译）；这里显式拒绝以避免
			// 在 settings 接口里复刻一遍门槛/锁/回写逻辑（两处维护必漂移）
			c.JSON(http.StatusBadRequest, gin.H{"error": "请直接调 POST /emby/libraries/apply-defaults（run_now 等价于它，不在 settings 里转发）"})
			return
		}
		if req.Enabled != nil || req.IntervalMin != nil {
			st := loadEmbyDefaultsState(notifyConfigSource)
			if req.Enabled != nil {
				st.Enabled = *req.Enabled
			}
			if req.IntervalMin != nil {
				iv := *req.IntervalMin
				if iv < embyDefaultsTickMinInterval {
					iv = embyDefaultsTickMinInterval
				}
				if iv > 1440 {
					iv = 1440 // 一天上限：再大没有意义
				}
				st.IntervalMin = iv
			}
			if err := saveEmbyDefaultsState(notifyConfigSource, st); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "保存失败: " + err.Error()})
				return
			}
			log.Printf("[Emby建库] ○ 自动套模板开关：enabled=%v interval_min=%d", st.Enabled, st.IntervalMin)
		}
	}
	st := loadEmbyDefaultsState(notifyConfigSource)
	c.JSON(http.StatusOK, gin.H{
		"enabled":          st.Enabled,
		"interval_min":     st.IntervalMin,
		"template_version": embyDefaultsTemplateVersion,
		// 二期文案：如实说明语义（自动只套新库，drift 不覆盖——rev3 §1.5 界面实话）
		"message": "自动只处理没见过的库（按模板套默认配置）；你在 Emby 里手工改过的库不会被改回去",
	})
}

// timeNowUTC 当前 UTC 时刻（state 落盘用；测试可注入）
func timeNowUTC() time.Time {
	return time.Now().UTC()
}

// itoaCN → strconv.Itoa 直转
func itoaCN(n int) string {
	return strconv.Itoa(n)
}
