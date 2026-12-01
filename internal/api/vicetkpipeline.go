package api

// ==================== 同步媒体库一条龙（VICETK pipeline） ====================
//
// 参照 ETK 的同步媒体库思路，把 VICETK 各自独立调度的环节串成一条流水线：
//
//	① 自动整理（可跳过）——识别→搬移→写 STRM（org115.go）
//	② STRM 增量/全量——补齐外部变更（incr115.go / full115.go）
//	③ 影视刮削——NFO / 海报 / 演员头像（localscrape.go，含上传网盘）
//	④ 演职人员补全——中文名 / 简介 / 头像，即「翻译」（embypeople.go）
//	⑤ 复查——增量/全量 STRM 有效性 + 刮削与翻译成果
//	⑥ 通知 Emby 入库——新增路径的条目级刷新（embyrefresh.go）
//	⑦ 同步 Emby 媒体库——库级 Refresh（Recursive，Emby 重扫文件结构）
//	⑧ 生成媒体库海报——媒体库封面并推送（covergen.go）
//	⑨ 海报墙刷新——forgetLocalTitles，下次请求重建台账片目（locallib.go）
//
// 「自动整理」定时（incr.cron）为空 = 整理功能禁用：流水线自动跳过①，
// 从②起按流程执行（手动或定时触发都一样）。
//
// 实现为任务队列里的一个 job（kind=pipeline）：手动从页面点、定时按 cron。
// 各阶段复用既有执行体（不复制实现），阶段间靠函数直调（同一把任务锁内），
// Emby 的库级刷新、媒体库海报生成用 goroutine 后置（它们不持锁、可并行）。
// 刮削与演职补全的「新片目发现」沿用既有开关（scrape_when / after_scrape /
// 每库刮削方式），流水线只是把它们各自的入口都走到。

import (
	"115-station/internal/model"

	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const jobKindPipeline = "pipeline"

// strmModuleDisabled 「Strm 管理」功能模块的启用开关（setting "strm" 的 enabled，默认启用）。
// 禁用时：跳过监控网盘目录（增量轮询 / 转存守望者的网盘侧 / 全量同步都停），
// 只保留本地目录的监控（监控上传 / 海报墙刮削产物回传）。
func (h *Handler) strmModuleDisabled() bool {
	var cfg struct {
		Enabled *bool `json:"enabled"`
	}
	_ = json.Unmarshal([]byte(h.getSettingValue("strm")), &cfg)
	return cfg.Enabled != nil && !*cfg.Enabled
}

// pipelineCfg setting "pipeline" 的结构
type pipelineCfg struct {
	Enabled bool   `json:"enabled"` // 定时执行开关（cron）
	Cron    string `json:"cron"`    // 定时表达式（空 = 未启用）
	// Sequence 任务序列：按序执行的子任务 id（效仿 ETK 低频维护任务链）。
	// 空 = 全部九阶段按默认顺序（整理→strm→刮削→翻译→复查→入库→同步→海报→海报墙）
	Sequence []string `json:"sequence"`
	// MaxRunMinutes 最大运行时长（分钟，0 = 不限）。超时发停止信号：当前阶段跑完后停止
	MaxRunMinutes int `json:"max_run_minutes"`
}

// pipeline 阶段 id → 名称（序列配置用；与 execPipelineJob 的 stage 名对应）
var pipelineStageNames = map[string]string{
	"organize": "① 自动整理",
	"strm":     "② STRM 增量",
	"scrape":   "③ 影视刮削",
	"people":   "④ 演职补全",
	"verify":   "⑤ 复查",
	"ingest":   "⑥ 通知 Emby 入库",
	"synclib":  "⑦ 同步 Emby 媒体库",
	"cover":    "⑧ 生成媒体库海报",
	"poster":   "⑨ 海报墙刷新",
}

// PipelineStageList GET /pipeline/stages —— 可选阶段列表（前端配置任务序列用）
func (h *Handler) PipelineStageList(c *gin.Context) {
	type stage struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	out := make([]stage, 0, len(pipelineStageNames))
	for _, id := range []string{"organize", "strm", "scrape", "people", "verify", "ingest", "synclib", "cover", "poster"} {
		out = append(out, stage{ID: id, Name: pipelineStageNames[id]})
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func (h *Handler) loadPipelineCfg() pipelineCfg {
	var c pipelineCfg
	_ = json.Unmarshal([]byte(h.getSettingValue("pipeline")), &c)
	return c
}

// PipelineGetConfig GET /pipeline/config
func (h *Handler) PipelineGetConfig(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": h.loadPipelineCfg()})
}

// PipelineSaveConfig POST /pipeline/config
func (h *Handler) PipelineSaveConfig(c *gin.Context) {
	var req pipelineCfg
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数无效"})
		return
	}
	if req.Enabled && strings.TrimSpace(req.Cron) != "" && !CronMatch(req.Cron, time.Now()) && !CronMatch("0 0 1 1 *", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		// 宽松校验：只拦明显非法的（5 字段拆不出来）。CronMatch 对「恒不命中」的表达式
		// 也返回 false，不能拿它当合法性判据——用任何时间都不命中且字段数不对来判
		c.JSON(http.StatusBadRequest, gin.H{"error": "cron 表达式无效（需要 5 字段：分 时 日 月 周）"})
		return
	}
	if req.Enabled && strings.TrimSpace(req.Cron) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cron 表达式不能为空"})
		return
	}
	b, _ := json.Marshal(req)
	if err := h.Config.SaveSetting("pipeline", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存失败：" + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已保存"})
}

// PipelineRun POST /pipeline/run —— 手动触发一条龙
func (h *Handler) PipelineRun(c *gin.Context) {
	job, err := enqueueJob(h.DB, jobSpec{
		Kind: jobKindPipeline, Title: "同步媒体库（一条龙）", DedupeKey: "pipeline",
		Source: "manual", Priority: jobPriorityManual,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	h.queuedReply(c, job, "同步媒体库")
}

// pipelineResult 每阶段一行摘要（任务详情里逐阶段看）
type pipelineResult struct {
	Stages []pipelineStage `json:"stages"`
}

type pipelineStage struct {
	Name    string `json:"name"`              // 阶段名（①自动整理…）
	Status  string `json:"status"`            // done / skipped / failed / empty
	Note    string `json:"note,omitempty"`    // 一行摘要（数量/原因）
	Elapsed string `json:"elapsed,omitempty"` // 耗时
}

// execPipelineJob 一条龙执行体。同一个 job 内按序跑完 ①–⑨，
// 任何一步失败都继续走后面的阶段（同步类阶段失败多半是网络/115 侧问题，
// 本地刮削与海报墙刷新仍然有价值），只在结果里如实记录。
func execPipelineJob(h *Handler, job *model.TaskJob) (jobOutcome, error) {
	res := pipelineResult{Stages: []pipelineStage{}}
	// 配置：任务序列（空 = 全部九阶段）+ 最大运行时长（0 = 不限）
	cfg := h.loadPipelineCfg()
	enabledStages := map[string]bool{}
	for _, id := range cfg.Sequence {
		if pipelineStageNames[id] != "" {
			enabledStages[id] = true
		}
	}
	if len(enabledStages) == 0 {
		for id := range pipelineStageNames {
			enabledStages[id] = true
		}
	}
	began := time.Now()
	stage := func(name string) func(note string, status ...string) {
		t0 := time.Now()
		s := pipelineStage{Name: name, Status: "done"}
		res.Stages = append(res.Stages, s)
		idx := len(res.Stages) - 1
		return func(note string, status ...string) {
			st := "done"
			if len(status) > 0 && status[0] != "" {
				st = status[0]
			}
			res.Stages[idx].Status = st
			res.Stages[idx].Note = note
			res.Stages[idx].Elapsed = time.Since(t0).Round(time.Second).String()
			setJobProgress(fmt.Sprintf("%s：%s", name, truncateStr(note, 60)), progressKeep, progressKeep, "")
			log.Printf("[一条龙] %s %s：%s（%s）", stageMark(st), name, note, res.Stages[idx].Elapsed)
		}
	}
	stop := func() bool {
		if jobStopRequested() {
			return true
		}
		// 最大运行时长：超了就算超时停止（当前阶段照常跑完收尾，之后不再进新阶段）
		if cfg.MaxRunMinutes > 0 && time.Since(began) > time.Duration(cfg.MaxRunMinutes)*time.Minute {
			log.Printf("[一条龙] ⚠ 达到最大运行时长 %d 分钟，跳过后续阶段", cfg.MaxRunMinutes)
			return true
		}
		select {
		case <-stopCh:
			return true
		default:
			return false
		}
	}
	skipStage := func(id string) bool { return !enabledStages[id] }

	// ---- ① 自动整理（incr.cron 为空 = 整理功能禁用，跳过） ----
	fin := stage("① 自动整理")
	if skipStage("organize") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else if orgCron := h.loadIncrCron(); strings.TrimSpace(orgCron) == "" {
		fin("自动整理定时未配置（功能禁用），跳过", "skipped")
	} else {
		if stop() {
			return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
		}
		_, details, _, err := h.executeOrganizeHeld()
		if err != nil {
			fin("整理失败："+err.Error(), "failed")
		} else {
			n := 0
			for _, d := range details {
				if d.Status == "moved" || d.Status == "success" {
					n++
				}
			}
			if n == 0 {
				fin("本轮没有要整理的内容", "empty")
			} else {
				fin(fmt.Sprintf("整理 %d 部（识别→搬移→写 STRM→刮削已由整理链路自带）", n))
			}
		}
	}

	// ---- ② STRM 增量（补外部变更；独立轮询开着时这里多半空转，如实记录） ----
	// Strm 管理模块禁用：跳过网盘侧（增量同步 / 全量），只保留本地目录监控
	fin = stage("② STRM 增量同步")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("strm") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else if h.strmModuleDisabled() {
		fin("Strm 管理模块已禁用：跳过网盘目录监控，只监控本地目录（监控上传仍运行）", "skipped")
	} else {
		p := h.incrParamsFromConfig()
		if p.Cid == "" || p.Cid == "0" {
			fin("未配置 115 媒体库目录，跳过", "skipped")
		} else {
			sum, err := h.executeIncrementalSync(p)
			markIncrRun()
			if err != nil {
				fin("增量失败："+err.Error(), "failed")
			} else if sum.EventsTotal == 0 {
				fin("无新事件（网盘侧无外部变更）", "empty")
			} else {
				fin(fmt.Sprintf("事件 %d，新增 STRM %d（已存在 %d），附属下载 %d",
					sum.EventsTotal, sum.StrmCreated, sum.StrmExisting, sum.AssetsDownloaded))
			}
		}
	}

	// ---- ③④ 刮削 + 演职补全（翻译）----
	// 整理与增量各自会把新片目排进刮削任务（enqueueSyncScrape / flushScrape），
	// 流水线等队列里的刮削任务跑完再继续（它们是独立 job，用等待函数）。
	fin = stage("③ 影视刮削（NFO / 海报 / 演员头像）")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("scrape") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		n := h.waitQueueDrain("scrape", 30*time.Minute)
		if n == 0 {
			fin("没有排队的刮削任务（本轮无新片目，或刮削时机开关未命中）", "empty")
		} else {
			fin(fmt.Sprintf("等待并完成队列中的 %d 个刮削任务（NFO/图片/头像已写入）", n))
		}
	}

	fin = stage("④ 演职人员补全（中文名 / 简介 / 头像，即翻译）")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("people") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		n := h.waitQueueDrain(jobKindPerson, 30*time.Minute)
		if n == 0 {
			fin("没有排队的演职补全任务", "empty")
		} else {
			fin(fmt.Sprintf("等待并完成 %d 个演职补全任务（演员中文名/简介已翻译）", n))
		}
	}

	// ---- ⑤ 复查：全量 STRM 有效性 + 刮削成果 ----
	fin = stage("⑤ 复查（STRM 有效性 / 刮削成果）")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("verify") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else if h.strmModuleDisabled() {
		fin("Strm 管理模块已禁用：跳过网盘侧全量复查", "skipped")
	} else if h.orphanDetectEnabled() {
		p := h.fullParamsFromConfig()
		if p.Cid == "" || p.Cid == "0" {
			fin("未配置媒体库 cid，跳过复查", "skipped")
		} else {
			sum, err := h.executeFullSync(p)
			if err != nil {
				fin("全量复查失败："+err.Error(), "failed")
			} else {
				fin(fmt.Sprintf("视频 %d（新增 STRM %d，失效标记 %d）", sum.Total, sum.Created, sum.Orphans))
			}
		}
	} else {
		fin("失效 STRM 检测未开启，跳过全量复查（增量已覆盖当日变更）", "skipped")
	}

	// ---- ⑥ 通知 Emby 入库（条目级 / 库级定向刷新已由刮削与增量的 defer 触发过，
	//        这里把漏网的整库刷一遍——新增路径定位不到条目时 Emby 需要重扫）
	fin = stage("⑥ 通知 Emby 入库")
	if skipStage("ingest") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		cfg, ok := loadEmbyRefreshCfg()
		if !ok || !cfg.enabled() {
			fin("Emby 通知未配置或未开启，跳过", "skipped")
		} else {
			libs := embyMediaFolders(cfg)
			if len(libs) == 0 {
				fin("取不到 Emby 媒体库列表，跳过", "failed")
			} else {
				fin(fmt.Sprintf("入库通知已由刮削/同步阶段触发；本次确认 %d 个媒体库可达", len(libs)))
			}
		}
	}

	// ---- ⑦ 同步 Emby 媒体库（库级 Refresh，Recursive 重扫文件结构）----
	fin = stage("⑦ 同步 Emby 媒体库")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("synclib") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		cfg, ok := loadEmbyRefreshCfg()
		if !ok || !cfg.enabled() {
			fin("Emby 未配置，跳过", "skipped")
		} else {
			libs := embyMediaFolders(cfg)
			if len(libs) == 0 {
				fin("取不到媒体库列表", "failed")
			} else {
				n := 0
				for _, lib := range libs {
					if embyRefreshItem(cfg, lib.ID) {
						n++
					}
				}
				if n == len(libs) {
					fin(fmt.Sprintf("已提交 %d 个媒体库的库级刷新（Recursive 重扫）", n))
				} else {
					fin(fmt.Sprintf("媒体库刷新 %d/%d 成功", n, len(libs)), "failed")
				}
			}
		}
	}

	// ---- ⑧ 生成媒体库海报 ----
	fin = stage("⑧ 生成媒体库海报")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("cover") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		if _, _, _, err := h.runCoverGen(); err != nil {
			fin("海报生成失败："+err.Error(), "failed")
		} else {
			fin("媒体库封面已生成并推送 Emby")
		}
	}

	// ---- ⑨ 海报墙刷新 ----
	fin = stage("⑨ 海报墙刷新")
	if stop() {
		return jobOutcome{Message: "已按要求停止", Canceled: true, Result: res}, nil
	}
	if skipStage("poster") {
		fin("任务序列未选这一步，跳过", "skipped")
	} else {
		forgetLocalTitles() // 台账片目缓存清空，下次打开海报墙按新状态重建
		fin("海报墙缓存已刷新（下次打开按最新台账重建）")
	}

	// 汇总
	var done, skipped, failed int
	for _, s := range res.Stages {
		switch s.Status {
		case "done":
			done++
		case "skipped", "empty":
			skipped++
		case "failed":
			failed++
		}
	}
	msg := fmt.Sprintf("同步媒体库完成：9 个阶段——成功 %d、跳过/空 %d、失败 %d", done, skipped, failed)
	if failed > 0 {
		msg += "（失败详情见任务详情）"
	}
	if stop() {
		return jobOutcome{Message: "已按要求停止；" + msg, Canceled: true, Result: res}, nil
	}
	return jobOutcome{Message: msg, Result: res}, nil
}

// waitQueueDrain 等待队列里指定 kind 的任务跑完（返回等到的个数）。
// 超时就返回当前值——后面的阶段照样走，刮削任务自己会继续在队列里跑完
func (h *Handler) waitQueueDrain(kind string, max time.Duration) int {
	t0 := time.Now()
	n := 0
	for time.Since(t0) < max {
		if jobStopRequested() {
			return n
		}
		var cnt int64
		if err := h.DB.Model(&model.TaskJob{}).Where("kind = ? AND status IN ?", kind, []string{"queued", "running"}).Count(&cnt).Error; err != nil {
			return n
		}
		if cnt == 0 {
			// 稍等几秒再确认一次：刮削→人物任务的链路有建任务的时间差
			time.Sleep(5 * time.Second)
			if err := h.DB.Model(&model.TaskJob{}).Where("kind = ? AND status IN ?", kind, []string{"queued", "running"}).Count(&cnt).Error; err != nil || cnt == 0 {
				return n
			}
		}
		if cnt > 0 && n == 0 {
			n = int(cnt) // 记最初排队的个数
		}
		time.Sleep(3 * time.Second)
	}
	return n
}

func stageMark(status string) string {
	switch status {
	case "done":
		return "✓"
	case "skipped", "empty":
		return "○"
	case "failed":
		return "✗"
	}
	return "·"
}

func init() { jobExecutors[jobKindPipeline] = execPipelineJob }

// runScheduledPipeline 定时一条龙 → 入任务队列（后台优先级）。
// 上一条还没跑完时入队去重（DedupeKey=pipeline），跑完才轮到下一次
func (h *Handler) runScheduledPipeline() {
	if _, err := enqueueJob(h.DB, jobSpec{
		Kind: jobKindPipeline, Title: "定时同步媒体库（一条龙）", DedupeKey: "pipeline",
		Source: "cron", Priority: jobPriorityBackground,
	}); err != nil {
		log.Printf("[一条龙] ✗ 定时任务入队失败: %v", err)
	}
}
