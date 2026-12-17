package api

// ==================== 同步 Cron 调度器 ====================
//
// 支持标准 5 字段 cron（分 时 日 月 周），字段支持 * 、*/n 、a-b 、逗号列表。
// 三条独立的调度线：
//
//   - 自动整理（incr.cron）：识别→搬移→STRM→刮削→刷 Emby 一条龙，
//     每分钟检查一次 cron 是否命中。重操作，低频合适
//   - 增量同步（incr.interval_sec）：**独立轮询**，默认 30 秒一轮。
//     只负责 115 端的外部变更（手机上传、离线下载、网页端删改）。
//     空转轮次只要 1 个请求（拉一页生活事件），挂在整理的 cron 上纯属浪费实时性。
//     ⚠️ 但**有事件的轮次不便宜**：事件带不出 pick_code 时要回退目录遍历，
//     每列一次目录就是一次 115 请求 + 1 秒节流。所以遍历范围被严格收着
//     （文件级事件只列一层，见 incr115.go 的 fallbackTarget），
//     并且遍历中途会给排队的任务让路。填 0 可退回「跟着整理串行跑」的老行为
//   - 全量（full.cron）：整库扫描，服务于失效 STRM 检测——生活事件有窗口，
//     网页版批量删除、停机期间的删除都会漏掉，只有整库差集能查出来。低频即可
//
// 全量整库扫描请求量大（115 风控敏感），所以它只在用户开了失效 STRM 检测时
// 才有意义：检测关着的时候定时全量纯属白跑一趟，前后端都直接当没开。
//
// 三条线共用 taskMu（见 synclock.go）。整理与全量的 cron 命中时**只入任务队列**
// （taskqueue.go，后台优先级、各自去重），由 worker 排队执行：它等锁时登记让路，
// 正在跑的增量遍历看到有人排队就提前收工，没消费完的事件下一轮原样重来。
// 此前是「等 90 秒拿不到锁就置位 organizeMissed、每分钟补跑」，入队后不存在错过。
// 增量轮询不进队列：30 秒一轮，进队列只会刷屏。

import (
	"115-station/internal/model"

	"encoding/json"
	"log"
	"strconv"
	"strings"
	"time"
)

// cronFieldMatch 检查单个 cron 字段是否匹配当前值
func cronFieldMatch(field string, v int) bool {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// */n 或 *：任意值
		if part == "*" {
			return true
		}
		if strings.HasPrefix(part, "*/") {
			if n, err := strconv.Atoi(part[2:]); err == nil && n > 0 && v%n == 0 {
				return true
			}
			continue
		}
		// a-b 范围
		if i := strings.IndexByte(part, '-'); i > 0 {
			lo, err1 := strconv.Atoi(part[:i])
			hi, err2 := strconv.Atoi(part[i+1:])
			if err1 == nil && err2 == nil && v >= lo && v <= hi {
				return true
			}
			continue
		}
		// 单值
		if n, err := strconv.Atoi(part); err == nil && n == v {
			return true
		}
	}
	return false
}

// CronMatch 判断 5 字段 cron 表达式是否命中给定时间（分 时 日 月 周）
func CronMatch(expr string, t time.Time) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return false
	}
	return cronFieldMatch(fields[0], t.Minute()) &&
		cronFieldMatch(fields[1], t.Hour()) &&
		cronFieldMatch(fields[2], t.Day()) &&
		cronFieldMatch(fields[3], int(t.Month())) &&
		cronFieldMatch(fields[4], int(t.Weekday()))
}

// incrCfg setting "incr" 的结构。IntervalSec 用指针区分「没配过」与「显式填 0」
type incrCfg struct {
	Cron        string `json:"cron"`
	IntervalSec *int   `json:"interval_sec"`
}

// loadIncrCfg 读 incr 配置。走 getSettingValue 而不是 Config.GetSetting——
// 与 loadFullSyncCfg 保持同一条读取路径，两处读法不一致会出现
// 「配置改了但调度器没看见」这类只在某种部署形态下复现的偏差
func (h *Handler) loadIncrCfg() incrCfg {
	var cfg incrCfg
	_ = json.Unmarshal([]byte(h.getSettingValue("incr")), &cfg)
	return cfg
}

// loadIncrCron 自动整理的 cron（这条 cron 同时是整理的调度开关）。
// 它和 interval_sec 同住 setting "incr"（历史上整理与增量绑在一条 cron 上），
// 但界面在「自动整理 → 基础配置」，不在增量页——前端两侧各改各的字段
func (h *Handler) loadIncrCron() string {
	return strings.TrimSpace(h.loadIncrCfg().Cron)
}

const (
	// incrIntervalDefault 增量独立轮询的默认间隔。
	// 空转轮次只有 1 个请求（拉一页生活事件），30 秒一轮 ≈ 2 次/分钟，
	// 比改造前（10 分钟 34 次 ≈ 3.4 次/分钟）更低。
	// 有事件的轮次贵在目录遍历，那部分由遍历范围与让路机制控制，不靠调大间隔
	incrIntervalDefault = 30 * time.Second
	// incrIntervalMin 下限，再快也没有意义（115 的事件本身就有延迟）
	incrIntervalMin = 15 * time.Second
)

// loadIncrInterval 增量独立轮询间隔。没配过取默认 30 秒；
// 显式填 0 表示关闭独立轮询、退回「跟着整理的 cron 串行跑」的老行为（逃生门）
func (h *Handler) loadIncrInterval() time.Duration {
	sec := h.loadIncrCfg().IntervalSec
	if sec == nil {
		return incrIntervalDefault
	}
	if *sec <= 0 {
		return 0
	}
	if d := time.Duration(*sec) * time.Second; d > incrIntervalMin {
		return d
	}
	return incrIntervalMin
}

// fullSyncCfg 全量同步的持久化配置（setting "full"，与前端「全量同步」页签同构）
type fullSyncCfg struct {
	Cid string `json:"cid"` // 主媒体库
	// ExtraLibs 附加媒体库（libroots.go）。读库清单用 libCids()，别只读 Cid
	ExtraLibs     []libRootEntry `json:"extra_libs"`
	LocalPath     string         `json:"local_path"`
	VideoExt      []string       `json:"video_ext"`
	ImageExt      []string       `json:"image_ext"`
	DataExt       []string       `json:"data_ext"`
	Mode          string         `json:"mode"`
	DetectOrphans bool           `json:"detect_orphans"`
	CronEnabled   bool           `json:"cron_enabled"`
	Cron          string         `json:"cron"`
}

// loadFullSyncCfg 读取 full 配置（解析失败返回零值，调用方按「没配」处理）。
// 走 getSettingValue 而不是 Config.GetSetting：失效 STRM 那侧的
// orphanDetectEnabled 也是这么读的，两处读法不一致会出现
// 「检测开着但调度器认为没开」这类只在某种部署形态下复现的偏差
func (h *Handler) loadFullSyncCfg() fullSyncCfg {
	var cfg fullSyncCfg
	_ = json.Unmarshal([]byte(h.getSettingValue("full")), &cfg)
	return cfg
}

// loadFullCron 全量同步的 cron 表达式，未启用时返回空。
// DetectOrphans 是硬前提：定时全量的用途就是刷新失效 STRM 标记，检测关掉后
// 前端连开关都不显示——后台若还在每天跑整库扫描，用户在界面上根本看不出来
func (h *Handler) loadFullCron() string {
	cfg := h.loadFullSyncCfg()
	if !cfg.CronEnabled || !cfg.DetectOrphans {
		return ""
	}
	return strings.TrimSpace(cfg.Cron)
}

// fullParamsFromConfig 从已保存的 full 配置组装全量同步参数
func (h *Handler) fullParamsFromConfig() fullParams {
	cfg := h.loadFullSyncCfg()
	p := fullParams{
		Cid: cfg.Cid, LocalPath: mediaRoot(), Mode: cfg.Mode,
		VideoExt: cfg.VideoExt, ImageExt: cfg.ImageExt, DataExt: cfg.DataExt,
	}
	// 没选过模式按快速模式（与界面默认一致）；不可用时 collectSyncFiles 自己降级
	if p.Mode == "" {
		p.Mode = "fast"
	}
	return p
}

// incrParamsFromConfig 从已保存的 full 配置组装增量参数
func (h *Handler) incrParamsFromConfig() incrParams {
	cfg := h.loadFullSyncCfg()
	p := incrParams{Cid: "0", LocalPath: mediaRoot(), Limit: 1000}
	if cfg.Cid != "" {
		p.Cid = cfg.Cid
	}
	p.VideoExt, p.ImageExt, p.DataExt = cfg.VideoExt, cfg.ImageExt, cfg.DataExt
	return p
}

// StartSyncScheduler 启动分钟级调度器：
//   - full 配置的 cron 命中 → 定时全量同步（刷新失效 STRM 标记）
//   - incr 配置的 cron 命中 → 自动整理（自带落盘）+ 增量同步（只管外部变更）
//
// 两者同一分钟同时命中时只跑全量：整库扫描本来就会覆盖增量那点事件，
// 且全量跑完会把事件窗口标记为已覆盖，紧接着再跑一次增量纯属重复请求 115
func StartSyncScheduler(h *Handler) {
	startReleaseGroupLearning(h)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
			case <-stopCh:
				return
			}
			h.pruneSyncEvents()
			// 同片多份由整理按三个独立选项即时判定，不再运行等待超时任务。
			now := time.Now()
			h.backupTick(now)          // 定时备份（backup.go），后台跑，不占这一分钟
			h.shareOutTick()           // 贴链接转存的分享，整理完发到 RE0 / 癫影（shareout.go），后台跑
			h.shareStrmTick(now)       // 分享 STRM 追更：到期的分享排进队列（sharestrmgen.go）
			h.shareTransferSweep()     // 分享 STRM「转存这份」：整理进库的收掉对应 STRM（sharestrmxfer.go）
			h.acctLibSyncTick(now)     // 附加账号的库隔一段时间补一次只同步它们的全量，给增量兜底（acctlibs.go / incracct.go）
			h.embyLibDefaultsTick(now) // Emby 新建库自动套默认配置（embylibdefaultstick.go，P5 二期）

			if cron := h.loadFullCron(); cron != "" && CronMatch(cron, now) {
				h.runScheduledFullSync()
				continue
			}

			if cron := h.loadIncrCron(); cron != "" && CronMatch(cron, now) {
				h.runScheduledTick()
			}

			// VICETK：同步媒体库一条龙（vicetkpipeline.go）——独立 cron，与整理互不影响
			if pc := h.loadPipelineCfg(); pc.Enabled && pc.Cron != "" && CronMatch(pc.Cron, now) {
				h.runScheduledPipeline()
			}
		}
	}()
	h.startIncrPoller()
	log.Println("[调度] 调度器已启动（cron 触发 自动整理 / 全量同步）")
}

// startIncrPoller 增量独立轮询。
//
// 从整理的 cron 里拆出来：改造后一轮增量只要 1~2 个请求，
// 挂在最细 1 分钟、默认 10 分钟的 cron 上纯属浪费实时性。
// 间隔每轮重读，改配置不必重启
func (h *Handler) startIncrPoller() {
	if h.loadIncrInterval() > 0 {
		log.Printf("[调度] 增量轮询已启动（每 %v 一轮）", h.loadIncrInterval())
	}
	go func() {
		for {
			wait := h.loadIncrInterval()
			if wait <= 0 {
				wait = time.Minute // 关闭状态下也每分钟回来看一眼配置改没改
			}
			select {
			case <-time.After(wait):
			case <-stopCh:
				return
			}
			// Strm 管理模块禁用：跳过监控网盘目录（VICETK 2026-12-02）。
			// 本地目录的监控（监控上传）不受影响
			if h.loadIncrInterval() > 0 && !h.strmModuleDisabled() {
				h.runIncrPollTick()
			}
		}
	}()
}

// runIncrPollTick 一轮独立增量。
//
// ⚠️ 这里不 beginTask：30 秒一次的 beginTask 会让前端「当前任务」闪个不停，
// 还会把运行历史刷满。后台轮询的可见性交给状态页，不占用「当前任务」这个位置。
// 但锁还是要拿——手动触发时才能正确地报「任务进行中」
func (h *Handler) runIncrPollTick() {
	p := h.incrParamsFromConfig()
	if p.Cid == "" || p.Cid == "0" {
		return // 未配置媒体库
	}
	// TryLockPolite：**有人在排队就主动不抢**。
	// 没有这道礼让，增量会在整理刚放开锁的瞬间又把锁抢回去
	// （整理 60 秒才回来一次、转存守望者 5 分钟一次，抢不过 30 秒一轮的增量），
	// 登记的让路就白做了
	if !taskMu.TryLockPolite("增量轮询") {
		vlog("[增量轮询] 暂缓本轮检查：%s 正在占用同步资源；下轮自动再检查", taskMu.Describe())
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[轮询] ✗ 增量 panic 已恢复: %v", r)
		}
		taskMu.Unlock()
	}()
	// 结果由增量自己按轮次号打账单（见 incrtrace.go）：
	// 这里再打一行摘要就是同一轮内容出现两遍，排查时反而更难分清轮次
	if _, err := h.executeIncrementalSync(p); err != nil {
		log.Printf("[轮询] 增量同步失败: %v", err)
	}
	// 别的账号的库：各自的生活事件，同一把锁里接着跑（每个账号 60 秒一轮，incracct.go）
	if mediaRootProblem() == "" {
		h.runAcctIncrRounds(p)
	}
	// 任务队列据此判断增量是不是被饿着了（见 taskqueue.go waitIncrWindow）
	markIncrRun()
}

// runScheduledFullSync 定时全量同步 → 入任务队列（后台优先级，DedupeKey=full）。
// 只标记失效 STRM 不删除——定时任务没人盯着，误判一次就是真丢文件，
// 清理仍然只能由用户在 Strm 管理页确认后触发
func (h *Handler) runScheduledFullSync() {
	p := h.fullParamsFromConfig()
	if p.Cid == "" || p.Cid == "0" {
		log.Printf("[定时] ○ 全量同步已开启定时，但未配置媒体库 cid，本轮跳过")
		return
	}
	if _, err := enqueueJob(h.DB, jobSpec{Kind: "full", Title: "定时全量同步", DedupeKey: "full",
		Source: "cron", Priority: jobPriorityBackground, Params: jobParams{Sync: &syncJobParams{
			Cid: p.Cid, LocalPath: p.LocalPath, VideoExt: p.VideoExt, ImageExt: p.ImageExt, DataExt: p.DataExt, Mode: p.Mode,
		}}}); err != nil {
		log.Printf("[定时] ✗ 定时全量同步入队失败: %v", err)
	}
}

// runScheduledTick 定时整理 → 入任务队列（后台优先级，DedupeKey=organize，与手动整理合并）。
//
// 此前在这里等 90 秒拿锁，等不到就置位 organizeMissed、每分钟补跑一次。入队之后
// 不会再「错过」：锁被占着就在队列里等，同一时刻最多排一个整理，手动点的整理并进同一个任务。
// 执行体见 taskjobsync.go 的 execOrganizeJob（Scheduled：独立增量轮询关着时顺带跑一轮增量；
// 空转的轮次跑完不留记录）
func (h *Handler) runScheduledTick() {
	if _, err := enqueueJob(h.DB, jobSpec{Kind: "organize", Title: "定时整理", DedupeKey: "organize",
		Source: "cron", Priority: jobPriorityBackground, Params: jobParams{Scheduled: true}}); err != nil {
		log.Printf("[定时] ✗ 定时整理入队失败: %v", err)
	}
}

// pruneSyncEvents 清理 30 天前已应用的生活事件（每日一次）。
// 事件表只增不减，长期运行会无限膨胀拖慢去重查询
var lastPruneDay string

func (h *Handler) pruneSyncEvents() {
	today := time.Now().Format("2006-01-02")
	if lastPruneDay == today {
		return
	}
	lastPruneDay = today
	res := h.DB.Where("status = ? AND created_at < ?", "applied", time.Now().AddDate(0, 0, -30)).Delete(&model.SyncEvent{})
	if res.Error == nil && res.RowsAffected > 0 {
		log.Printf("[系统] ○ 清理 %d 条 30 天前的已应用事件", res.RowsAffected)
	}
	// 卡死的 pending 事件：某个网盘目录持续读不出来时，增量会整轮放弃
	// （DirsSkipped>0 不标记），这批事件就每 10 分钟被重放一次、永不落地。
	// 超过 7 天直接判死：生活事件窗口早过了，真缺的内容只有全量整库差集能补回来
	stuck := h.DB.Model(&model.SyncEvent{}).
		Where("status = ? AND created_at < ?", "pending", time.Now().AddDate(0, 0, -7)).
		Updates(map[string]interface{}{"status": "applied", "applied_at": time.Now()})
	if stuck.Error == nil && stuck.RowsAffected > 0 {
		log.Printf("[系统] ⚠ 有 %d 条网盘变动积压超过 7 天始终没能处理完，已停止重试。"+
			"如果发现媒体库缺内容，到「Strm 管理 → 全量同步」跑一次整库扫描即可补齐", stuck.RowsAffected)
	}
	pruneEventSuppress()
	pruneOrganizeRecords()
	pruneTaskJobs()
	pruneDownloadLinks()
	pruneDeepDeleteRecords()
}

// nextCronTime 计算给定时刻之后下一次 cron 触发时间
// 逐分钟扫描（最多扫描一年，约 52.6 万次，毫秒级完成）
func nextCronTime(expr string, after time.Time) time.Time {
	// 从下一分钟开始（对齐分钟）
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(1, 0, 0) // 最多扫描一年
	for t.Before(limit) {
		if CronMatch(expr, t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{} // 未找到
}
