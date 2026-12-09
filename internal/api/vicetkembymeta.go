package api

// ==================== 同步媒体数据（Emby → VICETK 库内文本元数据） ====================
//
// 把 Emby 已入库影片 / 剧集的**文本元数据**（编号、标题、年份、类型、演职人员、简介、
// 评分、时长、路径）分页拉回来落 EmbyMeta 表。图片和媒体文件**不**下载到本地——
// 只记「有没有」（HasPoster / HasBackdrop），前端展示仍走 /embyimg 实时取。
//
// 落库之后：
//   - 海报墙直接读库（localEmbyStats 的替代/兜底），不再每次打开都去 Emby 拉全库快照
//   - 「无编号」的片目从 EmbyMeta.TmdbID 补上（Emby 认出了编号、本地目录名没带的）
//   - 元数据补全（metafill）按 EmbyMeta 找「Emby 里缺什么」的片目，对账范围从
//     打开页面时拉快照变成读库，效率高得多
//   - 媒体库统计 / 自动整理确认可以直接查库
//
// 任务形态：kind=embymeta（任务队列），手动从「任务中心 → 手动任务 → 同步媒体数据」触发；
// 一条龙（vicetkpipeline.go）也把它排进阶段。同步是**增量覆盖**：每次全量拉一遍
//（条目总量几百几千，一页 500 条只要几个请求），按 ItemID 覆写；Emby 里已删的条目
// 在库里清掉（以最后一次同步的 ItemID 集合为准，不基于路径猜）。

import (
	"115-station/internal/model"

	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const jobKindEmbyMeta = "embymeta"

// embymetaCfg setting "embymeta" 的结构
type embymetaCfg struct {
	Enabled bool `json:"enabled"` // 是否自动同步（挂在一条龙/定时里）
}

func (h *Handler) loadEmbyMetaCfg() embymetaCfg {
	var c embymetaCfg
	_ = json.Unmarshal([]byte(h.getSettingValue("embymeta")), &c)
	return c
}

// EmbyMetaRun POST /embymeta/run —— 手动触发同步
func (h *Handler) EmbyMetaRun(c *gin.Context) {
	job, err := enqueueJob(h.DB, jobSpec{
		Kind: jobKindEmbyMeta, Title: "同步媒体数据（Emby → 库内）", DedupeKey: "embymeta",
		Source: "manual", Priority: jobPriorityManual,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	h.queuedReply(c, job, "同步媒体数据")
}

// EmbyMetaStatus GET /embymeta/status —— 库内元数据的统计（海报墙 / 统计页用）
func (h *Handler) EmbyMetaStatus(c *gin.Context) {
	var total, movies, tvs, noTmdb int64
	h.DB.Model(&model.EmbyMeta{}).Count(&total)
	h.DB.Model(&model.EmbyMeta{}).Where("type = ?", "movie").Count(&movies)
	h.DB.Model(&model.EmbyMeta{}).Where("type = ?", "tv").Count(&tvs)
	h.DB.Model(&model.EmbyMeta{}).Where("tmdb_id = ''").Count(&noTmdb)
	var last model.EmbyMeta
	h.DB.Order("synced_at DESC").First(&last)
	lastAt := ""
	if last.ItemID != "" {
		lastAt = last.SyncedAt.Format("2006-01-02 15:04")
	}
	c.JSON(http.StatusOK, gin.H{
		"total": total, "movies": movies, "tvs": tvs, "no_tmdb": noTmdb, "last_sync": lastAt,
	})
}

// embymetaItem 拉条目的精简结构（只要文本字段）
type embymetaItem struct {
	ID                string            `json:"Id"`
	Name              string            `json:"Name"`
	Type              string            `json:"Type"`
	Path              string            `json:"Path"`
	ProductionYear    int               `json:"ProductionYear"`
	Genres            []string          `json:"Genres"`
	Overview          string            `json:"Overview"`
	CommunityRating   float64           `json:"CommunityRating"`
	RunTimeTicks      int64             `json:"RunTimeTicks"`
	ProviderIds       map[string]string `json:"ProviderIds"`
	People            []embyPersonRef   `json:"People"`
	ImageTags         map[string]string `json:"ImageTags"`
	BackdropImageTags []string          `json:"BackdropImageTags"`
}

// execEmbyMetaJob 同步媒体数据执行体
func execEmbyMetaJob(h *Handler, job *model.TaskJob) (jobOutcome, error) {
	cfg, ok := loadEmbyRefreshCfg()
	if !ok || !cfg.enabled() {
		return jobOutcome{}, fmt.Errorf("Emby 未配置或未开启，请到「系统配置 → Emby」填写")
	}
	setJobProgress("同步媒体数据：分页读取 Emby 条目…", 0, 0, "")
	began := time.Now()

	// 分页拉 Movie + Series（片目级），带全文本字段
	var all []embymetaItem
	total := 0
	for start := 0; ; start += 500 {
		if jobStopRequested() {
			return jobOutcome{Message: "已按要求停止", Canceled: true}, nil
		}
		q := url.Values{
			"Recursive": {"true"}, "IncludeItemTypes": {"Movie,Series"},
			"Fields":                 {"ProviderIds,People,Path,Genres,Overview,CommunityRating,RunTimeTicks,ProductionYear"},
			"SortBy":                 {"DateCreated,SortName"},
			"SortOrder":              {"Ascending"},
			"StartIndex":             {strconv.Itoa(start)},
			"Limit":                  {"500"},
			"EnableTotalRecordCount": {"true"},
			"EnableImageTypes":       {"Primary,Backdrop"},
			"ImageTypeLimit":         {"1"},
			"EnableUserData":         {"false"},
		}
		var page struct {
			Items []embymetaItem `json:"Items"`
			Total int            `json:"TotalRecordCount"`
		}
		if err := embyGetJSON(cfg.ServerURL, cfg.APIKey, "/Items", q, &page); err != nil {
			return jobOutcome{}, fmt.Errorf("读取 Emby 条目失败: %w", err)
		}
		if total == 0 {
			total = page.Total
		}
		all = append(all, page.Items...)
		setJobProgress(fmt.Sprintf("同步媒体数据：已读 %d/%d 条", len(all), total), progressKeep, progressKeep, "")
		if len(page.Items) < 500 {
			break
		}
	}

	// 台账片目（对 LocalKey 用）：路径换本地 → 归片目
	root := localMediaRoot()
	ledger := posterLedgerTitles(false)
	rootSlash := strings.TrimRight(filepath.ToSlash(root), "/")
	type itemKey struct {
		it  embymetaItem
		key string
	}
	items := make([]itemKey, 0, len(all))
	for _, it := range all {
		local := embyPathToLocal(cfg.PathMapping, it.Path)
		key := localEmbyTitleKeyOf(local, rootSlash, ledger, it.Type == "Series")
		items = append(items, itemKey{it, key})
	}

	// 落库（按 ItemID 覆写；条目级 upsert，一次事务提交）
	rows := make([]model.EmbyMeta, 0, len(items))
	now := time.Now()
	for _, x := range items {
		it := x.it
		typ := "movie"
		if it.Type == "Series" {
			typ = "tv"
		}
		genres, _ := json.Marshal(it.Genres)
		people, _ := json.Marshal(it.People)
		rows = append(rows, model.EmbyMeta{
			ItemID:          it.ID,
			Type:            typ,
			Name:            it.Name,
			TmdbID:          providerID(it.ProviderIds, "Tmdb"),
			ImdbID:          providerID(it.ProviderIds, "Imdb"),
			Year:            it.ProductionYear,
			GenresJSON:      string(genres),
			PeopleJSON:      string(people),
			Overview:        it.Overview,
			Path:            it.Path,
			LocalKey:        x.key,
			CommunityRating: it.CommunityRating,
			RuntimeMin:      int(it.RunTimeTicks / 600_000_000),
			HasPoster:       it.ImageTags["Primary"] != "",
			HasBackdrop:     len(it.BackdropImageTags) > 0,
			SyncedAt:        now,
		})
	}
	if err := h.DB.Transaction(func(tx *gorm.DB) error {
		// Emby 里已不存在的条目清掉（以这次拉到的 ItemID 为准）
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ItemID)
		}
		if err := tx.Where("item_id NOT IN ?", ids).Delete(&model.EmbyMeta{}).Error; err != nil {
			return err
		}
		for i := range rows {
			if err := tx.Save(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return jobOutcome{}, fmt.Errorf("落库失败: %w", err)
	}

	// 同步数据提交后再排补全，避免修复任务读取到半份快照。
	audited, follow := h.auditSyncedMedia(all, cfg, job)
	// 统计
	var noTmdb, matched int
	for _, x := range items {
		if providerID(x.it.ProviderIds, "Tmdb") == "" {
			noTmdb++
		}
		if x.key != "" {
			matched++
		}
	}
	msg := fmt.Sprintf("同步媒体数据完成：影片/剧集 %d 条（对上台账片目 %d 个，无 TMDB 编号 %d 个），用时 %s",
		len(rows), matched, noTmdb, time.Since(began).Round(time.Second))
	log.Printf("[同步媒体数据] ■ %s", msg)
	return jobOutcome{Message: msg, Result: gin.H{"total": len(rows), "matched": matched, "no_tmdb": noTmdb, "audit_lacking": audited, "follow_jobs": follow}}, nil
}

// auditRepairActive 检查补刮及其后续人物任务，避免刷新中间态触发重复补修。
func (h *Handler) auditRepairActive(raw string) bool {
	var ids []uint
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return false
	}
	seen := map[uint]bool{}
	for len(ids) > 0 {
		id := ids[0]
		ids = ids[1:]
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		var job model.TaskJob
		if err := h.DB.First(&job, id).Error; err != nil {
			continue
		}
		if job.Status == "queued" || job.Status == "running" {
			return true
		}
		var result struct {
			FollowJobs []uint `json:"follow_jobs"`
		}
		if json.Unmarshal([]byte(job.Result), &result) == nil {
			ids = append(ids, result.FollowJobs...)
		}
	}
	return false
}

// auditSyncedMedia 每次按实际内容复核；parent=nil 仅回读结算，不再排任务。
func (h *Handler) auditSyncedMedia(items []embymetaItem, ecfg embyRefreshCfg, parent *model.TaskJob) (int, []uint) {
	return h.auditSyncedMediaWithCfg(items, ecfg, parent, h.loadPersonFillCfg())
}

func (h *Handler) auditSyncedMediaWithCfg(items []embymetaItem, ecfg embyRefreshCfg, parent *model.TaskJob, cfg personFillCfg) (int, []uint) {
	policy := loadLibScrapePolicy()
	root := localMediaRoot()
	ledger := posterLedgerTitles(false)
	rootSlash := strings.TrimRight(filepath.ToSlash(root), "/")
	var keys []string
	selected := map[string]string{}
	var targets []personTarget
	var jobs []uint
	lacking := 0
	now := time.Now()
	for _, it := range items {
		if parent != nil && jobStopRequested() {
			break
		}
		localVersion := filepath.FromSlash(embyPathToLocal(ecfg.PathMapping, it.Path))
		if it.Type != "Series" {
			localVersion = filepath.Dir(localVersion)
		}
		titleKey := localEmbyTitleKeyOf(filepath.FromSlash(embyPathToLocal(ecfg.PathMapping, it.Path)), rootSlash, ledger, it.Type == "Series")
		fingerprint := auditFingerprint("sync-v3", ecfg.ServerURL, root, it, auditPeopleConfig(cfg), titleKey, policy.of(titleKey), auditDirectoryVersion(localVersion))
		var previous model.MediaAudit
		if parent != nil && h.DB.Where("key = ?", "sync:"+it.ID).First(&previous).Error == nil && auditVerified(previous, fingerprint) {
			continue
		}
		issues := append([]string{}, peopleAuditIssues(it.People, cfg, true)...)
		if strings.TrimSpace(it.Overview) == "" {
			issues = append(issues, "缺简介")
		}
		if len(it.Genres) == 0 {
			issues = append(issues, "缺题材")
		}
		if it.ProductionYear == 0 {
			issues = append(issues, "缺年份")
		}
		if providerID(it.ProviderIds, "Tmdb") == "" {
			issues = append(issues, "缺TMDB编号")
		}
		local := filepath.FromSlash(embyPathToLocal(ecfg.PathMapping, it.Path))
		dir := local
		if it.Type != "Series" {
			dir = filepath.Dir(local)
		}
		rel := localRelOrEmpty(root, dir)
		canRepair := titleKey != "" && policy.of(titleKey) == libScrapeAuto
		if rel != "" && rel != "." {
			entries, err := os.ReadDir(dir)
			if err != nil {
				issues = append(issues, "本地目录不可读")
				canRepair = false
			} else {
				poster, backdrop := false, false
				stem := strings.ToLower(strings.TrimSuffix(filepath.Base(local), filepath.Ext(local)))
				solo := isSoloTitleKey(titleKey)
				for _, e := range entries {
					if e.IsDir() {
						continue
					}
					name := strings.ToLower(e.Name())
					ext := filepath.Ext(name)
					if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
						continue
					}
					if st, err := e.Info(); err != nil || st.Size() == 0 {
						continue
					}
					base := strings.TrimSuffix(name, ext)
					if solo {
						poster = poster || base == stem+"-poster"
						backdrop = backdrop || base == stem+"-fanart" || base == stem+"-backdrop"
					} else {
						poster = poster || base == "poster" || base == "folder" || strings.HasSuffix(base, "-poster")
						backdrop = backdrop || base == "fanart" || base == "backdrop" || strings.HasSuffix(base, "-fanart")
					}
				}
				if !poster {
					issues = append(issues, "目录缺海报")
				}
				if !backdrop {
					issues = append(issues, "目录缺背景图")
				}
			}
		} else {
			issues = append(issues, "本地路径未映射")
			canRepair = false
		}
		row := model.MediaAudit{Fingerprint: fingerprint, Key: "sync:" + it.ID, Scope: "sync", ItemID: it.ID, Name: it.Name, CheckedAt: now, State: "verified"}
		data, _ := json.Marshal(issues)
		row.Issues = string(data)
		var prev model.MediaAudit
		h.DB.Where("key = ?", row.Key).First(&prev)
		row.TriedAt, row.Jobs = prev.TriedAt, prev.Jobs
		if len(issues) > 0 {
			lacking++
			row.State = "pending"
			active := h.auditRepairActive(prev.Jobs)
			if parent != nil && active {
				row.State = "queued"
			}
			if parent != nil && canRepair && !active && (prev.Issues != row.Issues || now.Sub(prev.TriedAt) >= 24*time.Hour) && len(keys) < h.loadMetaFillCfg().MaxTitles {
				keys = append(keys, titleKey)
				selected[it.ID] = titleKey
				kind := "movie"
				if it.Type == "Series" {
					kind = "tv"
				}
				id, _ := strconv.Atoi(providerID(it.ProviderIds, "Tmdb"))
				if id > 0 {
					targets = append(targets, personTarget{Kind: kind, TmdbID: id, Title: it.Name})
				}
			}
		}
		if err := h.DB.Save(&row).Error; err != nil {
			log.Printf("[同步媒体复核] 记账失败: %v", err)
		}
	}
	if len(keys) > 0 {
		sc := loadScrapeCfg()
		opts := sc.opts()
		opts.Force, opts.Upload, opts.Probe = false, false, false
		opts.WriteNFO, opts.WriteImages = true, true
		j, err := enqueueJob(h.DB, jobSpec{Kind: jobKindScrape, Title: "同步媒体复核：补刮缺项", DedupeKey: "embymeta:audit:scrape", Source: parent.Source, Priority: parent.Priority, Params: jobParams{Local: &localScrapeParams{Keys: normalizeTitleKeys(keys), Scrape: opts, Origin: scrapeOriginSync, AuditRepair: true, AuditPeople: targets}}, Merge: func(prev, next jobParams) (jobParams, string) {
			merged, _ := mergeAutoScrape(prev, next)
			return merged, "同步媒体复核：补刮缺项"
		}})
		if err == nil {
			jobs = append(jobs, j.ID)
		} else {
			log.Printf("[同步媒体复核] 补刮入队失败: %v", err)
		}
		if len(jobs) > 0 {
			ids, _ := json.Marshal(jobs)
			for id := range selected {
				if err := h.DB.Model(&model.MediaAudit{}).Where("key = ?", "sync:"+id).Updates(map[string]any{"tried_at": now, "jobs": string(ids), "state": "queued"}).Error; err != nil {
					log.Printf("[同步媒体复核] 入队记账失败: %v", err)
				}
			}
		}
	}
	if parent == nil {
		return lacking, jobs
	}
	// 真实流信息缺项沿用探测器的逐视频判断、次数与24小时退避，剧集不以Series时长判缺。
	probeResult := metaFillResult{}
	h.metaFillProbe(parent, h.loadMetaFillCfg(), root, now, &probeResult)
	jobs = append(jobs, probeResult.FollowJobs...)
	log.Printf("[同步媒体复核] 缺项片目 %d，缺媒体流信息 %d，后续任务 %v", lacking, probeResult.ProbeLack, jobs)
	return lacking, jobs
}

func init() { jobExecutors[jobKindEmbyMeta] = execEmbyMetaJob }
