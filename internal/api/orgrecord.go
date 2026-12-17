package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ==================== 整理记录与重新整理 ====================
//
// 整理干了什么此前只在实时日志里留一行，滚过就没了：识别错了、刮削失败了，
// 用户看不到也改不了。这里把每一次整理动作落成一条记录（失败与未识别同样留痕），
// 并提供「重新整理」——用户搜 TMDB 指定正确条目，按记录里的 fid 原地重做。
//
// 之所以能原地重做：115 的 fid 在移动/改名后不变，所以不管文件此刻在冗余、
// 已存在还是库里的错误目录下，凭 fid 都能直接改名 + 搬到正确位置，
// 不必先搬回待整理再走一遍完整流水线（省两轮写请求，也不会被下一轮定时整理抢跑）。

// organizeRecordKeepDays 记录保留天数（随每日 prune 清理）
const organizeRecordKeepDays = 90

// orgRecordDTO 列表/详情返回体：Files 展开成数组，前端不必再解一层 JSON；
// Link 是这批内容的来源链接（离线/分享提交的才有）
type orgRecordDTO struct {
	model.OrganizeRecord
	FileList []orgRecordFile     `json:"file_list"`
	Link     *model.DownloadLink `json:"link,omitempty"`
	// DupList / DupPicked 同集多份待选的各组与已提交的选择（展开好的 DupGroups / DupChoice，见 orgdup.go）
	DupList   []dupGroup        `json:"dup_list,omitempty"`
	DupPicked map[string]string `json:"dup_picked,omitempty"`
	// WashList 洗版待确认里判输的各个视频（展开好的 WashGroups，见 orgwashask.go）
	WashList []washAskItem `json:"wash_list,omitempty"`
	// LibName 落点在附加媒体库时那个库的目录名（主库为空，界面上不显示）。只查路径缓存，不发请求
	LibName string `json:"lib_name,omitempty"`
	// DeepDeletable 记录里有文件还在媒体库台账里，「深度删除」才有东西可删（与 deepDelRowsForRecord 同口径）。
	// 判输进「已存在」、失败、未识别、待确认的记录文件都不在库里，按钮点下去只会 400，所以不显示
	DeepDeletable bool `json:"deep_deletable"`
}

func toRecordDTO(r model.OrganizeRecord, links map[uint]*model.DownloadLink, inLedger map[string]bool) orgRecordDTO {
	d := orgRecordDTO{OrganizeRecord: r, FileList: unmarshalRecordFiles(r.Files), Link: links[r.LinkID]}
	for _, f := range d.FileList {
		if f.Fid != "" && inLedger[f.Fid] {
			d.DeepDeletable = true
			break
		}
	}
	if r.LibCid != "" {
		if n := libLocalName(r.LibCid); n != "" {
			d.LibName = n
		} else if row, ok := lookupCachedRow(r.LibCid); ok {
			d.LibName = row.Name
		} else {
			d.LibName = "cid " + r.LibCid
		}
	}
	if r.HoldDup {
		d.DupList, d.DupPicked = parseDupGroups(r.DupGroups), parseDupChoice(r.DupChoice)
	}
	if r.HoldWash {
		d.WashList = parseWashItems(r.WashGroups)
	}
	return d
}

// recordDTO 单条记录的返回体（详情、确认、重新整理之后回给前端的那一条）
func (h *Handler) recordDTO(r model.OrganizeRecord) orgRecordDTO {
	recs := []model.OrganizeRecord{r}
	return toRecordDTO(r, recordLinks(h.DB, recs), recordFidsInLedger(h.DB, recs))
}

// recordFidsInLedger 这批记录里哪些 fid 在媒体库台账里。只读台账，零 115 请求
func recordFidsInLedger(db *gorm.DB, recs []model.OrganizeRecord) map[string]bool {
	var fids []string
	for _, r := range recs {
		for _, f := range unmarshalRecordFiles(r.Files) {
			if f.Fid != "" {
				fids = append(fids, f.Fid)
			}
		}
	}
	out := make(map[string]bool)
	for _, batch := range chunkStrings(fids, 400) {
		var hit []string
		db.Model(&model.SyncedFile{}).Where("file_id IN ?", batch).Pluck("file_id", &hit)
		for _, id := range hit {
			out[id] = true
		}
	}
	return out
}

// ListOrganizeRecords GET /organize/records?status=&type=&q=&job_id=&target_dir=&link_id=&page=&size=
func (h *Handler) ListOrganizeRecords(c *gin.Context) {
	q := h.DB.Model(&model.OrganizeRecord{})
	if st := strings.TrimSpace(c.Query("status")); st != "" && st != "all" {
        if st == "manual" {
            q=q.Where("status IN ?",[]string{"awaiting","unrecognized","failed"})
		} else if st == "problem" {
			// 「需要处理」= 失败 + 未识别：用户最常看的就是这一档
			q = q.Where("status IN ?", []string{"failed", "unrecognized"})
		} else if st == "staged" {
			// 「已指定」= 暂存了指定、还没提交到队列的，跨状态
			q = q.Where("pending_tmdb_id > 0")
		} else {
			q = q.Where("status = ?", st)
		}
	}
	if mt := strings.TrimSpace(c.Query("type")); mt == "movie" || mt == "tv" {
		q = q.Where("media_type = ?", mt)
	}
	// 网盘文件页片目「整理记录」跳过来时带 target_dir（库内相对路径）：只看落在这个片目里的记录
	if td := strings.Trim(c.Query("target_dir"), "/"); td != "" {
		q = q.Where(`target_dir = ? OR target_dir LIKE ? ESCAPE ''`, td, likeEscape(td)+"/%")
	}
	// 任务中心「查看这次任务涉及的记录」跳过来时带 job_id
	if jid, _ := strconv.Atoi(c.Query("job_id")); jid > 0 {
		var job model.TaskJob
		if h.DB.First(&job, jid).Error != nil {
			job.ID = uint(jid) // 任务已被清理：仍可按 job_id 列查
		}
		q = jobRecordsScope(q, &job)
	}
	// 订阅详情「整理记录」跳过来时带 link_id：只看这条来源链接认领到的记录
	if lid, _ := strconv.Atoi(c.Query("link_id")); lid > 0 {
		q = q.Where("link_id = ?", lid)
	}
	if kw := strings.TrimSpace(c.Query("q")); kw != "" {
		if id, err := strconv.Atoi(kw); err == nil && id > 0 {
			// 纯数字多半是 TMDB ID；片名里恰好是数字的（《1917》）也照样能按原名搜到
			like := "%" + kw + "%"
			q = q.Where("tmdb_id = ? OR source LIKE ? OR title LIKE ?", id, like, like)
		} else {
			// 也能按来源链接搜：粘一段磁力 hash / 分享码就能找到它下成了哪部片
			like := "%" + kw + "%"
			links := h.DB.Model(&model.DownloadLink{}).Select("id").Where("url LIKE ? OR name LIKE ?", like, like)
			q = q.Where("source LIKE ? OR title LIKE ? OR target_dir LIKE ? OR (link_id <> 0 AND link_id IN (?))",
				like, like, like, links)
		}
	}
	var total int64
	q.Count(&total)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 200 {
		size = 20
	}
	var rows []model.OrganizeRecord
	q.Order("created_at DESC, id DESC").Offset((page - 1) * size).Limit(size).Find(&rows)

	links := recordLinks(h.DB, rows)
	inLedger := recordFidsInLedger(h.DB, rows)
	items := make([]orgRecordDTO, 0, len(rows))
	for _, r := range rows {
		items = append(items, toRecordDTO(r, links, inLedger))
	}
	c.JSON(http.StatusOK, gin.H{"data": items, "total": total, "page": page, "size": size})
}

// GetOrganizeRecord GET /organize/records/:id
func (h *Handler) GetOrganizeRecord(c *gin.Context) {
	var rec model.OrganizeRecord
	if h.DB.First(&rec, c.Param("id")).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "记录不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": h.recordDTO(rec)})
}

// DeleteOrganizeRecord DELETE /organize/records/:id （只删记录，不动任何文件）
func (h *Handler) DeleteOrganizeRecord(c *gin.Context) {
	if err := h.DB.Delete(&model.OrganizeRecord{}, c.Param("id")).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已删除该条记录（网盘与本地文件不受影响）"})
}

// ClearOrganizeRecords POST /organize/records/clear  body: {"status":"all|success|exists|problem"}
func (h *Handler) ClearOrganizeRecords(c *gin.Context) {
	var req struct {
		Status string `json:"status"`
	}
	_ = c.ShouldBindJSON(&req)
	q := h.DB.Session(&gorm.Session{AllowGlobalUpdate: true})
	switch req.Status {
	case "", "all":
	case "problem":
		q = q.Where("status IN ?", []string{"failed", "unrecognized"})
	default:
		q = q.Where("status = ?", req.Status)
	}
	res := q.Delete(&model.OrganizeRecord{})
	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("已清空 %d 条记录", res.RowsAffected), "removed": res.RowsAffected})
}

// pruneOrganizeRecords 清理过期整理记录（随 pruneSyncEvents 每日一次）
func pruneOrganizeRecords() {
	if model.DB == nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -organizeRecordKeepDays)
	res := model.DB.Where("created_at < ?", cutoff).Delete(&model.OrganizeRecord{})
	if res.Error == nil && res.RowsAffected > 0 {
		log.Printf("[系统] ○ 清理 %d 条 %d 天前的整理记录", res.RowsAffected, organizeRecordKeepDays)
	}
}

// dropClaimedFiles 去掉已经出现在更新的整理记录里的文件（newer 是那些记录的 Files 原文），
// 返回留下的与被接手的文件名。纯函数，便于单测
func dropClaimedFiles(files []orgRecordFile, newer []string) ([]orgRecordFile, []string) {
	taken := map[string]bool{}
	for _, raw := range newer {
		for _, f := range unmarshalRecordFiles(raw) {
			taken[f.Fid] = true
		}
	}
	if len(taken) == 0 {
		return files, nil
	}
	kept := make([]orgRecordFile, 0, len(files))
	var claimed []string
	for _, f := range files {
		if taken[f.Fid] {
			claimed = append(claimed, f.Name)
			continue
		}
		kept = append(kept, f)
	}
	return kept, claimed
}

// redoOrganize 原地重整理：按记录里的 fid 把文件改名 + 搬到指定 TMDB 条目对应的目录，
// 清掉旧的本地产物，重新落 STRM 并刮削。就地更新 rec
func (h *Handler) redoOrganize(rec *model.OrganizeRecord, tmdbID int, mediaType string) error {
	return h.redoOrganizeWith(rec, tmdbID, mediaType, nil)
}

// redoOpts 重新整理的附加要求（网盘文件页「指定季集」用，fileepisode.go）
type redoOpts struct {
	// episodes fid → 用户指定的季集，盖过解析结果，也不参与全剧连续编号换算（给的就是最终值）
	episodes map[string]episodePick
	// pruneDirs 收尾时要试着清掉的空目录（cid → 日志里的名字），守卫照 pruneEmptyDirTree
	pruneDirs map[string]string
	// message 成功后写进记录的说明（空则用默认的「已按手动指定的 TMDB 条目重新整理」）
	message string
	// strictDup 早就同名并排的几份也要问（库内同集多份体检发起的，见 orgdupscan.go）
	strictDup bool
}

// 已落库记录不再作为分类整理的输入；失败但已有目标目录的部分落库也保护。
func organizeRecordLanded(rec *model.OrganizeRecord) bool {
	return rec != nil && (rec.Status == "success" || rec.Status == "exists" || rec.TargetCid != "" || rec.TargetDir != "" || rec.StrmCreated > 0)
}

func (h *Handler) redoOrganizeWith(rec *model.OrganizeRecord, tmdbID int, mediaType string, opt *redoOpts) error {
	if organizeRecordLanded(rec) {
		log.Printf("[整理] ○ 跳过已入库条目：%s；分类整理仅处理设定的转存/待整理目录", rec.Title)
		return nil
	}
	if opt == nil {
		opt = &redoOpts{}
	}
	prevID, prevType := rec.TmdbID, rec.MediaType // 判断这次是不是改了指定（改了才记进识别记忆）
	files := unmarshalRecordFiles(rec.Files)
	if len(files) == 0 {
		return fmt.Errorf("这条记录没有登记任何文件，无法重新整理（只能删除记录）")
	}
	// 记录里的文件后来被用户挪走、又被别的整理接手了（现场：把合集里的两部电影版移到
	// 待整理单独入库），这条旧记录并不知道。照单全收的话，重新整理会把它们搬回剧集目录，
	// 还会按 fid 删掉它们在电影库里刚生成的 STRM —— 谁最近处理过这个文件就归谁
	var newer []string
	h.DB.Model(&model.OrganizeRecord{}).Where("id > ?", rec.ID).Pluck("files", &newer)
	files, claimed := dropClaimedFiles(files, newer)
	if len(claimed) > 0 {
		log.Printf("[整理] ○ %d 个文件已由之后的整理接手，不再算在这条记录里:", len(claimed))
		logList("[整理]     - %s", claimed)
	}
	if len(files) == 0 {
		return fmt.Errorf("这条记录里的文件都已由之后的整理接手，没有需要重新整理的内容（可以删除这条记录）")
	}
	// 回这条记录所在的库与账号（orgconfigv2.go）
	cfg, ops, err := h.orgConfigForRecord(rec)
	if err != nil {
		return err
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return err
	}
	// 进度分六步报给队列面板：此前重新整理全程不报进度，用户只能看着按钮转
	setJobProgress("拉取 TMDB 条目", 0, redoSteps, fmt.Sprintf("%s/%d", mediaType, tmdbID))
	media, err := tc.getByTmdbID(tmdbID, mediaType == "tv")
	if err != nil {
		return fmt.Errorf("拉取 TMDB 条目失败: %w", err)
	}
	if media == nil {
		return fmt.Errorf("TMDB 上找不到 %s/%d 这个条目", mediaType, tmdbID)
	}
	media.MediaType = mediaType
	ensureRenameTpl()

	ops.suppress = true
	sink := h.newOrgSinkFor(cfg)
	pruner := newDirPruner(ops, orgProtectedCids(cfg), nil)
	// 旧位置在哪个媒体库（记录上记着，空 = 主库）。那个库已经移出配置的话，旧产物的本地路径拼不出来，
	// 删旧 STRM 会删错地方，宁可不做
	if cfg.SelfLibs[firstNonEmpty(rec.LibCid, cfg.Library)] {
		return fmt.Errorf("这条记录入库时所在的媒体库（cid=%s）已改成自己整理，本站不再整理里面的片：要重新整理，先在「账号与媒体库」把它改回本站整理", rec.LibCid)
	}
	if !recordLibOK(cfg, rec.LibCid) {
		return fmt.Errorf("这条记录入库时所在的媒体库（cid=%s）已不在媒体库配置里：先在「账号与媒体库」把它加回附加媒体库，再重新整理", rec.LibCid)
	}
	oldLib := sinkLibCid(cfg, rec.LibCid)

	oldTargetDir := rec.TargetDir
	if oldTargetDir == "" {
		oldTargetDir = "（此前未入库）"
	}
	log.Printf("[整理] ▶ 重新整理《%s》：%s (%s) → %s (%s) [tmdb=%d→%d]",
		rec.Source, orDash(rec.Title), orDash(rec.Year), media.Title, media.Year, rec.TmdbID, tmdbID)
	if len(files) == 1 {
		log.Printf("[整理] ▣ 涉及 1 个文件 %s，旧位置 %s", files[0].Name, oldTargetDir)
	} else {
		log.Printf("[整理] ▣ 涉及 %d 个文件（%s），旧位置 %s", len(files), recordKindSummary(files), oldTargetDir)
	}

	// ---- 1) 先把新布局算出来 ----
	// 顺序很重要：破坏性动作（删本地产物、动网盘）必须排在计算之后。
	// 此前先删本地再算，中途任何一步失败都会让用户落得「STRM 没了还报错」
	mediaCopy := *media
	media = &mediaCopy
	for _, f := range unmarshalRecordFiles(rec.Files) {
		if f.Kind == "video" {
			media.SortingSource = f.Orig
			if media.SortingSource == "" {
				media.SortingSource = f.Name
			}
			break
		}
	}
	category, libVal := classifyTargetFor(cfg, media)
    if assigned:=assignedRecordCategory(rec);assigned!=""{category,libVal=assigned,"";log.Printf("[整理] 手动指定分类：%s → %s",media.Title,category)}
	newLibCid, bySource, err := redoLibOf(cfg, sink, rec, libVal)
	if err != nil {
		return err
	}
	newLib := sinkLibCid(cfg, newLibCid)
	sink.useLib(newLib) // 之后的落点、台账、刷新都在新库
	po := redoPlanOpts{strict: opt.strictDup, probe: redoProbeHook(ops, media.MediaType)}
	if rec.HoldDup {
		po.choice = parseDupChoice(rec.DupChoice) // 撞名停下、用户在记录上选过的
	}
	plan, err := planRedoLayoutOpt(media, category, files, rec.Source, loadReplaceRules(), func(eps map[string]*ParsedName) {
		logf := func(m string) { log.Printf("[整理] %s", m) }
		remapAbsEpisodesTmdb(tc, media, withoutPicked(eps, opt.episodes), logf)
		names := map[string]string{}
		for _, f := range files {
			if f.Kind == "video" {
				names[f.Fid] = f.Name
			}
		}
		matchSpecialsTmdb(tc, media, withoutPicked(eps, opt.episodes), names, logf)
		applyEpisodePicks(eps, opt.episodes)
	}, po)
	var dupErr *redoDupError
	if errors.As(err, &dupErr) && len(opt.episodes) == 0 {
		h.holdRedoDup(rec, dupErr.groups, media, opt.strictDup)
	}
	if err != nil {
		return err
	}
	rootRel, renames, groups, metaFiles := plan.rootRel, plan.renames, plan.groups, plan.metaFiles

	// 原地刷新：选了跟现在一样的 TMDB 条目（目标目录没变、也不需要改名）。
	// 这种是冲着「刮削失败了重来一次 / 换了 STRM 域名要重写」来的，
	// 网盘那边一个字节都不用动 —— 把文件移动到它已经在的目录，
	// 115 的行为没有保证，而且白等一轮写限流、附属文件还要重下一遍
	// 指定季集的文件可能名字不用改、只是放错了季目录：不走原地刷新，搬不搬交给 settledGroups
	inPlace := len(opt.episodes) == 0 && newLib == oldLib && isInPlaceRedo(rec, rootRel, renames)
	if newLib != oldLib {
		log.Printf("[整理] ▣ 换媒体库：%s → %s（分类规则指定）", orDash(sink.libNameOf(oldLib)), orDash(sink.libNameOf(newLib)))
	}
	if inPlace {
		log.Printf("[整理] ▣ 目标与现状一致（%s），按原地刷新处理：不动网盘，只重建 STRM 与元数据", rootRel)
	} else {
		log.Printf("[整理] ▣ 新目标目录: %s（分类 %s，共 %d 个落点）", rootRel, orDash(category), len(groups))
	}

	// 手动重整理是「修一下」的意思：STRM 一律按当前配置重写，
	// 不受「已存在则跳过」影响（否则换了直链域名也刷不动）
	sink.skipExist = false

	// 撞名时不要的那几份（含 sha1 相同的多余副本）先移冗余：和改名搬移一样是网盘动作，排在布局算完之后。
	// 它们的本地 STRM / 集 NFO 不在下面的 keep 里，第 3 步按 fid 一并收掉
	if len(plan.drops) > 0 {
		fids := make([]string, 0, len(plan.drops))
		for _, f := range plan.drops {
			fids = append(fids, f.Fid)
		}
		holding := sanitizePath(pathBase(rootRel))
		if _, err := moveToHoldingDir(ops, cfg.Redundant, holding, fids); err != nil {
			return fmt.Errorf("撞名不要的文件移到冗余失败: %w", err)
		}
		log.Printf("[整理] ○ 撞名处理：%d 个不要的文件已移到 冗余/%s", len(fids), holding)
	}

	// 洗版：落点上已有的别的版本输给这次的文件就让位。此前重新整理不洗版，
	// 「已存在」里的新版按改过的策略重新整理进库后，与旧版并排躺在同一个季目录里（2026-10-19 现场：
	// 间谍过家家 S03 的 REMUX 与 WEB-DL 各 13 集）。只做让位、不把判输的移「已存在」：
	// 重新整理是用户点名要这批文件入库。指定季集自己判过洗版（fileepisode.go），这里不重复
	if len(opt.episodes) == 0 {
		if st := matchWashStrategy(media.MediaType, category); st != nil {
			libName := sink.libNameOf(newLib)
			own := map[string]bool{}
			for _, f := range files {
				own[f.Fid] = true
			}
			plans := planRedoWash(media, st, groups, own,
				func(rel string) []model.SyncedFile { return libraryFilesOf(rel, libName) },
				func(m string) { log.Printf("[整理] %s", m) })
			if len(plans) > 0 {
				setJobProgress("洗版：旧版让位", 1, redoSteps, rootRel)
				if err := applyWashPlans(ops, cfg, media, st, plans, func(m string) { log.Printf("[整理] %s", m) }, notifyEmbyDeleted); err != nil {
					return fmt.Errorf("洗版旧版让位失败，网盘上的文件没动: %w", err)
				}
			}
		}
	}

	// ---- 2) 原地改名 + 搬移（原地刷新时整段跳过）----
	rootCid := rec.TargetCid
	setJobProgress("改名与搬移", 1, redoSteps, rootRel)
	if !inPlace {
		// 只改名不换目录的重整理（换了模板、补回了原名里的画质）同样不该搬动：
		// 把文件移动到它已经在的目录对 115 没有保证，失败还会让整次重整理作废
		plan.settled = settledGroups(sink, plan.groups)
		if err := redoRelocate(ops, newLibCid, files, plan, &rootCid); err != nil {
			return err
		}
	}

	// ---- 3) 回滚旧产出：落点变了的才删，没变的留着让 commit 覆盖 ----
	setJobProgress("清理旧的本地产物", 2, redoSteps, "")
	keep := map[string]string{}
	for rel, gfs := range groups {
		for _, f := range gfs {
			p := path.Join(sink.libRel(rel), f.Name)
			if f.Kind == "video" {
				p = strmRelOf(p)
			}
			keep[f.Fid] = p
		}
	}
	for _, f := range metaFiles {
		keep[f.Fid] = path.Join(sink.libRel(rootRel), f.Name)
	}
	oldFids := make([]string, 0, len(files))
	for _, f := range files {
		oldFids = append(oldFids, f.Fid)
	}
	droppedPaths, keptLocal := dropLocalByFidsQuiet(sink.localRoot, oldFids, keep)
	embyGone := absUnder(sink.localRoot, droppedPaths)
	// 换了标题目录：旧标题目录里刮削写的 tvshow.nfo / 海报 / season.nfo 不在台账里，
	// 上面删不到，得单独收掉（守卫见 purgeStaleTitleDir）。整个收干净了就按目录通知 Emby 一次：
	// 删掉的是剧集条目本身，不必逐集去查
	if rec.TargetDir != "" && (oldLib != newLib || strings.Trim(rec.TargetDir, "/") != strings.Trim(rootRel, "/")) {
		if dir, n := purgeStaleTitleDir(sink.localRoot, sink.libRelIn(oldLib, rec.TargetDir)); dir != "" {
			log.Printf("[整理] ○ 已收掉本地旧标题目录 %s（刮削产物 %d 个）", sink.libRelIn(oldLib, rec.TargetDir), n)
			embyGone = []string{dir}
		}
	}
	if len(embyGone) > 0 {
		go notifyEmbyDeleted(embyGone...)
	}
	if rec.TmdbID > 0 && rec.TmdbID != tmdbID {
		// 认错了片才清掉旧的媒体库条目；同一个 tmdb 重整理时 recordMedia 会更新它
		h.DB.Where("tmdb_id = ? AND media_type = ?", rec.TmdbID, rec.MediaType).Delete(&model.MediaLibrary{})
	}
	switch {
	case len(droppedPaths) > 0:
		log.Printf("[整理] ○ 已清理旧的本地产物 %d 个（根目录 %s）:", len(droppedPaths), sink.localRoot)
		logList("[整理]     - %s", droppedPaths)
	case keptLocal > 0:
		log.Printf("[整理] ○ 落点未变，%d 个本地文件原地覆盖", keptLocal)
	default:
		log.Printf("[整理] ○ 本地没有该记录的旧产物需要清理")
	}

	// ---- 4) 落盘 + 刮削 ----
	strmTotal, videoTotal := 0, 0
	var newFiles []orgRecordFile
	var totalSize int64
	committed := 0
	for rel, gfs := range groups {
		committed++
		setJobProgress("写 STRM 与附属", 3, redoSteps, fmt.Sprintf("%s（%d/%d）", rel, committed, len(groups)))
		var vs, as []remoteFile
		for _, f := range gfs {
			rf := remoteFile{Fid: f.Fid, Name: f.Name, PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1}
			if f.Kind == "video" {
				vs = append(vs, rf)
				videoTotal++
				totalSize += f.Size
			} else {
				as = append(as, rf)
			}
			nf := f
			nf.Kind = recordFileKind(f.Name)
			newFiles = append(newFiles, nf)
		}
		sc, dl := sink.commit(ops, media, rootRel, rel, vs, as)
		strmTotal += sc
		log.Printf("[整理] ✓ 落盘 %s：STRM %d 个、附属 %d 个 → %s", rel, sc, dl,
			filepath.Join(sink.localRoot, filepath.FromSlash(sink.libRel(rel))))
	}
	// NFO / 封面单独提交一次：它们落在标题目录，而剧集的 groups 全是季目录，
	// 挂在任何一个季分组上都不对（挂不上就等于本地永远没有元数据）
	if len(metaFiles) > 0 {
		metaRF := make([]remoteFile, 0, len(metaFiles))
		for _, f := range metaFiles {
			metaRF = append(metaRF, remoteFile{Fid: f.Fid, Name: f.Name, PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1})
			newFiles = append(newFiles, f)
		}
		_, dl := sink.commit(ops, media, rootRel, rootRel, nil, metaRF)
		log.Printf("[整理] ✓ 落盘 NFO/封面 %d 个 → %s", dl,
			filepath.Join(sink.localRoot, filepath.FromSlash(sink.libRel(rootRel))))
	}
	// ---- 5) 收拾旧位置：文件都搬走了，原来的目录是空壳 ----
	// 此前重新整理只搬文件，旧的错名标题目录和源目录一直留在网盘里，
	// Emby 扫出来就是一排没有剧集的空条目。
	// 只删确认为空的（pruneEmptyDirTree 里有守卫）：同一部剧分批入过库时
	// 旧目录里还留着别的集数，那种情况下整棵都不会动
	if rec.TargetCid != "" && rec.TargetCid != rootCid {
		// 上次入库的（错的）标题目录，含其下季目录
		pruner.mark(rec.TargetCid, oldTargetDir)
	}
	if rec.SourceKind == "dir" && rec.SourceFid != "" {
		// 当初的源目录，多半在冗余里躺着
		pruner.mark(rec.SourceFid, strings.TrimSuffix(rec.Source, "/"))
	}
	for cid, label := range opt.pruneDirs {
		pruner.mark(cid, label)
	}
	setJobProgress("清理空目录", 4, redoSteps, "")
	pruner.flush()

	setJobProgress("刮削与刷新媒体库", 5, redoSteps, rootRel)
	// 带刮削且开着探测：这是用户这一次明确的动作，Emby 入库后按手动规则探测（embyprobejob.go）。
	// 登记要在刷新之前，否则入库确认可能先到、按自动规则排掉了
	if embyExtractEnabled() && sink.willScrape() {
		_, landed := sink.refreshTarget()
		if len(opt.episodes) > 0 {
			// 指定季集只探这几集：登记整个片目的话，上千集的番剧会把没探过的集全排进去
			registerRedoProbeFiles(redoStrmPaths(sink.localRoot, newFiles), media.Title, len(landed) > 0)
		} else {
			registerRedoProbe(sink.titleLocalDir(rootRel), media.Title, len(landed) > 0)
		}
	}
	sink.flushScrape()
	sink.flushRefresh()
	setJobProgress("", redoSteps, redoSteps, "")

	// ---- 6) 更新记录 + 修正 MediaLibrary ----
	recordMedia(media, category, plan.sampleVideoPath())
	rec.Status = "success"
	rec.Stage = ""
	rec.Message = fmt.Sprintf("已按手动指定的 TMDB 条目重新整理 → %s", rootRel)
	if opt.message != "" {
		rec.Message = opt.message
	}
	rec.TmdbID = media.TmdbID
	rec.Title = media.Title
	rec.Year = media.Year
	rec.MediaType = media.MediaType
	rec.PosterPath = media.PosterPath
	rec.Category = category
	rec.TargetDir = rootRel
	rec.TargetCid = rootCid
	rec.LibCid = newLib
	rec.LibBySource = bySource
	rec.Files = marshalRecordFiles(newFiles)
	rec.VideoCount = videoTotal
	rec.TotalSize = totalSize
	rec.StrmCreated = strmTotal
	rec.ManualTmdb = true
	rec.HoldDup, rec.DupGroups, rec.DupChoice = false, "", "" // 撞名选过了，这次已按选择处理
	rec.RedoCount++
	if id, _ := currentJob(); id != 0 {
		rec.JobID = id // 重新整理不经过 orgSink.note，自己记
	}
	if err := h.DB.Save(rec).Error; err != nil {
		return fmt.Errorf("整理已完成但记录更新失败: %w", err)
	}
	dropRetryLeftovers(h.DB, rec.SourceFid, rec.ID)
	log.Printf("[整理] ✅ 重新整理完成：%s (%s) → %s（本地根 %s），视频 %d 个，生成 STRM %d 个",
		media.Title, media.Year, rootRel, sink.localRoot, videoTotal, strmTotal)
	// 选了和原来不同的条目 = 自动识别在这个名字上错了，记下人工结论。
	// 识别时同名同分的不记（OrganizeRecord.HoldTwin）：名字里没年份，记下来另一部同名的内容会被永远认错
	if !rec.HoldTwin && (tmdbID != prevID || media.MediaType != prevType) {
		rememberRecognition(rec.RecogKey, rec.Source, media)
	}
	return nil
}

// planRedoWash 重新整理的洗版判定（只读台账）：每个视频按落点目录与最终文件名去比，
// 这次记录自己的文件（own）不算库内版本，否则原地刷新时文件会判给自己让位。
// 只收新版赢了的 plan；平手 / 判输的照常入库（与改造前的重新整理一致）
func planRedoWash(media *TmdbMedia, st *washStrategy, groups map[string][]orgRecordFile, own map[string]bool,
	inDir func(rel string) []model.SyncedFile, onLog func(string)) []*washPlan {
	rels := make([]string, 0, len(groups))
	for rel := range groups {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var plans []*washPlan
	for _, rel := range rels {
		var lib []model.SyncedFile
		for _, sf := range inDir(rel) {
			if !own[sf.FileID] {
				lib = append(lib, sf)
			}
		}
		if len(lib) == 0 {
			continue
		}
		for _, g := range groups[rel] {
			if g.Kind != "video" {
				continue
			}
			name := g.Name
			if loadMediaCopiesConfig().configured {
				name = copyJudgeName(g.Name, copyJudgeName(g.Orig, g.Dir))
			}
			plan := decideWash(media, washFile{Name: name, Size: g.Size}, "", rel, st, lib, nil, onLog)
			if plan.decision != washReplaced {
				continue
			}
			plan.landing = []string{rel + "/" + g.Name}
			plans = append(plans, &plan)
		}
	}
	return plans
}

// dedupRecordFids 记录快照里同一个 fid 只留第一次出现的那条：重复的一条会在下面的重名检查里撞上自己
func dedupRecordFids(files []orgRecordFile) []orgRecordFile {
	seen := make(map[string]bool, len(files))
	out := files[:0:0]
	for _, f := range files {
		if f.Fid != "" && seen[f.Fid] {
			continue
		}
		seen[f.Fid] = true
		out = append(out, f)
	}
	return out
}

// holdRedoDup 重新整理撞名、还没选过：把各组记到记录上（记录页出现「选择保留」），
// 这次要整理成的条目记进暂存指定，选完按它重新整理（submitDupChoice）
func (h *Handler) holdRedoDup(rec *model.OrganizeRecord, groups []dupGroup, media *TmdbMedia, strict bool) {
	b, _ := json.Marshal(groups)
	label := media.Title
	if media.Year != "" {
		label += " (" + media.Year + ")"
	}
	h.DB.Model(&model.OrganizeRecord{}).Where("id = ?", rec.ID).Updates(map[string]interface{}{
		"hold_dup": true, "dup_groups": string(b), "dup_choice": "",
		"pending_tmdb_id": media.TmdbID, "pending_media_type": media.MediaType, "pending_label": label,
	})
	rec.HoldDup, rec.DupGroups, rec.DupChoice = true, string(b), ""
	what := "重新整理"
	if strict {
		what = "库内同集多份体检"
	}
	log.Printf("[整理] ⏸ %s《%s》：%s", what, rec.Source, dupHoldMessage(groups))
}

// redoStrmPaths 这次落盘的视频 STRM 的本地绝对路径（按台账取实际写成的名字：同基名冲突时可能是旧写法）
func redoStrmPaths(localRoot string, files []orgRecordFile) []string {
	var out []string
	for _, f := range files {
		if f.Kind != "video" || f.Fid == "" {
			continue
		}
		var sf model.SyncedFile
		if model.DB.Where("file_id = ?", f.Fid).First(&sf).Error == nil && sf.RelPath != "" {
			out = append(out, filepath.Join(localRoot, filepath.FromSlash(sf.RelPath)))
		}
	}
	return out
}

// redoSteps 重新整理报给队列面板的总步数（拉条目 / 改名搬移 / 清旧产物 / 落盘 / 清空目录 / 刮削刷新）
const redoSteps = 6

// orDash 空值显示为破折号（日志里空串会让人以为是漏打了）
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// findOrigName 从记录快照里取某个 fid 的原文件名（批量改名失败时回退用）
func findOrigName(files []orgRecordFile, fid string) (string, bool) {
	for _, f := range files {
		if f.Fid == fid {
			return f.Name, true
		}
	}
	return "", false
}

// redoLayout 重新整理的目标布局：文件该改成什么名、落到哪个目录
type redoLayout struct {
	drops     []orgRecordFile            // 撞名时用户不要的（含跟着它的字幕 / 集 NFO）：移冗余
	rootRel   string                     // 标题目录（库内相对，刮削与 Emby 刷新的单位）
	renames   map[string]string          // fid → 新文件名
	groups    map[string][]orgRecordFile // 落点相对路径 → 该目录下的视频与字幕
	metaFiles []orgRecordFile            // NFO / 封面：一律进标题目录
	settled   map[string]bool            // 落点 → 文件已经就在那儿了（只改名，不搬动）
}

// sampleVideoPath 取一个代表性视频的库内路径（写进 MediaLibrary.TargetPath）。
// 必须是**文件**路径：去重与洗版都按 path.Dir 反推所在目录，存目录会被再削一层，
// 洗版于是退到二级分类层，拿整类影片当「同一部片的旧版本」比较并搬走
func (l *redoLayout) sampleVideoPath() string {
	rels := make([]string, 0, len(l.groups))
	for rel := range l.groups {
		rels = append(rels, rel)
	}
	sort.Strings(rels) // map 无序，多季重整理时别每次换一个代表
	for _, rel := range rels {
		for _, f := range l.groups[rel] {
			if f.Kind == "video" {
				return rel + "/" + f.Name
			}
		}
	}
	return l.rootRel
}

// recordOrigNames fid → 重命名之前的原始文件名（取不到就退回当前名）。
//
// 整理时登记的 Orig 是首选。老记录没有这个字段，单视频记录还能从
// rec.Source 捞回来（散文件整理的 Source 就是原文件名）——扩展名对得上
// 才认，目录整理的 Source 是目录名，不能拿来当文件名用
func recordOrigNames(files []orgRecordFile, srcName string) map[string]string {
	out := make(map[string]string, len(files))
	soleVideo, videos := "", 0
	for _, f := range files {
		if f.Orig != "" {
			out[f.Fid] = f.Orig
		} else {
			out[f.Fid] = f.Name
		}
		if f.Kind == "video" {
			videos++
			if f.Orig == "" {
				soleVideo = f.Fid
			}
		}
	}
	if videos == 1 && soleVideo != "" && srcName != "" && !strings.Contains(srcName, "/") &&
		strings.EqualFold(pathExt(srcName), pathExt(out[soleVideo])) {
		out[soleVideo] = srcName
	}
	return out
}

// redoParseVideo 重新整理时某个视频的季集解析。
//
//   - 整理改过名的（有 Orig）：当前名是模板生成的规范名，季集写得明明白白，直接解析；
//   - 从没改过名的（未识别 / 失败 / 老记录）：文件名还是原始的，要和正常整理**同一套**
//     —— 替换规则 → 所在子目录的季号 → 条目目录上的季号（parseVideoInDir）。
//     此前这里只有 parseFileName(f.Name)：替换规则不生效、Season 2/E01.mkv 当成第 1 季，
//     几集算出同一个新名字，重新整理在 115 改名那一步失败 —— 用户看到的就是「未识别的改了不执行」
func redoParseVideo(f orgRecordFile, rules []ReplaceRule, entryHint *ParsedName) *ParsedName {
	if f.Orig != "" {
		return parseFileName(f.Name)
	}
	return parseVideoInDir(remoteFile{Name: f.Name, Path: f.Dir}, rules, entryHint)
}

// redoEntryHint 目录记录的条目名（Source 以 / 结尾）上明写的季号，如「某剧.S02/」；散文件记录没有
func redoEntryHint(srcName string, rules []ReplaceRule) *ParsedName {
	if !strings.HasSuffix(srcName, "/") {
		return nil
	}
	return seasonHintFromPath(strings.TrimSuffix(srcName, "/"), rules)
}

// planRedoLayout 纯计算：给定 TMDB 条目与记录里的文件清单，算出重整理的目标布局。
// 不碰网盘也不碰本地磁盘，便于单测覆盖——重整理最容易出错的就是这段路径推导。
// rules 是识别规则里的替换规则（只作用于没改过名的原始文件名，见 redoParseVideo）
func planRedoLayout(media *TmdbMedia, category string, files []orgRecordFile, srcName string, rules []ReplaceRule) (*redoLayout, error) {
	return planRedoLayoutWith(media, category, files, srcName, rules, nil)
}

// planRedoLayoutWith 同上，remap 在各集解析完、算路径之前调用一次（全剧连续编号换算，
// 和正常整理同一个时机，见 absepisode.go）。只对从没改过名的原始文件名有意义：
// 改过名的新名里已经是换算后的季内集号，再换一次也不会通过判定
func planRedoLayoutWith(media *TmdbMedia, category string, files []orgRecordFile, srcName string, rules []ReplaceRule,
	remap func(map[string]*ParsedName)) (*redoLayout, error) {
	return planRedoLayoutOpt(media, category, files, srcName, rules, remap, redoPlanOpts{})
}

// redoPlanOpts 撞名怎么处理（orgdup.go）
type redoPlanOpts struct {
	// choice 用户在记录上选过的（fid → keep / drop / A..Z）
	choice map[string]string
	// strict 早就同名并排的两份也要问（库内同集多份体检发起的，见 orgdupscan.go）；
	// 默认放行它们：不需要改名，拦下来只会让整部剧都没法重新整理（维护者定的）
	strict bool
	// probe 读取媒体信息（mediaprobe.go）：资源变量按原始文件名算，上次读到补进名字的画质也得再叠加一次，
	// 否则重新整理会把它们从名字里去掉。缓存按 sha1，读过的不再发请求；为 nil 不读
	probe func(f orgRecordFile, orig string) *mediaOverlay
}

// redoDupError 重新整理撞名、还没选过：任务停下，记录上出现「选择保留」
type redoDupError struct{ groups []dupGroup }

func (e *redoDupError) Error() string {
	g := e.groups[0]
	names := make([]string, 0, len(g.Files))
	for _, f := range g.Files {
		names = append(names, "「"+f.Name+"」")
	}
	msg := dupHoldMessage(e.groups) + "：" + strings.Join(names, "") + "。已在这条整理记录上「选择保留」，选完会按选择重新整理"
	if g.Episode == "" {
		// 没认出集号的几个文件撞名，多半不是同一集的几份，而是集号没认出来
		msg += "；如果它们其实是不同的集，多半是文件名里认不出集号：请到「识别规则」加一条替换规则把集号写清楚（如把「第01话」替换成「E01」），再重新整理"
	}
	return msg
}

func planRedoLayoutOpt(media *TmdbMedia, category string, files []orgRecordFile, srcName string, rules []ReplaceRule,
	remap func(map[string]*ParsedName), po redoPlanOpts) (*redoLayout, error) {
	out := &redoLayout{renames: map[string]string{}, groups: map[string][]orgRecordFile{}}
	files = dedupRecordFids(files)
	newBaseOf := map[string]string{} // 视频旧基名 → 新基名（字幕跟随用）
	videos := 0
	origOf := recordOrigNames(files, srcName)
	entryHint := redoEntryHint(srcName, rules)
	parses := map[string]*ParsedName{}
	for _, f := range files {
		if f.Kind == "video" {
			parses[f.Fid] = redoParseVideo(f, rules, entryHint)
		}
	}
	{
		// 只补从没改过名的：改过名的是模板生成的规范名，季集已经写全
		names := map[string]string{}
		for _, f := range files {
			if f.Kind == "video" && f.Orig == "" {
				names[f.Fid] = f.Name
			}
		}
		fillEpisodesFromSiblings(names, parses)
	}
	if remap != nil && media.MediaType == "tv" {
		remap(parses)
	}
	// 带集号的剧集条目里没有集号的视频（剧场版 / 特别篇）进特别篇目录、保持原名，
	// 与正常整理的 placeEntryFiles 同一口径。此前它们照剧集模板改名，几部都算出
	// 「片名.画质.mkv」这同一个名字，整次重新整理被重名拦下（现场：成长的烦恼的两部电影版）
	specials := media.MediaType == "tv" && hasEpisodes(parses)
	// 先把每个视频的落点算出来，再统一查撞名：两个视频算出同一个名字时，115 批量改名会半途失败
	// （或把后到的悄悄改成 xxx(1).mkv），已改的和没改的混在一起 —— 在动网盘之前拦下来，交给用户选
	type redoVideo struct {
		f        orgRecordFile
		parsed   *ParsedName
		plain    string // 模板算出的名字（不带后缀字母）
		mediaRel string
		special  bool // 没集号的特别篇：保持原名
	}
	var vlist []redoVideo
	byFid := map[string]*redoVideo{}
	for _, f := range files {
		if f.Kind != "video" {
			continue
		}
		// 季集按**当前**文件名解析（它已经是规范名），但模板里的资源变量
		// 要拿**原始**文件名算：画质/编码只存在于原名里，上一次重命名没能
		// 认出来的（粘连写法、模板没带这些字段）就永远回不来了
		parsed := parses[f.Fid]
		if po.probe != nil && parsed != nil {
			parsed.Media = po.probe(f, origOf[f.Fid])
		}
		newPath := buildNewNameWithTemplate(media, parsed, origOf[f.Fid])
		if newPath == "" {
			continue
		}
		base := categoryDir(media.MediaType, category)
		if out.rootRel == "" {
			out.rootRel = libSubPath(base, strings.SplitN(newPath, "/", 2)[0])
		}
		v := redoVideo{f: f, parsed: parsed, plain: pathBase(newPath), mediaRel: libSubPath(base, pathDir(newPath))}
		switch {
		case specials && parsed.Episode == 0:
			v.special, v.plain, v.mediaRel = true, f.Name, specialsRel(media, base, out.rootRel, parsed, f.Name)
		case media.MediaType == "tv" && isSpecialEpisode(parsed):
			v.mediaRel = specialsRel(media, base, out.rootRel, parsed, f.Name) // 模板对第 0 季不插季目录
		}
		vlist = append(vlist, v)
	}
	for i := range vlist {
		byFid[vlist[i].f.Fid] = &vlist[i]
	}
	finalName := func(v *redoVideo, letter string) string {
		if v.special {
			return v.f.Name
		}
		if letter == "" {
			letter = v.f.Variant // 同集多份保留时的字母按 fid 沿用（orgdup.go）
		}
		return withVariant(v.plain, letter)
	}
	cands := make([]remoteFile, 0, len(vlist))
	for _, v := range vlist {
		cands = append(cands, remoteFile{Fid: v.f.Fid, Name: v.f.Name, Size: v.f.Size, Sha1: v.f.Sha1,
			CopyHint: probeJudgeName(copyJudgeName(v.f.Name, copyJudgeName(origOf[v.f.Fid], v.f.Dir)), v.parsed.Media)})
	}
	// 洗版策略只在真撞名、要给用户排推荐时才读（大多数重新整理根本不撞）
	var st *washStrategy
	stLoaded := false
	rankOf := func(name string) int {
		if !stLoaded {
			stLoaded = true
			if model.DB != nil {
				st = matchWashStrategy(media.MediaType, category)
			}
		}
		return washRankIn(st, name)
	}
	var batchDrops []remoteFile
	cands, batchDrops = selectMediaCopies(cands, func(f remoteFile) string { return copyIdentity(media.MediaType, f, byFid[f.Fid].mediaRel) }, nil)
	dup := settleCollisions(cands, func(rf remoteFile) (string, string) {
		v := byFid[rf.Fid]
		ep := ""
		if p := v.parsed; p != nil && p.Episode > 0 && media.MediaType == "tv" {
			ep = fmt.Sprintf("S%02d%s", p.Season, p.episodeTag())
		}
		return v.mediaRel + "/" + finalName(v, ""), ep
	}, rankOf, po.choice)
	dup.drop = append(dup.drop, batchDrops...)
	var unresolved []dupGroup
	for _, g := range dup.held {
		same := !po.strict
		for _, f := range g.Files {
			if f.Name != pathBase(g.Target) {
				same = false
			}
		}
		if same {
			// 早就叫这个名字、并排放在一起（上一次整理就这么放的）：这次不需要改名，放行
			// （2026-10-06 现场：越狱 S04E22）
			log.Printf("[整理] ○ 「%s」有 %d 份同名文件，名字已是规范名，保持原样", pathBase(g.Target), len(g.Files))
			continue
		}
		unresolved = append(unresolved, g)
	}
	if len(unresolved) > 0 {
		return nil, &redoDupError{groups: unresolved}
	}
	dropped := map[string]bool{}
	var droppedBases, keptBases []string
	for _, f := range dup.drop {
		dropped[f.Fid] = true
		droppedBases = append(droppedBases, baseName(f.Name))
	}
	var vids []metaVideo // NFO / 图片认主人用：视频改名**前**的基名（与它们现在的名字同一时刻）
	for i := range vlist {
		v := &vlist[i]
		f := v.f
		if dropped[f.Fid] {
			out.drops = append(out.drops, f)
			continue
		}
		keptBases = append(keptBases, baseName(f.Name))
		newName := finalName(v, dup.variants[f.Fid])
		nf := f
		if l := dup.variants[f.Fid]; l != "" {
			nf.Variant = l
		}
		if !v.special && newName != f.Name {
			out.renames[f.Fid] = newName
			newBaseOf[baseName(f.Name)] = baseName(newName)
		}
		nf.Name = newName
		out.groups[v.mediaRel] = append(out.groups[v.mediaRel], nf)
		vids = append(vids, metaVideo{base: baseName(f.Name), dir: f.Dir, rel: v.mediaRel})
		videos++
	}
	// 不要的那份的字幕 / 集 NFO 跟着它走（同名的另一份留下了就不动：认不清是谁的）
	if len(droppedBases) > 0 {
		kept := files[:0:0]
		for _, f := range files {
			if f.Kind == "video" {
				kept = append(kept, f)
				continue
			}
			if assetOwner(baseName(f.Name), droppedBases) >= 0 && assetOwner(baseName(f.Name), keptBases) < 0 {
				out.drops = append(out.drops, f)
				continue
			}
			kept = append(kept, f)
		}
		files = kept
	}
	if out.rootRel == "" || videos == 0 {
		return nil, fmt.Errorf("这条记录里没有可识别的视频文件，无法重新整理")
	}

	for _, f := range files {
		switch f.Kind {
		case "subtitle":
			nf := f
			fb := baseName(f.Name)
			for oldB, newB := range newBaseOf {
				if fb == oldB || strings.HasPrefix(fb, oldB+".") {
					if n := newB + trimVideoExtLead(strings.TrimPrefix(fb, oldB)) + pathExt(f.Name); n != f.Name {
						nf.Name = n
						out.renames[f.Fid] = n
					}
					break
				}
			}
			// 放到同基名视频所在的分组；对不上（历史改过名）就跟第一个分组走，
			// 总比落在标题目录里让播放器找不到强
			placed := false
			for rel, gfs := range out.groups {
				for _, v := range gfs {
					if v.Kind == "video" && strings.HasPrefix(baseName(nf.Name), baseName(v.Name)) {
						out.groups[rel] = append(out.groups[rel], nf)
						placed = true
						break
					}
				}
				if placed {
					break
				}
			}
			if !placed {
				for rel := range out.groups {
					out.groups[rel] = append(out.groups[rel], nf)
					break
				}
			}
		case "meta":
			// 集 / 季一级的跟视频进季目录（集 NFO 顺带跟视频改名），剧一级的进标题目录。
			// 与正常整理的 placeMeta 同一口径；此前一律进标题目录
			rel := ""
			if media.MediaType == "tv" {
				rel = metaRel(f.Name, f.Dir, vids, rules)
			}
			if rel == "" || rel == out.rootRel {
				out.metaFiles = append(out.metaFiles, f)
				continue
			}
			nf := f
			fb := baseName(f.Name)
			for oldB, newB := range newBaseOf {
				if fb == oldB || strings.HasPrefix(fb, oldB+".") || strings.HasPrefix(fb, oldB+"-") {
					if n := newB + trimVideoExtLead(strings.TrimPrefix(fb, oldB)) + pathExt(f.Name); n != f.Name {
						nf.Name = n
						out.renames[f.Fid] = n
					}
					break
				}
			}
			out.groups[rel] = append(out.groups[rel], nf)
		}
	}
	return out, nil
}

// logListMax 逐条列举的上限。一部 40 集的剧会列出几十行，一次操作就把
// 实时日志页刷满了——上限与日志级别无关，详细模式也照样截断
const logListMax = 20

// logSink 日志出口（测试可替换，用来断言截断行为）
var logSink = log.Printf

// logList 逐条打印，超过上限时截断并提示总数
func logList(format string, items []string) {
	for i, it := range items {
		if i >= logListMax {
			logSink("[整理]     …另有 %d 条（完整清单见整理记录详情）", len(items)-logListMax)
			return
		}
		logSink(format, it)
	}
}

// recordKindSummary 记录里文件清单的分类计数（与 fileKindSummary 同口径，
// 只是数据源换成整理记录的 orgRecordFile）
func recordKindSummary(files []orgRecordFile) string {
	rf := make([]remoteFile, 0, len(files))
	for _, f := range files {
		rf = append(rf, remoteFile{Name: f.Name})
	}
	return fileKindSummary(rf)
}

// settledGroups 哪些落点的文件已经就在那儿了（按本地台账里的目录判断：
// 台账行与网盘路径同源，整理与增量都按它落盘）。
// 查不到台账行、或目录对不上的一律按「要搬」处理 —— 宁可多搬一次
func settledGroups(sink *orgSink, groups map[string][]orgRecordFile) map[string]bool {
	out := make(map[string]bool, len(groups))
	for rel, gfs := range groups {
		want, all := sink.libRel(rel), len(gfs) > 0
		for _, f := range gfs {
			var sf model.SyncedFile
			if f.Fid == "" || model.DB.Where("file_id = ?", f.Fid).First(&sf).Error != nil ||
				pathDir(sf.RelPath) != want {
				all = false
				break
			}
		}
		out[rel] = all
	}
	return out
}

// redoRelocate 重新整理的网盘侧动作：批量改名 + 按落点分组搬移。
// rootCid 出参给调用方（记录里要存新的标题目录 cid）。
// 原地刷新（目标与现状一致）时调用方整段跳过 —— 把文件移动到它已经在的目录
// 对 115 是未定义行为，白等一轮写限流不说，失败还会让整次重整理作废
func redoRelocate(ops *pan115Ops, libCid string, files []orgRecordFile, plan *redoLayout, rootCid *string) error {
	rootRel, renames, groups, metaFiles := plan.rootRel, plan.renames, plan.groups, plan.metaFiles

	if len(renames) > 0 {
		if len(renames) == 1 {
			for fid, newName := range renames {
				old, _ := findOrigName(files, fid)
				log.Printf("[整理] ▣ 重命名 %s → %s", old, newName)
			}
		} else {
			example := ""
			for fid, newName := range renames {
				old, _ := findOrigName(files, fid)
				example = fmt.Sprintf("%s → %s", old, newName)
				break
			}
			log.Printf("[整理] ▣ 需重命名 %d 个文件（例: %s）", len(renames), example)
		}
		renamed, err := ops.renameBatch(renames)
		if err != nil {
			log.Printf("[整理] ○ 重新整理批量改名未全部完成（成功 %d、保持原名 %d）: %v",
				len(renamed), len(renames)-len(renamed), err)
			// 只有失败项目仍用原名；此前分批中途失败会把已成功项目也误判成原名，
			// 随后生成的 STRM 就会指向不存在的旧文件名。
			for rel, gfs := range groups {
				for i := range gfs {
					if _, ok := renamed[gfs[i].Fid]; ok {
						continue
					}
					if orig, ok := findOrigName(files, gfs[i].Fid); ok {
						groups[rel][i].Name = orig
					}
				}
			}
		}
	}

	cidOfRoot, err := ops.ensurePath(libCid, rootRel)
	if err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}
	*rootCid = cidOfRoot

	for rel, gfs := range groups {
		cid := cidOfRoot
		if rel != rootRel {
			cid, err = ops.ensurePath(libCid, rel)
			if err != nil {
				return fmt.Errorf("创建目录 %s 失败: %w", rel, err)
			}
		}
		if plan.settled[rel] {
			log.Printf("[整理] ○ %s 的文件本来就在目标目录，只改名不搬动", rel)
			continue
		}
		fids := make([]string, 0, len(gfs))
		for _, f := range gfs {
			fids = append(fids, f.Fid)
		}
		if err := ops.moveFiles(cid, fids); err != nil {
			return fmt.Errorf("移动文件到 %s 失败: %w", rel, err)
		}
		if len(gfs) == 1 {
			log.Printf("[整理] ✓ 已移动 %s → %s（cid=%s）", gfs[0].Name, rel, cid)
		} else {
			log.Printf("[整理] ✓ 已移动 %d 个文件（%s）→ %s（cid=%s）", len(fids), recordKindSummary(gfs), rel, cid)
		}
	}

	if len(metaFiles) > 0 {
		fids := make([]string, 0, len(metaFiles))
		names := make([]string, 0, len(metaFiles))
		for _, f := range metaFiles {
			fids = append(fids, f.Fid)
			names = append(names, f.Name)
		}
		if err := ops.moveFiles(cidOfRoot, fids); err != nil {
			log.Printf("[整理] ○ NFO/封面移动失败（不影响入库）: %v", err)
		} else {
			log.Printf("[整理] ✓ 已移动 NFO/封面 %d 个 → %s（%s）", len(fids), rootRel, strings.Join(names, ", "))
		}
	}
	return nil
}

// isInPlaceRedo 判断这次重整理是不是「原地刷新」：用户选了跟现在一样的 TMDB 条目，
// 算出来的目标目录与现状完全一致、也没有文件要改名。
//
// 四个条件缺一不可：
//   - 上次真的入库成功（失败/未识别的记录，文件还在冗余里，必须搬）
//   - 记录里存了旧的目标目录与 cid（拿不到就没法确认现状，老实搬一遍）
//   - 新算出的目标目录与旧的一致
//   - 没有文件需要改名（改了名就不是"没变"）
func isInPlaceRedo(rec *model.OrganizeRecord, rootRel string, renames map[string]string) bool {
	return rec.Status == "success" &&
		rec.TargetDir != "" && rec.TargetCid != "" &&
		rec.TargetDir == rootRel &&
		len(renames) == 0
}

// redoLibOf 重新整理落进哪个媒体库。来源子目录事后可能已经不在、或改绑了，所以：
//  1. 库是按来源定的（LibBySource）且还在配置里 → 留在原库，不按规则改库；
//  2. 从没入过库（失败 / 未识别，TargetDir 为空）、扫到它的目录是绑定子目录 → 按来源；
//  3. 其余按分类规则（第 2 期的行为：规则改了库，重新整理就搬过去）。
func redoLibOf(cfg *OrgConfig, sink *orgSink, rec *model.OrganizeRecord, ruleVal string) (cid string, bySource bool, err error) {
	if cfg.PinLib {
		return cfg.Library, false, nil // 媒体库表里的库：记录在哪个库就留在哪个库（orgconfigv2.go）
	}
	if rec.LibBySource && recordLibOK(cfg, rec.LibCid) {
		if rec.LibCid == "" {
			return cfg.Library, true, nil
		}
		return rec.LibCid, true, nil
	}
	if rec.TargetDir == "" && rec.SourceCid != "" {
		scan := *cfg
		scan.Pending = rec.SourceCid
		if cid, ok, err := sourceLibOf(&scan); ok || err != nil {
			return cid, ok, err
		}
	}
	cid, err = ruleLibOf(cfg, sink, ruleVal)
	return cid, false, err
}
