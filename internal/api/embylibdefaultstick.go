package api

// ==================== P5 二期：新建库自动套模板（tick） ====================
//
// 设计：docs/emby-lib-defaults-design.md rev3 §1.1「三层结构」的第二层——
// 分钟级调度器（cron.go StartSyncScheduler）每分钟调 embyLibDefaultsTick(now)，
// 内部按 state.IntervalMin 节流（默认 5，最小 1）。
//
// 语义（规格 §1.3 判定表 + 主理人拍板）：
//   只处理「state.libs 里没有的 ItemId」= 用户刚建的库；
//   drifted（用户手动改过）一律不覆盖；
//   boxsets/playlists 等非影视库跳过；
//   EnableRealtimeMonitor 列 neverAuto（pol.Realtime=nil，永不自动写）。
//
// 稳定性（rev3 §1.4 降级表，逐条落实）：
//   - enabled=false 或没配 Emby → 静默 return，零 Emby 请求；
//   - embyLibCreateMu TryLock 失败 → 本轮跳过（绝不阻塞调度器）；
//   - Emby 读失败 → 同一错误 10 分钟内只记一次日志，不动 state；
//   - state JSON 损坏 → 不清 libs、不写盘（防止把全部库当新库重套）；
//   - avail 读不到 → 整轮放弃（不盲写 provider 名）；
//   - 单库回写失败 → 不写该库 state 条目（下轮自然重试）；
//   - recover() 兜底 → panic 不冒到调度器；
//   - recentWrite 抑制 → 自己刚写完的库 60 秒内不再判定（防固化延迟误判 drift）。

import (
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// embyDefaultsTickMinInterval interval_min 下界（分钟）
const embyDefaultsTickMinInterval = 1

// embyDefaultsTickDefaultInterval interval_min 默认值（分钟；rev3 §1.5）
const embyDefaultsTickDefaultInterval = 5

// embyDefaultsRecentWriteWindow 自己写完 LibraryOptions 后的抑制窗口。
// Emby 对 POST /Library/VirtualFolders/LibraryOptions 的选项固化有延迟
// （embylibcreate.go:42 注释「老版本有的字段建库时不认」，建库路径靠二次提交解决）；
// 写完立刻读回会看到旧值，被误判成 drift。60 秒足够 Emby 固化。
const embyDefaultsRecentWriteWindow = 60 * time.Second

// embyDefaultsErrDedupWindow 同一错误 10 分钟内只记一次日志（rev3 §1.4）
const embyDefaultsErrDedupWindow = 10 * time.Minute

// embyLibDefaultsTickState tick 的进程内状态（不落盘：重启丢了也只是多一次判定）
type embyLibDefaultsTickState struct {
	mu          sync.Mutex
	lastRun     time.Time            // 上轮实际跑完的时刻（interval 节流用）
	running     atomic.Bool          // 上轮还没跑完 → 本轮跳过（防 interval_min=1 时堆积）
	recentWrite map[string]time.Time // ItemId → 最近一次本站写入时刻（抑制窗口）
	lastErr     string               // 上次错误文案（去重日志用）
	lastErrAt   time.Time
}

var embyLibDefaultsTick = &embyLibDefaultsTickState{
	recentWrite: map[string]time.Time{},
}

// markEmbyDefaultsWritten 回写成功后登记抑制窗口（apply-defaults 手动路径也调），
// 60 秒内 tick 对该库的判定直接跳过
func markEmbyDefaultsWritten(itemID string) {
	if itemID == "" {
		return
	}
	embyLibDefaultsTick.mu.Lock()
	embyLibDefaultsTick.recentWrite[itemID] = time.Now()
	embyLibDefaultsTick.mu.Unlock()
}

// recentWriteHit 抑制窗口命中（命中 = 该库本轮跳过判定）
func recentWriteHit(itemID string) bool {
	embyLibDefaultsTick.mu.Lock()
	at, ok := embyLibDefaultsTick.recentWrite[itemID]
	embyLibDefaultsTick.mu.Unlock()
	if !ok {
		return false
	}
	if time.Since(at) > embyDefaultsRecentWriteWindow {
		// 过期条目顺手清（不做全表扫描，谁路过谁清）
		embyLibDefaultsTick.mu.Lock()
		if t, ok2 := embyLibDefaultsTick.recentWrite[itemID]; ok2 && time.Since(t) > embyDefaultsRecentWriteWindow {
			delete(embyLibDefaultsTick.recentWrite, itemID)
		}
		embyLibDefaultsTick.mu.Unlock()
		return false
	}
	return true
}

// noteEmbyDefaultsTickErr 错误去重日志：同一文案 10 分钟内只打一次（rev3 §1.4，
// 「tick 每分钟跑一次，同一个连接错误刷日志页」是真实风险）
func noteEmbyDefaultsTickErr(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	embyLibDefaultsTick.mu.Lock()
	defer embyLibDefaultsTick.mu.Unlock()
	if embyLibDefaultsTick.lastErr == msg && time.Since(embyLibDefaultsTick.lastErrAt) < embyDefaultsErrDedupWindow {
		return
	}
	embyLibDefaultsTick.lastErr = msg
	embyLibDefaultsTick.lastErrAt = time.Now()
	log.Printf("%s", msg)
}

// classifyLibraryDefaults 二期 tick 的三分判定（rev3 §1.3 判定表）。
//
//	fingerprint：该库当前 LibraryOptions 的受管字段指纹（appliedFingerprint 输出）
//	st：state（读 setting.yaml emby_lib_defaults）
//	itemID：Emby ItemId
//
// 返回：
//
//	"new"      —— state.libs 无此 ItemId（tick 的唯一动作对象：套模板）
//	"unchanged"—— 有记录且指纹一致（用户没动过；零动作）
//	"drifted"  —— 有记录但指纹不一致（用户手动改过；tick 绝不覆盖）
//	错误仅在指纹不可用时（fingerprint==nil）发生
func classifyLibraryDefaults(fingerprint map[string]any, st embyLibDefaultsState, itemID string) (string, error) {
	if itemID == "" {
		return "", fmt.Errorf("ItemId 为空")
	}
	rec, ok := st.Libs[itemID]
	if !ok {
		return "new", nil
	}
	if fingerprint == nil {
		return "", fmt.Errorf("指纹不可用（LibraryOptions 缺失）")
	}
	if fingerprintEqualAny(appliedFingerprintOf(rec.Applied), fingerprint) {
		return "unchanged", nil
	}
	return "drifted", nil
}

// appliedFingerprintOf state 里的已存指纹直接用（appliedFingerprint 的输出在写入前已归一）
func appliedFingerprintOf(applied map[string]any) map[string]any {
	if applied == nil {
		return map[string]any{}
	}
	return applied
}

// fingerprintEqualAny 两份受管字段指纹深度相等（map[string]any 形态；
// 数组统一 []string 后忽略大小写比较——与 verifyLibrary 的 fingerprintEqual 同口径，
// 但这里两边都是 map，不能直接复用）。
func fingerprintEqualAny(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		if !fingerprintValueEqual(av, bv) {
			return false
		}
	}
	return true
}

// fingerprintValueEqual 单个指纹值相等（标量直比 / 数组忽略大小写空格 /
// TypeOptions 的 []any 按 Type 对齐比较）
func fingerprintValueEqual(a, b any) bool {
	// []string 形态（applyEmbyDefaults 输出经 normalizeFingerprintValue 归一后的样子）
	as, aIsList := a.([]string)
	bs, bIsList := b.([]string)
	if aIsList || bIsList {
		if aIsList != bIsList {
			return false
		}
		return strSliceEqualFold(as, bs)
	}
	// TypeOptions 形态：[]any{map{Type,...}}
	aList, aOK := a.([]any)
	bList, bOK := b.([]any)
	if aOK || bOK {
		if aOK != bOK || len(aList) != len(bList) {
			return false
		}
		am, err := typeOptionsByType(aList)
		if err != nil {
			return false
		}
		bm, err := typeOptionsByType(bList)
		if err != nil {
			return false
		}
		if len(am) != len(bm) {
			return false
		}
		for typ, av := range am {
			bv, ok := bm[typ]
			if !ok {
				return false
			}
			for _, field := range []string{"MetadataFetchers", "MetadataFetcherOrder", "ImageFetchers", "ImageFetcherOrder"} {
				if !fingerprintValueEqual(av[field], bv[field]) {
					return false
				}
			}
		}
		return true
	}
	// 其余标量：JSON 序列化后比较（bool/string/数字统一形态）
	return fingerprintEqual(a, b)
}

// typeOptionsByType TypeOptions 指纹数组 → Type → 字段 map（结构不对返回错误）
func typeOptionsByType(list []any) (map[string]map[string]any, error) {
	out := map[string]map[string]any{}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("TypeOptions 项不是对象")
		}
		typ, _ := m["Type"].(string)
		if typ == "" {
			return nil, fmt.Errorf("TypeOptions 项缺 Type")
		}
		out[typ] = m
	}
	return out, nil
}

// embyLibDefaultsTick 调度器每分钟调一次（cron.go StartSyncScheduler 加的一行）。
// 任何路径都不阻塞、不 panic、不打满日志。
func (h *Handler) embyLibDefaultsTick(now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[Emby建库] ✗ 自动套模板 panic（已兜底，下轮重试）: %v", r)
		}
	}()

	// enabled=false：一次 Emby 请求都不发（rev3 §1.5 总开关）
	st := loadEmbyDefaultsState(notifyConfigSource)
	if !st.Enabled {
		return
	}

	// interval 节流：默认 5 分钟，最小 1 分钟
	interval := st.IntervalMin
	if interval < embyDefaultsTickMinInterval {
		interval = embyDefaultsTickMinInterval
	}
	embyLibDefaultsTick.mu.Lock()
	last := embyLibDefaultsTick.lastRun
	embyLibDefaultsTick.mu.Unlock()
	if !last.IsZero() && now.Sub(last) < time.Duration(interval)*time.Minute-time.Second {
		return // 留 1s 余量：调度器是整分钟 tick，5min 间隔在第 5 分钟那次要放行
	}
	if !embyLibDefaultsTick.running.CompareAndSwap(false, true) {
		return // 上轮还没跑完（单库回写慢/Emby 卡）：本轮跳过，绝不堆积
	}
	defer embyLibDefaultsTick.running.Store(false)

	h.runEmbyDefaultsTick(st)
}

// runEmbyDefaultsTick 一轮对账：发现 state 里没有的新库 → 套模板 → 写 state。
// 单库失败不影响其余库；整轮失败不动 state。
// enabled=false 同样在此拦截（单测直接驱动本函数，总开关不许只在入口层检查）
func (h *Handler) runEmbyDefaultsTick(st embyLibDefaultsState) {
	if !st.Enabled {
		return // 总开关（rev3 §1.5）：关 = 一次 Emby 请求都不发
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		// 没配 Emby / 飞牛：静默（rev3 §1.4——每分钟一次会刷屏）
		embyLibDefaultsTick.mu.Lock()
		embyLibDefaultsTick.lastRun = time.Now()
		embyLibDefaultsTick.mu.Unlock()
		return
	}

	// 门槛 1：跟建库/批量同一把锁，TryLock 失败直接跳过（绝不阻塞等待）
	if !embyLibCreateMu.TryLock() {
		logTrace("[Emby建库] ○ 自动套模板跳过：建库/批量修正进行中")
		return
	}
	defer embyLibCreateMu.Unlock()

	started := time.Now()

	// 读 Emby 原始库列表（F-P5-1：map[string]any 原始 JSON）
	folders, err := embyVirtualFoldersRaw(cfg)
	if err != nil {
		noteEmbyDefaultsTickErr("[Emby建库] ○ 自动套模板跳过：读库列表失败 %v", err)
		return
	}

	// avail 读不到 → 整轮放弃（不盲写 provider 名，rev3 §1.4）
	cl := embyLibClient{cfg: cfg}
	avail, err := cl.availOptions(embyLibMixed)
	if err != nil {
		noteEmbyDefaultsTickErr("[Emby建库] ○ 自动套模板跳过：读可选清单失败 %v", err)
		return
	}
	// F-P5-4 同款：VICETK Provider 未注册（T02 未部署）→ 本轮放弃，日志去重
	saverName := embySaverName(avail.MetadataSavers, vicetkNfoSaverName)
	if saverName == "" || !embyVicetkImageRegistered(avail) {
		noteEmbyDefaultsTickErr("[Emby建库] ○ 自动套模板跳过：VICETK Provider 未注册（T02 未部署？）")
		return
	}

	policy := loadLibScrapePolicy()
	root := strings.TrimRight(mediaRoot(), "/")
	_ = policy // off 库判定在 tick 语义下不需要（D3：off 也套）；保留变量防误删——见下方循环注释
	_ = root

	// 二期语义（主理人拍板）：neverAuto EnableRealtimeMonitor（pol.Realtime=nil）；
	// 保存器组与 fetcher 组都套（新库不存在 drift 问题）。
	// 不做 station/off 区分（D3：off 库也套整套模板——新库统一进 VICETK 体系）
	var pol embyDefaultsPolicy
	pol.SaveSavers = true
	pol.Fetchers = true

	if st.Libs == nil {
		st.Libs = map[string]embyLibDefaultsLib{} // 坏/空 state 的 Libs 可能是 nil（loadEmbyDefaultsState 已兜，这里双保险防 panic）
	}

	stateDirty := false
	applied := 0
	for _, f := range folders {
		name, _ := f["Name"].(string)
		itemID, _ := f["ItemId"].(string)
		ctype, _ := f["CollectionType"].(string)
		if itemID == "" || name == "" {
			continue
		}
		// 抑制窗口内跳过（本站刚写完的库，防固化延迟误判）
		if recentWriteHit(itemID) {
			logTrace("[Emby建库] ○ %s 在本站写入抑制窗口内，跳过判定", name)
			continue
		}

		raw, hasOpts := f["LibraryOptions"].(map[string]any)
		curFP := map[string]any(nil)
		if hasOpts {
			curFP = appliedFingerprint(raw)
		}
		kind, cerr := classifyLibraryDefaults(curFP, st, itemID)
		if cerr != nil {
			continue // 缺 ItemId 之外的判定失败：跳过该库（不套、不动）
		}
		if kind != "new" {
			continue // unchanged：零动作；drifted：用户改过，绝不覆盖（rev3 §1.3）
		}

		scope := embyLibScopeType(ctype)
		if scope == "" {
			// boxsets/playlists 等不在清单范围：**写一条空指纹 state** 吗？不。
			// 不写 state：它本来就不该被套；写 state 反而让它从「new」变成「drifted」，
			// 堵死未来把它纳入范围的可能。每轮重复跳过只是零成本 map 查找。
			logTrace("[Emby建库] ○ 新库 %s 不在清单范围（%s），不套模板", name, ctype)
			continue
		}
		if !hasOpts {
			log.Printf("[Emby建库] ○ 新库 %s 回写不了（LibraryOptions 缺失），下轮重试", name)
			continue
		}

		newOpts, fields, warns := applyEmbyDefaults(raw, scope, "tick", avail, pol)
		// 回写端点与 apply-defaults 同款（embylibcreate.go:763）：id 走 query，body {Id, LibraryOptions}
		if err := cl.do("POST", "/Library/VirtualFolders/LibraryOptions",
			url.Values{"id": {itemID}}, map[string]any{"Id": itemID, "LibraryOptions": newOpts}); err != nil {
			log.Printf("[Emby建库] ✗ %s：HTTP 失败 %v（不写 state，下轮自然重试）", name, err)
			continue
		}
		for _, w := range warns {
			log.Printf("[Emby建库] ○ %s：%s", name, w)
		}
		applied++
		markEmbyDefaultsWritten(itemID)
		st.Libs[itemID] = embyLibDefaultsLib{
			Applied: appliedFingerprint(newOpts), AppliedAt: timeNowUTC(), TemplateAt: embyDefaultsTemplateVersion,
		}
		stateDirty = true
		log.Printf("[Emby建库] ✓ 新库 %s 已自动应用默认配置（%d 项）", name, len(fields))
	}

	// 库被删：清 state 条目（rev3 §1.3——只在完整读到列表时清，读失败上面已 return）
	for id := range st.Libs {
		found := false
		for _, f := range folders {
			if fid, _ := f["ItemId"].(string); fid == id {
				found = true
				break
			}
		}
		if !found {
			delete(st.Libs, id)
			stateDirty = true
			log.Printf("[Emby建库] ○ 库 %s 已不存在，清理 state", id)
		}
	}

	// state 落盘（只在真变了才写——写盘纪律）
	if stateDirty {
		if err := saveEmbyDefaultsState(notifyConfigSource, st); err != nil {
			log.Printf("[Emby建库] ○ state 落盘失败（不影响本次结果）: %v", err)
		}
	}

	embyLibDefaultsTick.mu.Lock()
	embyLibDefaultsTick.lastRun = time.Now()
	embyLibDefaultsTick.mu.Unlock()

	if applied > 0 {
		log.Printf("[Emby建库] ■ 自动套模板结束：%d 个新库已套（耗时 %v）", applied, time.Since(started).Round(time.Millisecond))
	}
}

// embyVicetkImageRegistered VICETK Images 是否在任意类型的图像获取器清单里
// （apply-defaults 里内联逻辑抽出来共用——同一判定不许两处漂移）
func embyVicetkImageRegistered(avail *embyAvailOpts) bool {
	if avail == nil {
		return false
	}
	for _, t := range avail.TypeOptions {
		if embyOptName(t.ImageFetchers, vicetkImageFetcherName) != "" {
			return true
		}
	}
	return false
}
