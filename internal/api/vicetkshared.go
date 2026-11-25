package api

// VICETK: 统一待整理目录（ETK 式投递 + 识别后跨库自动分流）
//
// 上游 V2 的口径：放进哪个库由「转存文件夹」决定（orgConfigFor 把 PinLib 钉死，
// sourceLibOf 只认扫描根绑定的库）。多库用户于是要先人工把资源分到各库的转存
// 目录 —— 分类工作从「整理」挪到了「投递」，自动整理的价值打折。
//
// 本定制恢复 ETK 的行为：所有未改名资源丢进一个「统一待整理」目录，程序识别后
// 按分类规则的 library 键自动跨库分流：
//
//	 vicetk.shared_pending = "<115 目录 cid>"   （Setting 键；空 = 关闭，回到上游口径）
//
// 实现（对上游的侵入压缩到三点，全部带 VICETK: 注释）：
//  1. vicetkSharedPendingCids()：共享扫描根集合。organizeRuns 给每个库生成 run 时，
//     若开了共享目录，则给「第一个 run」追加共享根扫描（避免 N 个库重复扫同一目录）；
//  2. orgCtx.pickLib：PinLib 且共享模式开启时，识别结果优先按分类规则的 library
//     键选库（ruleLibOf 复用上游 pickRuleLib，支持库名/cid、Fallback 兜底）；
//  3. vicetkRouteLibFor：媒体类型 → 库 的兜底映射（规则没写 library 键时，
//     按 mediaType 从「映射表」Setting 读，格式 JSON：{"movie":"电影","tv":"电视剧"}；
//     也没有映射表时保持 PinLib 原行为）。
//
// 识别错误的兜底：整理记录里可以「重新整理」改指定，确认入库走 orgConfigForRecord
// 回到目标库自己的配置，链路天然闭合。

import (
	"encoding/json"
	"log"
	"strings"

	"115-station/internal/model"
)

// vicetkSharedPendingSetting 共享待整理目录的 Setting 键（值 = 115 目录 cid）
const vicetkSharedPendingSetting = "vicetk.shared_pending"

// vicetkTypeLibMapSetting 媒体类型 → 库名 映射表 Setting 键（JSON）
const vicetkTypeLibMapSetting = "vicetk.type_lib_map"

// vicetkSharedPendingCID 读共享待整理目录 cid；空 = 未启用
func vicetkSharedPendingCID() string {
	if model.DB == nil {
		return ""
	}
	var row model.Setting
	if err := model.DB.Select("value").Where("key = ?", vicetkSharedPendingSetting).First(&row).Error; err != nil {
		return ""
	}
	return strings.TrimSpace(row.Value)
}

// vicetkSharedPendingEnabled 共享模式是否开启
func vicetkSharedPendingEnabled() bool {
	return vicetkSharedPendingCID() != ""
}

// vicetkTypeLibMap 读媒体类型→库名映射表；解析失败返回空 map
func vicetkTypeLibMap() map[string]string {
	out := map[string]string{}
	if model.DB == nil {
		return out
	}
	var row model.Setting
	if err := model.DB.Select("value").Where("key = ?", vicetkTypeLibMapSetting).First(&row).Error; err != nil {
		return out
	}
	_ = json.Unmarshal([]byte(row.Value), &out)
	return out
}

// vicetkRouteLibFor 共享模式下的库路由：
//  1. 分类规则解析出的 library 值非空 → 交给 ruleLibOf（上游 pickRuleLib：认 cid 或库名）；
//  2. 规则没写 library → 查 vicetk.type_lib_map 按媒体类型映射；
//  3. 都没有 → 返回 ""（调用方保持 PinLib 原行为）。
//
// 返回 (ruleVal, true) 表示拿到了路由值；(…, false) 表示没有路由依据。
func vicetkRouteLibFor(cfg *OrgConfig, mediaType, ruleLibrary string) (string, bool) {
	if v := strings.TrimSpace(ruleLibrary); v != "" {
		return v, true
	}
	if m := vicetkTypeLibMap(); len(m) > 0 {
		if v := strings.TrimSpace(m[mediaType]); v != "" {
			return v, true
		}
	}
	return "", false
}

// vicetkAppendSharedPending VICETK: 给「第一个库的 run」追加共享待整理根。
// 只追加一次（N 个库共用同一目录，扫一遍就够）；共享根即各库转存目录的兄弟层，
// 上游 workspaceRootCids 会把各库转存目录列为保护子树，不会重复扫到它们。
// 返回是否追加了。
func vicetkAppendSharedPending(runs []orgRun) bool {
	shared := vicetkSharedPendingCID()
	if shared == "" || len(runs) == 0 {
		return false
	}
	// 首个 run 的扫描根本来就是共享目录则无需追加（两种来源：库真把转存设成了共享目录；
	// 或共享模式下无转存库的虚拟转存就是共享根——orgconfigv2 已把它填进 cfg.Pending）
	if runs[0].cfg != nil && runs[0].cfg.Pending == shared {
		return true
	}
	// 其余库的转存恰是共享根（单库或首库之外）不重复追加：首个 run 已覆盖
	first := &runs[0]
	cfg := *first.cfg // 浅拷贝：只改 Pending 相关，别动 Library/PinLib
	cfg.Pending, cfg.ShareCid = shared, shared
	// 库切回主库口径之外：这个 run 只负责「扫共享根 + 按识别结果分流」，
	// 它的 Library 保持首库（fallback 兜底用），但 pickLib 会在共享模式下走路由
	first.cfg = &cfg
	log.Printf("[VICETK共享待整理] ✓ 共享根 %s 已并入本轮扫描（落库按识别结果分流）", shared)
	return true
}
