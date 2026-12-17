package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ==================== 生活事件增量 ====================
//
// 事件拉取层在 life115.go（端点选择、游标、分页、忽略类过滤、405 降级、开关门禁）。
// 这里只负责消费：把事件应用到本地 STRM 与台账。
//
// 115 的事件流本身缺「回收站还原」——还原了只是对应的删除事件消失，
// 不会补一条新增，所以还原过的内容只有全量整库扫描能补回来

// 关键操作类型（type 字段，数字或字符串均可能返回）
const (
	evUploadImage  = "upload_image_file" // 1 上传图片
	evUpload       = "upload_file"       // 2 上传文件/目录
	evMove         = "move_file"         // 6 移动文件/目录
	evReceive      = "receive_files"     // 14 接收文件（转存）
	evNewFolder    = "new_folder"        // 17 新增目录
	evCopyFolder   = "copy_folder"       // 18 复制目录（目录转存/复制，按目录新增处理）
	evFolderRename = "folder_rename"     // 20 目录改名
	evMoveImage    = "move_image_file"   // 5 移动图片（同移动处理）
	evDelete       = "delete_file"       // 22 删除文件/目录
	evCopy         = "copy_file"         // 23 复制文件
	evRename       = "file_rename"       // 24 文件改名
)

// lifeEvent 一条生活事件
type lifeEvent struct {
	ID       string `json:"id"`        // 115 事件 id（单调递增，增量游标/去重用）
	Type     string `json:"type"`      // 归一化后的操作类型
	FileID   string `json:"file_id"`   // 文件 id
	FileName string `json:"file_name"` // 文件名
	Cid      string `json:"cid"`       // 父目录 cid
	PickCode string `json:"-"`         // 事件自带的 pick_code（有则零遍历直推 strm）
	FileCat  string `json:"-"`         // file_category："0"=目录 "1"=文件
	Size     int64  `json:"size"`      // 文件大小
	Time     string `json:"time"`      // 发生时间
}

// normalizeEventType 把数字或字符串类型归一化为字符串
func normalizeEventType(v string) string {
	switch v {
	case "1", "upload_image_file":
		return evUploadImage
	case "2", "upload_file":
		return evUpload
	case "6", "move_file":
		return evMove
	case "14", "receive_files":
		return evReceive
	case "17", "new_folder":
		return evNewFolder
	case "18", "copy_folder":
		return evCopyFolder
	case "5", "move_image_file":
		return evMoveImage
	case "20", "folder_rename":
		return evFolderRename
	case "22", "delete_file":
		return evDelete
	case "23", "copy_file":
		return evCopy
	case "24", "file_rename":
		return evRename
	default:
		return v
	}
}

// firstStr 从多个候选字段名取第一个非空值
func firstStr(d map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v := fmt.Sprint(d[k]); v != "" && v != "<nil>" {
			return v
		}
	}
	return ""
}

// dirInfo 目录自身的 cid/pid/名称
type dirInfo struct {
	cid, pid, n string
}

// get115DirInfo 查询目录自身的 cid/pid/名称。
// 改用祖先链实现（见 panpath.go）：一次请求顺带把整条链都捂进缓存，
// 比原先的 files/get_info 多拿到上面每一级。
// ⚠️ 仅对【目录】有效
func get115DirInfo(cookie, cid string) (dirInfo, error) {
	if row, ok := lookupCachedRow(cid); ok {
		return dirInfo{cid: row.FileID, pid: row.ParentID, n: row.Name}, nil
	}
	if _, err := resolveDirAbsFresh(cookie, cid); err != nil {
		return dirInfo{}, err
	}
	row, ok := lookupCachedRow(cid)
	if !ok {
		return dirInfo{}, errDirGone
	}
	return dirInfo{cid: row.FileID, pid: row.ParentID, n: row.Name}, nil
}

// get115RelPath 目录相对媒体库根的路径。不在库内返回 ok=false
func get115RelPath(cookie, cid, rootCid string) (string, bool, error) {
	if cid == rootCid {
		return "", true, nil
	}
	abs, err := resolveDirAbs(cookie, cid)
	if err != nil {
		return "", false, err
	}
	rootAbs, err := resolveDirAbs(cookie, rootCid)
	if err != nil {
		return "", false, err
	}
	rootAbs = strings.TrimSuffix(rootAbs, "/")
	if abs == rootAbs {
		return "", true, nil
	}
	if !strings.HasPrefix(abs, rootAbs+"/") {
		return "", false, nil // 不在媒体库内
	}
	return strings.TrimPrefix(abs, rootAbs+"/"), true, nil
}

// incrParams 增量同步参数（HTTP 与 cron 调度器共用）
type incrParams struct {
	Cid       string
	LocalPath string
	VideoExt  []string
	ImageExt  []string
	DataExt   []string
	Limit     int
	// NoCoverTail 别在轮末补一次「媒体库封面 / 角标数字」的定向重画。
	// 「同步媒体库」流水线用得上：它的 ⑧ 阶段本来就干这个，且拿得到整轮汇总的
	// ChangedPaths，两边都画等于同一个库一轮画两遍（incrcover.go）
	NoCoverTail bool
}

// harmlessIncrEvents 115 生活事件流里与媒体库无关、可静默消费的事件类型。
// upload_image_file = 网页版图床/聊天/相册的图片上传（logo.gif、勋章这类素材图），
// 一逛图墙就是几十条，逐条打日志是纯噪音。
var harmlessIncrEvents = map[string]bool{
	"upload_image_file": true,
}

// incrSummary 增量同步结果摘要
type incrSummary struct {
	Round            uint64 `json:"round"` // 轮次号，对应日志里的 [同步#N]
	EventsTotal      int    `json:"events_total"`
	EventsFresh      int    `json:"events_fresh"`
	EventsPending    int    `json:"events_pending"` // 本轮开始时待处理总数（含上轮遗留）
    EventsProcessed int    `json:"events_processed"` // 本轮实际标记为已消费的事件数
	Relevant         int    `json:"relevant"`
	Structural       int    `json:"structural"`
	Deleted          int    `json:"deleted"`
	Moved            int    `json:"moved"`
	Dirs             int    `json:"dirs"`
	Videos           int    `json:"videos"`
	StrmCreated      int    `json:"strm_created"`
	StrmExisting     int    `json:"strm_existing"` // 本地已有且内容一致，没动
	AssetsTotal      int    `json:"assets_total"`
	AssetsDownloaded int    `json:"assets_downloaded"`
	AssetsSkipped    int    `json:"assets_skipped"`
	AssetsFailed     int    `json:"assets_failed"`
	Ignored          int    `json:"ignored"`    // 非媒体库区域（待整理/已存在/冗余等）的事件
	Suppressed       int    `json:"suppressed"` // 整理自己产生、已由整理落盘的变更，本轮跳过
	Elapsed          string `json:"elapsed"`

	// ChangedPaths 本轮真正动过的本地绝对路径（新增的最浅目录、删除、整目录搬迁）。
	// 下游（同步媒体库流水线的库刷新 / 媒体库海报 / 挂载探测）据此只处理受影响的
	// 媒体库与目录，不再整库全量重来（用户 2026-12-05 要求）
	ChangedPaths []string `json:"changed_paths,omitempty"`

	// ---- 回退目录遍历的账（排查「为什么这一轮跑了十几分钟」）----
	DirsShallow int `json:"dirs_shallow"` // 浅遍历目标数（只列本层）
	DirsDeep    int `json:"dirs_deep"`    // 深遍历目标数（递归整棵子树）
	DirsMerged  int `json:"dirs_merged"`  // 被上层目标覆盖而省掉的
	DirsVisited int `json:"dirs_visited"` // 实际访问到的目录总数
	ListCalls   int `json:"list_calls"`   // 列目录请求次数 ≈ 本轮耗时的秒数（全局 1 秒读节流）

	// ---- 跳过的目录：**临时**与**永久**必须分开 ----
	//
	// 只有临时失败才值得「整轮不消费、下轮重来」。改造前这三类混在
	// DirsSkipped 一个计数里，于是一条永远不可能成功的事件（比如指向
	// 媒体库外的目录）会把整批事件永久钉死，每 30 秒重放一次整轮遍历，
	// 直到 7 天后被 pruneSyncEvents 强杀。
	DirsSkipped  int `json:"dirs_skipped"`   // 临时：读不到，下轮重试（唯一会阻止消费的）
	DirsOutside  int `json:"dirs_outside"`   // 永久：目录不在媒体库内，本工具不管
	DirsGone     int `json:"dirs_gone"`      // 永久：目录已在网盘上删除
	DirsNoParent int `json:"dirs_no_parent"` // 永久：事件没带父目录，定位不了
	// DirsWaiting 临时：目录事件到了、内容还没落地（115 侧复制/转存还在排队），
	// 扫出来是个空目录。等下一轮再看，同样阻止消费（见 incrempty.go）
	DirsWaiting int `json:"dirs_waiting"`

	// ---- 本轮结局 ----
	Interrupted bool   `json:"interrupted"`          // 被让路中断（整理等着用锁）
	YieldedTo   string `json:"yielded_to,omitempty"` // 让给了谁
	Consumed    bool   `json:"consumed"`             // 事件是否已标记消费、游标是否推进
	NotConsumed string `json:"not_consumed,omitempty"`
	PendingLeft int64  `json:"pending_left"` // 收尾时数据库里还剩多少条 pending
	StallRounds int    `json:"stall_rounds"` // 连续多少轮没消费（>0 就是在重放）
}

// RunIncrementalSync 增量同步 HTTP 入口
// POST /sync/incremental  body: {"cid":"...","local_path":"...","video_ext":[],"image_ext":[],"data_ext":[],"limit":1000}
func (h *Handler) RunIncrementalSync(c *gin.Context) {
	var req struct {
		Cid       string   `json:"cid"`
		LocalPath string   `json:"local_path"`
		VideoExt  []string `json:"video_ext"`
		ImageExt  []string `json:"image_ext"`
		DataExt   []string `json:"data_ext"`
		Limit     int      `json:"limit"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
		return
	}
	// 进任务队列（执行时再 normalizeIncrParams）：此前在请求里等锁同步跑，撞上后台任务就 409
	job, err := enqueueJob(h.DB, jobSpec{Kind: "incr", Title: "手动增量同步", DedupeKey: "incr",
		Source: "web", Priority: jobPriorityManual, Params: jobParams{Sync: &syncJobParams{
			Cid: req.Cid, LocalPath: req.LocalPath, VideoExt: req.VideoExt, ImageExt: req.ImageExt, DataExt: req.DataExt,
		}}})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.queuedReply(c, job, "增量同步")
}

func normalizeIncrParams(cid, localPath string, videoExt, imageExt, dataExt []string, limit int) incrParams {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	if !mediaRootLegacyForTests || localPath == "" {
		localPath = mediaRoot() // 本地根固定（mediaroot.go）：请求与排队任务里带的旧路径不认
	}
	if cid == "" {
		cid = "0"
	}
	return incrParams{Cid: cid, LocalPath: localPath, VideoExt: videoExt, ImageExt: imageExt, DataExt: dataExt, Limit: limit}
}

// executeIncrementalSync 增量同步核心。
//
// **职责边界**：只处理 115 端的**外部变更** —— 手机/客户端上传、离线下载完成、
// 网页端的删除与改名。自动整理已经是一条龙流水线（识别 → 搬移 → 写 STRM →
// 刮削），它自己的产物不经过这里：整理做的每次 move/rename 都登记进
// EventSuppress，事件绕回来时在下面被跳过（peekSuppressed）。
//
// 两阶段（CMS 同款）：
// 阶段一：小批量分页拉取生活事件并落库去重（SyncEvent 表，事件 id 唯一，永不丢失）
// 阶段二：按时间正序应用事件——新增类定向重遍历受影响目录；
//
//	move/rename/delete 基于本地文件台账（SyncedFile）精确执行
func (h *Handler) executeIncrementalSync(p incrParams) (*incrSummary, error) {
 defer h.syncLocalDirectoryLibraries()
 onlyLocal:=len(loadLibraries())>0;for _,lib:=range loadLibraries(){if !vicetkIsLocalLib(lib){onlyLocal=false;break}};if onlyLocal{return &incrSummary{},nil}
	// 媒体目录没挂上时不同步（mediaroot.go）：写进一个容器里的空目录，重启就没了
	if prob := mediaRootProblem(); prob != "" {
		return &incrSummary{}, fmt.Errorf("%s", prob)
	}
	d, err := h.newIncrDeps()
	if err != nil {
		return &incrSummary{}, err
	}
	return h.executeIncrementalSyncWith(d, p)
}

// executeIncrementalSyncWith 增量同步主流程。外部依赖全部经 incrDeps 进出
// （见 incrdeps.go），测试传桩即可整体覆盖
func (h *Handler) executeIncrementalSyncWith(d incrDeps, p incrParams) (sum *incrSummary, err error) {
	defer SetTaskProgress("") // 结束清进度（含错误路径）
	sum = &incrSummary{}
	// acct 哪个账号的增量（incracct.go）：别的账号不动主号的状态页快照、门禁与停滞计数
	acct := incrAcctOf(d)
	// 每一轮都记一份快照给状态页——包括熔断和失败的那些轮，
	// 「为什么没动静」正是要靠它们回答
	defer func() {
		if acct == acctMain {
			noteIncrRound(sum, err)
		}
	}()

	// 轮次号：日志里所有 [同步#N] 都属于这一轮。
	// 同一批内容连着出现在几个轮次号里 = 事件没消费掉在重放（见 incrtrace.go）
	lg := newIncrRound()
	if acct != acctMain {
		lg.tag = fmt.Sprintf("[同步#%d·账号%d]", lg.id, acct)
	}
	sum.Round = lg.id
	incrStart := time.Now()

	// ---- 作用域计算与配置体检（先于事件拉取：配置错误时熔断，不消费任何事件）----
	// 媒体库：p.Cid 是主库，其余库取自配置（libroots.go）。每个库的根目录名是它的 STRM 路径第一层
	libs, err := resolveIncrLibs(d, p.Cid)
	if err != nil {
		// 媒体库 cid 无效/未配置（如全量同步配置缺 cid 时默认 "0"）：
		// 所有事件都会被判为 other 静默吞掉并标已消费 → STRM 永久缺失。
		// 多个库时任何一个解析不出都一样：它里面的变化会被当成库外吞掉。
		// 熔断本轮，事件原样留待配置修正
		lg.infof("⚠⚠ %v，增量同步中止（事件未消费）。请到「账号与媒体库」确认媒体库目录配置", err)
		return sum, fmt.Errorf("%v，增量同步中止（事件未消费，修正配置后重试即可补上）", err)
	}
	var excludedAbs []string
	var orgCfgRaw struct {
		Existing  string `json:"existing"`
		Redundant string `json:"redundant"`
	}
	// 空配置（还没进过自动整理页保存）直接走默认值，别拿空串喂 Unmarshal 刷「unexpected end of JSON input」
	if raw := d.setting("org-basic"); strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &orgCfgRaw); err != nil {
			lg.infof("○ 整理配置解析失败（使用默认值）: %v", err)
		}
	}
	var shareCfgRaw struct {
		Folder string `json:"folder"`
	}
	_ = json.Unmarshal([]byte(d.setting("share")), &shareCfgRaw)
	excludeCids := []string{shareCfgRaw.Folder, orgCfgRaw.Existing, orgCfgRaw.Redundant}
	if acct != acctMain {
		// 别的账号：它自己网盘里的已存在 / 冗余（orgconfigv2.go 的 acct_ws，整理时建的）
		all := map[string]acctWS{}
		_ = json.Unmarshal([]byte(d.setting(acctWorkspaceKey)), &all)
		ws := all[fmt.Sprint(acct)]
		excludeCids = []string{ws.Existing, ws.Redundant}
	}
	// 各库的转存/待整理文件夹（V2）同样不是库内容（validateLibraries 不许它们放进库里，这里只是保险）
	for _, l := range loadLibraries() {
		if l.Account == acct && l.StagingCid != "" {
			excludeCids = append(excludeCids, l.StagingCid)
		}
	}
	for _, cid := range excludeCids {
		if cid != "" {
			if a := d.absPath(cid); a != "" {
				excludedAbs = append(excludedAbs, strings.TrimSuffix(a, "/"))
			}
		}
	}
	// 熔断体检：工作区（待整理/已存在/冗余/转存）若覆盖了整个媒体库
	//（如待整理选在库根或库的上层），排除区判定会吞掉所有库内事件。
	// 直接中止本次增量——事件一条都不拉取消费，修正配置后原样补上
	for _, ex := range excludedAbs {
		for _, l := range libs {
			if strings.HasPrefix(l.abs+"/", ex+"/") {
				lg.infof("⚠ 整理目录（%s）把整个媒体库（%s）都包含进去了，这样会误删文件，增量同步已暂停。请到设置里把转存/待整理、已存在、冗余目录改到媒体库外面", ex, l.abs)
				return sum, fmt.Errorf("配置错误：工作区目录 %s 覆盖了整个媒体库 %s，增量同步中止（事件未消费，修正配置后重试即可补上）", ex, l.abs)
			}
		}
	}

	// 此处原有 3 秒「沉淀延迟」，是为「整理刚搬完文件、事件还没落库」准备的。
	// 整理改成一条龙自己落盘之后，增量只处理 115 端的外部变更（手机上传、
	// 离线下载、网页端删改）——这些事件被我们拉到时早就稳定了，没有上游要等
	SetTaskProgress("正在获取网盘最近的改动…")

	// ---- 阶段一：按游标拉一轮，落库去重 ----
	// 游标（事件 id）命中即停，日常一轮 1 次请求；DB 去重仍然保留作为第二道保险，
	// 游标万一出错也不会导致重复落盘。
	// 拉取失败重试：30 秒 × 3 次（网络抖动/瞬时风控不该让整轮作废，qmediasync 同款）
	d.ensureLifeGate()
	cur := parseLifeCursor(d.setting("incr-cursor"))
	var events []lifeEvent
	nextCur := cur
	{
		var lastErr error
		for attempt := 1; attempt <= 3; attempt++ {
			evs, nc, err := d.lifeEvents(cur, p.Limit)
			if err == nil {
				events, nextCur, lastErr = evs, nc, nil
				break
			}
			lastErr = err
			lg.infof("事件拉取失败（第 %d/3 次）: %v", attempt, err)
			if attempt < 3 {
				time.Sleep(incrRetryDelay)
			}
		}
		if lastErr != nil {
			return sum, fmt.Errorf("拉取生活事件失败（已重试 3 次）: %w", lastErr)
		}
	}
	if acct == acctMain {
		noteLifeRound(len(events))
	}
	sum.EventsTotal = len(events)

	batch := make([]model.SyncEvent, 0, len(events))
	for _, ev := range events {
		if ev.ID == "" {
			continue
		}
		ts, _ := strconv.ParseInt(strings.TrimSpace(ev.Time), 10, 64)
		// pick_code 与 file_category 一起落库：此前 pick_code 只在内存 map 里活一轮，
		// 上轮中断残留的事件重新消费时它已经丢了，零遍历优化白白失效
		batch = append(batch, model.SyncEvent{
			EventID: acctEventID(acct, ev.ID), Account: acct, Type: ev.Type, FileID: ev.FileID,
			FileName: ev.FileName, Cid: ev.Cid, Size: ev.Size, EventTime: ts,
			PickCode: ev.PickCode, FileCat: ev.FileCat,
		})
	}
	// 只有真正新插入的行才进 pending——此前是把整页都塞进去，
	// 同页已 applied 的历史事件会跟着被重放（见 insertSyncEvents 注释）
	pending := insertSyncEvents(h.DB, batch)
	sum.EventsFresh = len(pending)

	// 恢复上轮中断遗留的 pending 事件：拉取中途失败/进程重启后已落库的事件
	// 会永久滞留 pending，无人再消费。
	// 这条查询会把本轮刚插入的行一起捞出来（它们状态也是 pending），必须去重
	var stale []model.SyncEvent
	h.DB.Where("status = ? AND account = ?", "pending", acct).Order("event_time").Find(&stale)
	pending = mergePendingEvents(stale, pending)
	sum.EventsPending = len(pending)
	// 溯源第一行：本轮要处理的事件是**从哪来的**。
	// 新增 0 条、待处理一大批 = 在重放上轮没消费掉的积压，不是网盘上真有这么多变化
	if len(pending) > 0 {
		lg.infof("▶ 本轮网盘变动：接口拉到 %d 条，其中新事件 %d 条，加上遗留共 %d 条待处理",
			sum.EventsTotal, sum.EventsFresh, len(pending))
	}

	// 事件按时间正序应用（接口返回最新在前）
	sort.SliceStable(pending, func(i, j int) bool { return pending[i].EventTime < pending[j].EventTime })

	SetTaskProgress(fmt.Sprintf("应用事件：%d 条", len(pending)))
	// ---- 阶段二：应用事件 ----
	filter := &syncFilter{
		videoExts: buildExtSet(p.VideoExt),
		assetExts: buildExtSet(append(append([]string{}, p.ImageExt...), p.DataExt...)),
	}
	filter.assetExts[".nfo"] = true
	isMedia := func(name string) bool {
		ext := strings.ToLower(path.Ext(name))
		return filter.videoExts[ext] || filter.assetExts[ext]
	}

	scopeOfAbs := func(abs string) string {
		if abs == "" {
			return "unknown"
		}
		abs = strings.TrimSuffix(abs, "/")
		// 排除区判断必须先于媒体库：待整理/已存在/冗余通常建在媒体库根目录内部，
		// 先判 library 会把它们整个吞进"library"作用域，导致冗余目录被重遍历生成 STRM
		for _, ex := range excludedAbs {
			if strings.HasPrefix(abs+"/", ex+"/") {
				return "excluded"
			}
		}
		if _, _, ok := libs.at(abs); ok {
			return "library"
		}
		return "other"
	}
	scopeOf := func(cid string) string {
		if cid == "" || cid == "0" {
			return "unknown"
		}
		return scopeOfAbs(d.absPath(cid))
	}

	// localRelOf 网盘绝对路径 → 本地相对路径（含库名前缀）；不在任何库内返回 false
	localRelOf := libs.localRelOf

	// ---- 「移出媒体库」判定用的 Emby 媒体库目录（2026-12-05）----
	//
	// 网盘上的「媒体库」有两套口径：incrLibSet 是**同步根**（VICETK 只挂一个 /ESrtm，
	// 动漫电影 / 中文电视剧 是它下面的一级分类），Emby 里的媒体库才是后者。
	// 按同步根判，「动漫电影/某片 → 根目录」永远算「库内改名」：本地 STRM 跟着搬到根目录、
	// Emby 条目当改名清掉、TG 一句删除都没有，封面也不重画（2026-12-05 现场：星河战队：入侵）。
	// 所以这里问 Emby 要媒体库目录：旧位置在某个库里、新位置一个都不在 = 移出媒体库。
	// Emby 没配 / 一个库都取不到时返回 ok=false，调用方回退到同步根口径（老行为）
	var (
		embyLibFolders []embyMediaFolder
		embyLibLoaded  bool
	)
	embyLibOf := func(localAbs string) (string, bool) {
		cfg, ok := loadEmbyRefreshCfg()
		if !ok || !cfg.enabled() {
			return "", false
		}
		if !embyLibLoaded {
			embyLibLoaded = true
			embyLibFolders = embyMediaFolders(cfg) // 一轮最多一次，且只有目录搬家时才会走到
		}
		if len(embyLibFolders) == 0 {
			return "", false // 取不到库列表：判不了，别乱判
		}
		return embyLibNameOf(embyPathOf(cfg, localAbs), embyLibFolders)
	}
	// movedOutOfLibrary 目录从 oldPanAbs 搬到 newPanAbs 后，是不是搬出了所有 Emby 媒体库
	movedOutOfLibrary := func(oldPanAbs, newPanAbs string) bool {
		if oldPanAbs == "" || newPanAbs == "" {
			return false
		}
		oldRel, ok1 := localRelOf(oldPanAbs)
		newRel, ok2 := localRelOf(newPanAbs)
		if !ok1 || !ok2 || oldRel == "" || newRel == "" || libs.isRoot(oldRel) {
			return false
		}
		oldLib, oldOK := embyLibOf(filepath.Join(p.LocalPath, filepath.FromSlash(oldRel)))
		newLib, newOK := embyLibOf(filepath.Join(p.LocalPath, filepath.FromSlash(newRel)))
		if !oldOK || !newOK {
			return false // 判不了，交给调用方按同步根口径兜底
		}
		return oldLib != "" && newLib == ""
	}

	// 删除与移动旧路径单独收集，避免新增目录或同步根覆盖实际清理范围。
	// 网盘上真删掉的（panDeleted）与改名 / 移动清掉的旧位置（deletedPaths）分开：
	// 前者要让用户收到删除通知，后者只是同一份内容换了地方
	var deletedPaths []string
	var panDeleted []string
	var relocatedPaths []string
	// relocatedRels 是 relocatedPaths 的本地相对路径版（含库名）：
	// 整目录搬过来之后重建的 STRM 要按它排除掉，别当成新片交给自动刮削
	var relocatedRels []string
	// 库内改名/移动命中台账的 fid：这些文件在库里本来就有，重建出来的 STRM
	// 只是换了个名字，Emby 随后推回来的 library.new 不是新片入库
	renameEchoFids := map[string]bool{}
	// relocateDir 目录改名/移动：本地跟着搬。oldPanAbs 来自路径缓存，
	// 拿不到就返回 false 让调用方回退重遍历
	relocateDir := func(ev model.SyncEvent, oldPanAbs string) bool {
		if oldPanAbs == "" || ev.FileName == "" {
			return false
		}
		parent := d.absPath(ev.Cid)
		if parent == "" {
			return false
		}
		oldRel, ok1 := localRelOf(oldPanAbs)
		newRel, ok2 := localRelOf(strings.TrimSuffix(parent, "/") + "/" + ev.FileName)
		if !ok1 || !ok2 {
			return false
		}
		if !h.relocateLocalDir(oldRel, newRel, p.LocalPath) {
			return false
		}
		newAbs := filepath.Join(p.LocalPath, filepath.FromSlash(newRel))
		deletedPaths = append(deletedPaths, filepath.Join(p.LocalPath, filepath.FromSlash(oldRel)))
		relocatedPaths = append(relocatedPaths, newAbs)
		relocatedRels = append(relocatedRels, newRel)
		// 目录只是换了名字/位置，里面还是原来那批片子：现在就打标记，
		// 免得 Emby 的实时监控抢在本轮收尾之前把 library.new 推回来
		markEmbyRenamed(newAbs)
		return true
	}

	// 本轮受影响的最浅目录（Emby 定向刷新用，传库根=全刷）。
	// 各处传入的都必须是【含库名前缀】的本地相对路径，
	// 否则刷新路径会少一层、指到一个不存在的目录上。
	// 按库各记一个：几个 115 媒体库常常对应 Emby 里不同的库，只刷其中最浅的那个会漏掉别的库
	shallowest := map[string]string{} // 库名 → 最浅目录
	noteShallow := func(rel string) {
		if rel == "" {
			return
		}
		lib, _ := splitLibRel(rel)
		if cur, ok := shallowest[lib]; !ok || len(rel) < len(cur) {
			shallowest[lib] = rel
		}
	}

	// 本轮真正新写的 STRM（台账相对路径）：同步后自动刮削按它找片目。
	// 只收 wrote 的 —— 本地已有、内容一致的不算，否则任何一次重复遍历都会把整个目录重刮一遍；
	// 改名回声也不收：那是同一部片换了文件名，不是新片目
	var newStrms []string

	// 本轮命中抑制表的 fid：事件成功消费后才把这些标记清掉
	var suppressedHits []string

	// 每条事件最后怎么处理的（SyncEvent.Note），消费时一起写回，给状态页的最近事件看。
	// 「不涉及媒体库」的分支有好几处，各自 sum.Ignored++ 之后 continue，
	// 所以不在每处插一行，而是看这条事件处理期间 Ignored 有没有涨
	notes := map[string]string{}
 unresolvedMoves:=map[string]bool{}
	noteEv, noteIg := "", 0
	flushNote := func() {
		if noteEv != "" && sum.Ignored > noteIg && notes[noteEv] == "" {
			notes[noteEv] = "outside"
		}
		noteEv = ""
	}

	// ---- 回退目录遍历的目标集合 ----
	//
	// 遍历是整条链路上最贵的动作（每列一次目录 = 一次 115 请求 + 1 秒节流），
	// 所以「遍历多大范围」直接决定这一轮跑多久、把任务锁攥多久。
	// 目标分两种，判据是**这条事件的内容到底在哪一层**：
	//
	//   浅（deep=false）：文件级事件。事件的 cid 就是那个文件的父目录，
	//     文件一定在这一层，没有任何理由往下钻。改造前一律深遍历，于是
	//     「往 影视/剧集 里丢了一个文件」这种事件会把整个 剧集 分类
	//     （成百上千个目录）重扫一遍，一轮几十分钟锁不放。
	//   深（deep=true）：目录级事件（新建目录/整目录转存/目录改名移动回退），
	//     内容全在子树里，必须递归。注意这里取的是**目录自己的 file_id**，
	//     不是它的父目录 cid —— 改造前目录改名回退遍历的是父目录，
	//     父目录要是分类目录甚至库根，一次改名就等于全库重扫。
	type fallbackTarget struct {
		cid          string
		deep         bool
		newDirectory bool   // 只有纯new_folder可在结构边界仅建目录、不遍历
		reason       string // 溯源：哪条事件把它带进来的
	}
	dirSet := map[string]*fallbackTarget{}
	// 零遍历清单：事件自带 pick_code 时直接用事件数据生成 strm，
	// 不再重遍历受影响目录（CMS 同款；无 pick_code 的事件回退 dirSet 遍历）
	type preciseFile struct {
		ev model.SyncEvent
	}
	var precise []preciseFile
	// addFallback 登记一个回退遍历目标。why 只用于日志溯源
	addFallback := func(cid string, deep bool, ev model.SyncEvent, why string) {
		if cid == "" || cid == "0" {
			// 事件没带父目录：定位不了，而且**永远**定位不了。
			// 改造前它会以空 cid 进遍历队列，随后被判成「不在媒体库内」计进
			// DirsSkipped，把整批事件永久钉死在重放里——这是最隐蔽的一条
			sum.DirsNoParent++
			lg.infof("○ 事件里没有可用的目录 id，定位不了，已跳过（类型=%s 文件=%s file_id=%s 父目录=%q%s）。"+
				"不影响本轮其它事件；如发现媒体库缺内容，跑一次全量同步即可补齐",
				ev.Type, ev.FileName, ev.FileID, ev.Cid, why)
			return
		}
		if t := dirSet[cid]; t != nil {
			t.newDirectory = t.newDirectory && ev.Type == evNewFolder
			t.deep = t.deep || deep // 同一目录既有文件级又有目录级事件：按深的算
			return
		}
		dirSet[cid] = &fallbackTarget{
			cid: cid, deep: deep, newDirectory: ev.Type == evNewFolder,
			reason: fmt.Sprintf("%s/%s%s", ev.Type, ev.FileName, why),
		}
	}

	// ---- 让路 ----
	//
	// 这一轮从头到尾都攥着任务互斥锁，而它有三段都可能很长：
	// 逐条事件推导路径（未命中缓存就是一次 115 请求 + 1 秒节流）、
	// 零遍历落盘（附属文件要取直链下载）、回退目录遍历。
	// 任何一段里只要有别的任务在排队，就地收工：增量是幂等的，
	// 没消费完的事件下一轮原样重来；而整理错过这把锁要等 10 分钟起步
	yieldReason := func() string {
		who, ok := taskMu.YieldRequested()
		if !ok {
			return ""
		}
		return who
	}
	yieldNow := func(stage string) bool {
		why := yieldReason()
		if why == "" {
			return false
		}
		sum.Interrupted, sum.YieldedTo = true, why
		lg.infof("⏸ 让路给 %s（中断于%s，事件保持待处理，下轮原样重来）", why, stage)
		return true
	}

	for i, ev := range pending {
		if i%50 == 0 {
			SetTaskProgress(fmt.Sprintf("处理网盘变化 %d/%d 条…", i+1, len(pending)))
		}
		if yieldNow(fmt.Sprintf("第 %d/%d 条事件", i+1, len(pending))) {
			break
		}
		flushNote()
		noteEv, noteIg = ev.EventID, sum.Ignored
		// 路径缓存维护必须在抑制检查【之前】：网盘侧的事实已经变了，
		// 与本地怎么处理无关。整理自产的目录搬移也会绕回来，那些事件下面会被跳过，
		// 跳过前不更新缓存的话，缓存就永久停在旧路径上——已搬进冗余的目录
		// 还被算在媒体库里，守卫与作用域判定跟着一起错
		movedFrom := ""
		goneAbs := "" // 被删目录在缓存里最后记下的位置
		if ev.FileID != "" {
			switch {
			case ev.Type == evFolderRename || (ev.FileCat == "0" && (ev.Type == evMove || ev.Type == evMoveImage)):
				if parent := d.absPath(ev.Cid); parent != "" && ev.FileName != "" {
					if old, ok := d.dirMoved(ev.FileID, strings.TrimSuffix(parent, "/")+"/"+ev.FileName); ok {
						movedFrom = old
					}
				}
			case ev.Type == evDelete && ev.FileCat == "0":
				goneAbs = d.dirGone(ev.FileID)
			}
		}

		// 整理自产的 move/rename：STRM 早在整理时就落好了，绕回来的事件直接跳过。
		// 只查不删——标记要留到本轮事件真的标成 applied 之后再清（见收尾处），
		// 否则中途放弃重来时标记已经没了，整理的产物会被当成外部变更处理掉
		if ev.FileID != "" && peekSuppressed(ev.FileID) {
			sum.Suppressed++
			suppressedHits = append(suppressedHits, ev.FileID)
			notes[ev.EventID] = "self"
			continue
		}
		switch ev.Type {
		case evUpload, evReceive, evCopy:
			// 作用域过滤：冗余/已存在等整理工作区的事件不监控
			sc := scopeOf(ev.Cid)
			if sc == "excluded" || sc == "other" {
				sum.Ignored++
				sum.Structural++
				continue
			}
			if isMedia(ev.FileName) {
				sum.Relevant++
				if ev.PickCode != "" && ev.Cid != "" && ev.FileID != "" {
					precise = append(precise, preciseFile{ev: ev})
				} else {
					// 文件级：只看父目录这一层
					addFallback(ev.Cid, false, ev, "（事件没带 pick_code）")
				}
			} else if ev.FileID != "" && ev.Cid == "" {
				// 没带父目录的非媒体条目，通常是整目录上传：按目录自身递归
				addFallback(ev.FileID, true, ev, "（按目录上传处理）")
				sum.Relevant++
			}
		case evNewFolder, evCopyFolder:
			// 作用域过滤：冗余/已存在等目录新增不监控
			if sc := scopeOf(ev.Cid); sc == "excluded" || sc == "other" {
				sum.Ignored++
				sum.Structural++
				continue
			}
			// 目录新增/复制（含整目录转存）：按目录自身加入受影响集合，内容在子树里 → 深
			if ev.FileID != "" {
				addFallback(ev.FileID, true, ev, "")
				sum.Relevant++
			}
		case evDelete:
			// 删目录先按目录自己的 id 认位置（缓存里记的），认不出才看事件的父目录。
			//
			// 2026-10-10 现场：网盘上删掉整理建的「剧名/Season 0」，事件的父目录定位不到媒体库内，
			// 落进下面的「只按台账名字匹配」，而库里每部剧都有 Season 0，按名字认不出是哪一个，
			// 静默跳过，本地 13 个 STRM 一直留着。名字核对是防缓存陈旧：改过名的对不上就不按它删
			//
			// 缓存里没有（升级前就在库里的老目录），事件的父目录也用不上：去回收站列表里找它原来的父目录。
			// 只对目录做 —— 文件有台账按 file_id 精确删；整理自己删的目录前面已按抑制跳过，不会走到这里
			if ev.FileCat == "0" && goneAbs == "" && scopeOf(ev.Cid) == "unknown" {
				if pcid := d.recycledParent(ev.FileID, ev.FileName, ev.EventTime); pcid != "" {
					if parent := d.absPath(pcid); parent != "" {
						goneAbs = strings.TrimSuffix(parent, "/") + "/" + ev.FileName
						lg.infof("○ 网盘删除了目录「%s」，事件没带可用的父目录，按回收站记录认出原位置：%s", ev.FileName, goneAbs)
					}
				}
			}
			if ev.FileCat == "0" && goneAbs != "" && path.Base(strings.TrimSuffix(goneAbs, "/")) == ev.FileName {
				switch scopeOfAbs(goneAbs) {
				case "excluded", "other":
					sum.Ignored++
					sum.Structural++
					continue
				case "library":
					// 媒体库根本身不跟：本地整库删掉的代价太大，交给失效 STRM 检测
					if rel, ok := localRelOf(strings.TrimSuffix(goneAbs, "/")); ok && !libs.isRoot(rel) {
						if removed, done := h.removeSyncedDir(p.LocalPath, rel); done {
							if removed != "" {
								panDeleted = append(panDeleted, removed)
								sum.Deleted++
							}
							sum.Structural++
							continue
						}
					}
				}
			}
			// 作用域过滤：待整理/已存在/冗余等非媒体库区域的删除不监控
			switch scopeOf(ev.Cid) {
			case "excluded", "other":
				sum.Ignored++
				continue
			case "library":
				// 精确删除：台账 → 路径推导（支持整目录删除与无台账的旧文件）
				if removed := h.removeSyncedItemIn(d, ev, libs, p.LocalPath, false, false); removed != "" {
					panDeleted = append(panDeleted, removed)
					sum.Deleted++
				}
			default: // unknown（cid=0 等）：仅按台账名称匹配，静默处理
				if removed := h.removeSyncedItemIn(d, ev, libs, p.LocalPath, true, false); removed != "" {
					panDeleted = append(panDeleted, removed)
					sum.Deleted++
				} else if removed := h.followByTitleName(d, ev, libs, p.LocalPath); removed != "" {
					// 第四条路：按目录名定位 + 115 反向确认（incrdeldir.go）
					panDeleted = append(panDeleted, removed)
					sum.Deleted++
				} else {
					sum.Ignored++
					// 删文件静默就行（库外的删除天天有）；删目录要说一声，
					// 否则用户删了库里的目录、本地 STRM 留着，日志里一个字都没有（2026-10-10 现场）
					if ev.FileCat == "0" {
						lg.infof("○ 网盘删除了目录「%s」，但认不出它在哪（事件没带可用的父目录，路径缓存与回收站里都没认出这个目录），本地没有处理。"+
							"若它在媒体库内，残留的 STRM 可由全量同步的失效 STRM 检测找出；"+
							"全量同步同时会记下库里每个目录的位置，之后再删就认得出了", ev.FileName)
					}
				}
			}
			sum.Structural++
		case evMove, evMoveImage, evRename:
			// 移动 / 改名 = 删除旧位置 > 新增新位置。
			//
			// 先处理「删除」那一半。新位置落在库外（搬进「冗余」「已存在」、普通目录，
			// 或者干脆搬到同步根这种所有媒体库之外的地方）时根本没有「新增」可言，
			// 只剩删除：本地旧树整棵收掉。
			// 不做的话，把库里一部剧搬到冗余目录后，海报墙会一直显示它、
			// 失效 STRM 检测也找不到它（台账还在、本地文件也还在），只能手删
			//
			// 新位置是不是「库外」有两套口径（见上面 movedOutOfLibrary）：
			// 同步根之外（老口径）+ 所有 Emby 媒体库之外（VICETK 单根部署下才算得准）
			newPanAbs := strings.TrimSuffix(d.absPath(ev.Cid), "/") + "/" + ev.FileName
			outOfLib := ev.FileCat == "0" && movedFrom != "" &&
				(scopeOf(ev.Cid) != "library" || movedOutOfLibrary(movedFrom, newPanAbs))
			if outOfLib {
				if oldRel, ok := localRelOf(movedFrom); ok && oldRel != "" && !libs.isRoot(oldRel) && scopeOfAbs(movedFrom) == "library" {
					if removed, done := h.removeSyncedDir(p.LocalPath, oldRel); done {
						if removed != "" {
							// 移出媒体库 = 库里少了这部片（用户在网盘上把它挪去 云下载/冗余/根目录）。
							// 按「网盘删除」通知：此前记在 deletedPaths（改名回声那一类），
							// 用户把整部片挪走，TG 上一句都没有（2026-12-05 现场：入侵华尔街、星河战队：入侵）
							panDeleted = append(panDeleted, removed)
							sum.Moved++
						}
						lg.infof("○ 网盘上「%s」被移出媒体库（现在在 %s），本地旧目录已跟着收掉",
							path.Base(oldRel), strings.TrimSuffix(d.absPath(ev.Cid)+"/"+ev.FileName, "/"))
						sum.Structural++
						continue
					}
				}
			}
			if ev.FileCat == "0" && (movedFrom == "" || scopeOfAbs(movedFrom)!="library") && scopeOf(ev.Cid) != "library" {
                if removed,resolved:=h.resolveMovedTitle(d,ev,libs,p.LocalPath);resolved{if removed!=""{panDeleted=append(panDeleted,removed);sum.Moved++}else{sum.Ignored++;notes[ev.EventID]="confirmed-source-present"};sum.Structural++;continue}
                unresolvedMoves[ev.EventID]=true
                notes[ev.EventID]="unresolved-move"
				// 旧位置无法可靠定位：保持pending，下轮重试，不按名称猜删。
				lg.infof("○ 网盘上的目录「%s」被移到了库外，但认不出它原来在库里的位置（路径缓存里没有这个目录），本地可能残留旧 STRM；"+
					"事件保留待重试；全量同步的失效 STRM 检测可辅助定位", ev.FileName)
                continue
			}
			// 目录整体移动：本地目录直接搬过去 + 台账换前缀，零 115 请求。
			// 台账按 file_id 存的是文件行，目录的 fid 不在里面，
			// 走 removeSyncedItem 永远清不掉旧树（改造前就是这样）
			if ev.FileCat == "0" && relocateDir(ev, movedFrom) {
				sum.Moved++
				if newRel, ok := localRelOf(strings.TrimSuffix(d.absPath(ev.Cid), "/") + "/" + ev.FileName); ok {
					noteShallow(newRel)
				}
				sum.Structural++
				continue
			}
			// 移动/改名：清理旧位置只按台账精确匹配（事件的 Cid/FileName 均为
			// 新位置信息，模糊删除会误删库内同名字幕树），新位置精确重建或回退遍历
			if removed := h.removeSyncedItemIn(d, ev, libs, p.LocalPath, true, true); removed != "" {
				deletedPaths = append(deletedPaths, removed)
				sum.Moved++
				// 旧位置在台账里 = 这个文件本来就在库内，只是改了名/挪了地方。
				// 没命中台账的是「从库外搬进来」，那才是真入库
				if ev.FileID != "" {
					renameEchoFids[ev.FileID] = true
				}
				// 新位置能当场推出来就先标上：直推落盘在下面还会标一次（幂等），
				// 但事件没带 pick_code 而落到回退遍历时，那里就没人标了
				if l, base, ok, err := libs.dirRel(d, ev.Cid); err == nil && ok && ev.FileName != "" {
					newRel := path.Join(l.name, base, ev.FileName)
					if ev.FileCat != "0" && isMedia(ev.FileName) {
						newRel = strmRelOf(newRel)
					}
					markEmbyRenamed(filepath.Join(p.LocalPath, filepath.FromSlash(newRel)))
				}
			}
			if ev.Cid != "" && scopeOf(ev.Cid) == "library" {
				switch {
				case ev.FileCat == "0" && ev.FileID != "":
					// 目录搬过来了但本地跟不动（缓存里没有旧路径）：
					// 要重扫的是**这个目录自己**在新位置的内容，不是它的父目录。
					// 改造前这里落到 fallbackDir(ev.Cid)，父目录是分类目录时
					// 一次目录改名就触发一次整分类重扫
					addFallback(ev.FileID, true, ev, "（本地跟不动，重扫新位置）")
				case ev.PickCode != "" && ev.FileID != "" && isMedia(ev.FileName):
					precise = append(precise, preciseFile{ev: ev}) // 移入媒体库：事件直推重建
				default:
					addFallback(ev.Cid, false, ev, "（移入媒体库）")
				}
			}
			sum.Structural++
		case evFolderRename:
			// 目录改名。路径缓存已在循环开头按子树重定位过（不再整表清空）
			if ev.Cid != "" {
				if sc := scopeOf(ev.Cid); sc == "excluded" || sc == "other" {
					sum.Ignored++
					sum.Structural++
					continue
				}
				// 本地目录直接改名 + 台账换前缀；旧路径拿不到才回退重遍历，
				// 那种情况下旧名子树会残留，交给失效 STRM 检测
				if relocateDir(ev, movedFrom) {
					sum.Moved++
					if newRel, ok := localRelOf(strings.TrimSuffix(d.absPath(ev.Cid), "/") + "/" + ev.FileName); ok {
						noteShallow(newRel)
					}
				} else {
					// 同上：重扫改名后的这个目录本身，不是它的父目录
					addFallback(ev.FileID, true, ev, "（改名后本地跟不动，重扫新位置）")
				}
			}
			sum.Structural++
		default:
			sum.Structural++
			// VICETK：已知无害的事件（115 网页素材/图床/聊天图片上传等，与媒体库
			// 无关）静默消费：连 vlog 都不打——网页版逛一下图墙就是几十条，纯噪音。
			// 账单里用 Ignored 计数汇总；别的未知类型保留逐条日志（真有新事件类型时能看到）。
			if harmlessIncrEvents[ev.Type] {
				sum.Ignored++
				continue
			}
			lg.vlogf("○ 未处理的事件: 类型=%s 文件=%s", ev.Type, ev.FileName)
		}
	}

	// ---- 零遍历落盘：事件自带 pick_code 的精确处理（无目录遍历） ----
	preciseDone := 0 // 实际处理掉的条数（中途让路时会少于 len(precise)），账单要报真数
	{
		domain, format, keepExt, skipExist := d.strmConfig()
		for i, pf := range precise {
			// 事件循环里已经让路了就不再开工；落盘中途也随时可以停
			if sum.Interrupted || yieldNow(fmt.Sprintf("直推第 %d/%d 个文件", i+1, len(precise))) {
				break
			}
			ev := pf.ev
			lib, base, ok, err := libs.dirRel(d, ev.Cid)
			if err != nil || !ok {
				addFallback(ev.Cid, false, ev, "（直推时推导不出路径）") // 回退目录遍历
				continue
			}
			libName := lib.name
			rel := path.Join(libName, base, ev.FileName)
			f := remoteFile{
				Fid:      ev.FileID,
				Name:     ev.FileName,
				Path:     path.Join(libName, base),
				Size:     ev.Size,
				PickCode: ev.PickCode,
				Acct:     acct, // 别的账号：台账 Account 与直链 /d/{账号}~{pickcode}（incracct.go）
			}
			preciseDone++
			ext := strings.ToLower(path.Ext(ev.FileName))
			switch {
			case filter.videoExts[ext]:
				strmRel, wrote, err := writeStrm(p.LocalPath, domain, format, keepExt, skipExist, f)
				if err != nil {
					lg.infof("零遍历 strm 失败 %s: %v", rel, err)
					addFallback(ev.Cid, false, ev, "（直推写 strm 失败）")
					continue
				}
				upsertSyncedFile(h.DB, f, strmRel, "video")
				strmAbs := filepath.Join(p.LocalPath, filepath.FromSlash(strmRel))
				if renameEchoFids[ev.FileID] {
					markEmbyRenamed(strmAbs)
				} else if wrote {
					markEmbyFreshAdded(strmAbs)
					newStrms = append(newStrms, strmRel)
				}
				if wrote {
					sum.StrmCreated++
				} else {
					sum.StrmExisting++
				}
				sum.Videos++
				noteShallow(path.Join(libName, base))
			case filter.assetExts[ext]:
				switch err := d.downloadAsset(f, p.LocalPath); {
				case err == nil:
					upsertSyncedFile(h.DB, f, rel, "asset")
					sum.AssetsDownloaded++
				case errors.Is(err, errAssetExists):
					// 本地已有实体：只补台账，不重复下载
					upsertSyncedFile(h.DB, f, rel, "asset")
					sum.AssetsSkipped++
				case errors.Is(err, errAssetLocalGone):
					// 本站回传上去、本地随后被删的元数据：不拉回来，也不记台账（网盘那份交给深度删除）
					lg.vlogf("○ 不下载 %s：本站从本地回传上去的，本地已删除", rel)
					sum.AssetsSkipped++
				default:
					sum.AssetsFailed++
				}
				noteShallow(path.Join(libName, base))
			}
		}
		if len(precise) > 0 {
			lg.vlogf("零遍历模式: 事件直推 %d 个文件（回退目录遍历 %d 个）", len(precise), len(dirSet))
		}
	}

	// ---- 受影响目录：定位相对路径 + 祖先去重 ----
	//
	// 这里的分类是整条链路的正确性关键：定位失败分**临时**与**永久**两种，
	// 只有临时失败才该让整轮不消费、下轮重来（见 incrSummary 上的注释）
	type targetDir struct {
		lib               incrLib
		cid, base, reason string
		deep              bool
	}
	// label 日志里的目录：多个库时带上库名，否则两个库的「剧集/X」分不清
	label := func(t targetDir) string {
		if len(libs) > 1 {
			return path.Join(t.lib.name, t.base)
		}
		return orRootLabel(t.base)
	}
	var targets []targetDir
	boundaryLayout := loadLibCategoryLayout()
	for cid, ft := range dirSet {
		// 定位本身就要打 115（缓存没命中时一次一秒），同样要能让路
		if sum.Interrupted || yieldNow("定位受影响目录") {
			break
		}
		lib, base, ok, err := libs.dirRel(d, cid)
		switch {
		case errors.Is(err, errDirGone):
			// 永久：目录被删掉之后残留的定位请求，重试永远不会成功。
			// 判据是 errDirGone —— 新接口对已删除的 cid 不报错，
			// 是 fetch115Ancestors 自己校验末元素 cid 得出的结论
			sum.DirsGone++
			lg.infof("○ 网盘目录已被删除，跳过相关变化（cid=%s 来源=%s）", cid, ft.reason)
			continue
		case err != nil:
			// 临时：网络抖动 / 瞬时风控。只有这一类值得整轮不消费、下轮重来
			sum.DirsSkipped++
			lg.infof("⚠ 暂时读不到网盘目录位置（cid=%s 来源=%s）: %v", cid, ft.reason, err)
			continue
		case !ok:
			// 永久：目录在媒体库外（转存区、别的网盘目录……），本工具本来就不管它。
			// 改造前这一条是**静默**计进 DirsSkipped 的，于是一条这样的事件
			// 就能把整批事件永久钉死：每 30 秒重放一遍整轮遍历，
			// 直到 7 天后被 pruneSyncEvents 强杀。现在它只记账、不阻塞消费
			sum.DirsOutside++
			lg.infof("○ 目录不在媒体库内，不处理（cid=%s 网盘路径=%s 媒体库=%s 来源=%s）",
				cid, orUnknownPath(d.absPath(cid)), libs.absList(), ft.reason)
			continue
		}
		if !incrTitleBoundary(boundaryLayout, path.Join(lib.name, base)) {
			if ft.newDirectory {
				if err := prepareSyncLibraryRoot(p.LocalPath, path.Join(lib.name, base)); err != nil {
					sum.DirsSkipped++
					lg.infof("⚠ 新建目录镜像失败：%s: %v", path.Join(lib.name, base), err)
				} else {
					sum.Structural++
					lg.infof("○ 新建结构目录已镜像：%s（不遍历，影片由独立事件处理）", path.Join(lib.name, base))
				}
				continue
			}
			sum.DirsSkipped++
			lg.infof("⚠ 增量边界拒绝遍历库根/分类/未识别目录：%s；需配置片目布局，不扩大扫描（来源=%s）", path.Join(lib.name, base), ft.reason)
			continue
		}
		targets = append(targets, targetDir{lib: lib, cid: cid, base: base, deep: ft.deep, reason: ft.reason})
	}
	// 浅路径在前；同一路径上深遍历在前（深的能覆盖浅的，反过来不行）
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].lib.name != targets[j].lib.name {
			return targets[i].lib.name < targets[j].lib.name
		}
		if targets[i].base != targets[j].base {
			return targets[i].base < targets[j].base
		}
		return targets[i].deep && !targets[j].deep
	})
	var uniqTargets []targetDir
	for _, t := range targets {
		covered := false
		for _, u := range uniqTargets {
			if u.lib.cid != t.lib.cid {
				continue // 不同库的库根都是 base==""，不能互相覆盖
			}
			switch {
			case u.deep && (u.base == "" || t.base == u.base || strings.HasPrefix(t.base, u.base+"/")):
				covered = true // 上层在做深遍历，子目录不必再单独跑一趟
			case !u.deep && !t.deep && t.base == u.base:
				covered = true // 两个浅目标落在同一个目录
			}
			if covered {
				break
			}
		}
		if covered {
			sum.DirsMerged++
			continue
		}
		uniqTargets = append(uniqTargets, t)
	}
	for _, t := range uniqTargets {
		if t.deep {
			sum.DirsDeep++
		} else {
			sum.DirsShallow++
		}
		if t.deep && t.base == "" {
			lg.infof("⚠ 本轮有一个深遍历目标就是媒体库根，这一趟等于整库重扫（来源=%s）", t.reason)
		}
	}
	// 溯源清单：要遍历哪些目录、各自是被哪条事件带进来的、是浅还是深。
	// 排查「这一轮为什么跑了十几分钟」看这一段就够了
	walkKind := func(deep bool) string {
		if deep {
			return "深"
		}
		return "浅"
	}
	switch {
	case len(uniqTargets) == 1:
		t := uniqTargets[0]
		lg.infof("回退遍历 1 个目录：[%s] %s ← %s", walkKind(t.deep), label(t), t.reason)
	case len(uniqTargets) > 1:
		lg.infof("回退遍历 %d 个目录（深 %d / 浅 %d，另有 %d 个被上层目标覆盖）：",
			len(uniqTargets), sum.DirsDeep, sum.DirsShallow, sum.DirsMerged)
		for i, t := range uniqTargets {
			if i >= incrTargetLogMax {
				lg.infof("    …另有 %d 个目录未逐一列出", len(uniqTargets)-incrTargetLogMax)
				break
			}
			lg.infof("    [%s] %s ← %s", walkKind(t.deep), label(t), t.reason)
		}
	}

	// ---- 逐目录遍历并立即落盘 ----
	//
	// 整轮最贵的一段：每列一次目录 = 一次 115 请求 + 1 秒节流。
	// walkCtl.abort 让它在**每次发请求之前**都能停下来给排队的任务让路
	domain, format, keepExt, skipExist := d.strmConfig()
	for _, t := range uniqTargets {
		if sum.Interrupted || yieldNow("目录遍历前") {
			break
		}
		libName := t.lib.name
		noteShallow(path.Join(libName, t.base)) // 必须带库名，与零遍历那条保持一致
		ctl := &walkCtl{tag: lg.tag, abort: yieldReason, panAbs: path.Join(t.lib.abs, t.base)}
		if !t.deep {
			ctl.maxDepth = 1 // 浅遍历：只列这一层，不下钻
		}
		tStart := time.Now()
		var videos, assets []remoteFile
		walkOnce := func() error {
			videos, assets = nil, nil
			return d.walkDir(t.cid, path.Join(libName, t.base), &videos, &assets, filter, ctl)
		}
		var aborted errWalkAborted
		err := walkOnce()
		// errDirGone 是永久失败（遍历途中目录被删了），重试与「下轮重来」都没有意义，
		// 按临时失败处理会把整批事件永久钉死（见 incrSummary 上的分类注释）
		if err != nil && !errors.As(err, &aborted) && !errors.Is(err, errDirGone) {
			lg.infof("遍历目录失败 %s: %v，%v 后重试一次", label(t), err, incrRetryDelay)
			time.Sleep(incrRetryDelay)
			err = walkOnce()
		}
		sum.DirsVisited += ctl.dirs
		sum.ListCalls += ctl.pages
		switch {
		case errors.As(err, &aborted):
			sum.Interrupted, sum.YieldedTo = true, aborted.reason
			lg.infof("⏸ 让路给 %s，中断于 %s（本轮已列 %d 次目录；事件保持待处理，下轮重来）",
				aborted.reason, aborted.dir, ctl.pages)
		case errors.Is(err, errDirGone):
			sum.DirsGone++
			lg.infof("○ 遍历途中目录已被删除，跳过 %s（cid=%s 来源=%s）", label(t), t.cid, t.reason)
			continue
		case err != nil:
			lg.infof("⚠ 遍历目录重试仍失败 %s: %v —— 本轮事件保留，下轮自动重试", label(t), err)
			sum.DirsSkipped++
			continue
		}
		// 可疑空目录：深遍历只列了它自己、一个视频/附属都没扫到。
		// 115 的目录类事件（copy_folder / 整目录转存）常常**早于内容落地**，
		// 这时把它当「这个目录没东西」消费掉，里面的内容就再也补不回来了
		// （2026-12-05《异人之下》整部剧丢失）。详见 incrempty.go
		if emptyDirSuspicious(t.deep, len(videos), len(assets), ctl.pages) {
			waiting, waited := waitEmptyDir(d, t.cid)
			if waiting {
				sum.DirsWaiting++
				lg.infof("⏳ %s 还是空的（网盘那边多半还在复制/转存，已等 %s），事件保留，下轮再看",
					label(t), waited.Truncate(time.Second))
				continue
			}
			advice := "到这个目录点「同步 STRM」补一次"
			if eq, ok := d.(dirSyncEnqueuer); ok {
				if e := eq.enqueueDirSync(t.cid, emptyDirName(t.base)); e != nil {
					advice = fmt.Sprintf("自动补同步没排上（%v），请手动点「同步 STRM」", e)
				} else {
					advice = "已自动排一个「同步 STRM」任务兜底"
				}
			}
			lg.infof("⚠ %s 等满 %s 一直是空的，按空目录处理。如果网盘上明明有内容，%s",
				label(t), waited.Truncate(time.Second), advice)
		} else {
			clearEmptyWait(d, t.cid)
		}
		// 移动 / 改名 = 删除旧位置 > 新增新位置。落盘前记一份台账路径，
		// 落盘后同一批 fid 的 rel_path 变了，旧位置就是「删除」那一半（incrmove.go）。
		// 这一步不依赖路径缓存：目录改名、跨分类搬片、整季挪位置，
		// 只要缓存对不上就会有旧树残留，而它们全是同一个 fid 换了路径
		batchFids := fidsOf(videos, assets)
		relsBefore := h.ledgerRelsOf(batchFids)
		st := d.applyResults(videos, assets, p.LocalPath, domain, format, keepExt, skipExist, t.base)
		if len(relsBefore) > 0 {
			relsAfter := h.ledgerRelsOf(batchFids)
			staleDeleted, movedFiles, _ := h.cleanStaleAfterMove(p.LocalPath, libName, relsBefore, relsAfter)
			if movedFiles > 0 {
				// 内容只是换了地方：不推「网盘删除」，只让 Emby 把旧位置的条目移除
				deletedPaths = append(deletedPaths, staleDeleted...)
				sum.Moved += movedFiles
				lg.infof("○ 旧位置已清理：%d 个文件搬到了新路径（同名同 fid，属于移动/改名）", movedFiles)
			}
		}
		// 整目录搬过来的新位置里重建的 STRM 不是新片（台账 rel_path 已被
		// relocateLocalDir 换过，echo 认不出来，按搬过的目录补这一刀）
		for _, rel := range st.Written {
			if underAnyDir(rel, relocatedRels) {
				continue
			}
			newStrms = append(newStrms, rel)
		}
		if st.StrmCreated > 0 {
			markEmbyFreshAdded(filepath.Join(p.LocalPath, filepath.FromSlash(path.Join(libName, t.base))))
		}
		sum.Dirs++
		sum.Videos += len(videos)
		sum.StrmCreated += st.StrmCreated
		sum.StrmExisting += st.StrmExisting
		sum.AssetsTotal += len(assets)
		sum.AssetsDownloaded += st.AssetsDownloaded
		sum.AssetsSkipped += st.AssetsSkipped
		sum.AssetsFailed += st.AssetsFailed
		// 逐目录结果：「新增」与「已存在」必须分开报。改造前这行打的是
		// 扫到的视频总数且一律叫「新增」，重复遍历时满屏「新增视频 N 个」，
		// 看着就像在全盘重建。
		// 中断的那一趟只扫了一半，已列到的照常落盘（幂等），但必须标出来，
		// 否则下一轮同一个目录又出现一遍会显得像重放
		partial := ""
		if sum.Interrupted {
			partial = "（中断，未扫完）"
		}
		lg.infof("%s%s：扫到视频 %d 个（新增 STRM %d，已存在 %d），附属下载 %d 个｜列目录 %d 次，耗时 %s",
			label(t), partial, len(videos), st.StrmCreated, st.StrmExisting, st.AssetsDownloaded,
			ctl.pages, time.Since(tStart).Truncate(time.Second))
		if ctl.depthCut > 0 {
			lg.vlogf("    （浅遍历：没有下钻的子目录 %d 个）", ctl.depthCut)
		}
		if t.deep && ctl.dirs >= incrDeepWalkWarn {
			lg.infof("⚠ 这一趟深遍历扫了 %d 个目录、列了 %d 次目录（每次要等节流），耗时 %s。触发它的是：%s。"+
				"范围明显过大的话，通常是网盘那边对一个大目录做了整体改名/移动",
				ctl.dirs, ctl.pages, time.Since(tStart).Truncate(time.Second), t.reason)
		}
		if sum.Interrupted {
			break
		}
	}

	SetTaskProgress(fmt.Sprintf("收尾：目录 %d，STRM %d", sum.Dirs, sum.StrmCreated))

	// ---- 消费判定 ----
	//
	// 「消费」= 把本轮事件标成 applied 并推进游标。不消费的代价是下一轮
	// 原样重来（STRM 写入是 upsert、删除幂等，重复处理无副作用），
	// 所以宁可不消费也不能漏内容 —— 但**不消费的理由必须是会自己好转的**，
	// 否则就是一个每 30 秒重放一次的死循环。
	// 永久性跳过（不在库内 / 已删除 / 没带父目录）只记账，不阻止消费。
	switch {
	case sum.DirsSkipped > 0:
		sum.NotConsumed = fmt.Sprintf("%d 个网盘目录暂时读不到", sum.DirsSkipped)
	case sum.DirsWaiting > 0:
		// 目录事件到了、内容还没落地。等下一轮（有上限，见 incrempty.go）
		sum.NotConsumed = fmt.Sprintf("%d 个目录内容还没同步到位（网盘复制/转存中）", sum.DirsWaiting)
	case sum.Interrupted:
		sum.NotConsumed = "给 " + sum.YieldedTo + " 让路，本轮没跑完"
	default:
		sum.Consumed = true
	}

	now := time.Now()
	if sum.Consumed {
		ids := make([]string, 0, len(pending))
		for _, ev := range pending {
            if !unresolvedMoves[ev.EventID]{ids = append(ids, ev.EventID)}
		}
		if len(ids) > 0 {
            h.DB.Model(&model.SyncEvent{}).Where("event_id IN ?", ids).Updates(map[string]interface{}{"status":"applied","applied_at":now})
            sum.EventsProcessed=len(ids)
		}
		flushNote()
		byNote := map[string][]string{}
		for id, n := range notes {
			byNote[n] = append(byNote[n], id)
		}
		for n, nids := range byNote {
			h.DB.Model(&model.SyncEvent{}).Where("event_id IN ?", nids).Update("note", n)
		}
		// 事件已落定，现在才能清掉抑制标记：同一个 fid 之后被用户真的手动移动时
		// 必须能正常处理，标记不清就会把那次真实变更也吞了
		unmarkSuppressed(suppressedHits...)
		d.saveSetting("incr-last", fmt.Sprint(now.Unix()))
		// 游标只在本轮真的全部消费完之后才推进：没消费的那批事件下轮还要重来，
		// 游标跟着不动才补得回来
		d.saveSetting("incr-cursor", encodeLifeCursor(nextCur))
	}

    if len(unresolvedMoves)>0{sum.Consumed=false}
	// 定向刷新：传本轮受影响的最浅子目录（传库根会命中所有库=全刷）。
	// 刷新与通知跟消费判定无关 —— 已经落盘的内容要让 Emby 看见，
	// 哪怕这一轮是被让路中断的
	var refreshBases []string
	for _, rel := range dedupeStrings(newStrms) {
		refreshBases = append(refreshBases, filepath.Join(p.LocalPath, filepath.FromSlash(rel)))
	}
	sort.Strings(refreshBases)
	// 移动片目也应进入“只补缺失”的后处理；只用目标片目key，不新增STRM、不扩扫分类。
	if len(relocatedRels) > 0 {
		var movedTitles []string
		layout := loadLibCategoryLayout()
		for _, rel := range dedupeStrings(relocatedRels) {
			if strings.HasSuffix(strings.ToLower(rel), ".strm") {
				movedTitles = append(movedTitles, rel)
			} else if incrTitleBoundary(layout, rel) {
				movedTitles = append(movedTitles, path.Join(rel, "__moved_title__.strm"))
			}
		}
		if len(movedTitles) > 0 {
			d.autoScrape(dedupeStrings(movedTitles), "")
		}
	}
	// 同步后自动刮削开着时，刷新尽量交给刮削任务：刮完只刷一次（与整理后刮削同一套交接）。
	// 刮削任务只接一个刷新目录：这一轮动了几个库时自己刷
	handedOff := false
	if len(newStrms) > 0 {
		rb := ""
		if sum.StrmCreated+sum.AssetsDownloaded > 0 && len(refreshBases) == 1 {
			rb = refreshBases[0]
		}
		handedOff = d.autoScrape(dedupeStrings(newStrms), rb) && rb != ""
	}
	if sum.StrmCreated+sum.AssetsDownloaded > 0 && !handedOff {
		if batch, ok := d.(interface{ notifyRefreshBatch([]string) }); ok {
			batch.notifyRefreshBatch(refreshBases)
		} else {
			for _, rb := range refreshBases {
				d.notifyRefresh(rb)
			}
		}
	}
	// 目录整体搬迁没有重新生成 STRM，也需要让 Emby 发现新位置。
	for _, movedPath := range dedupeStrings(relocatedPaths) {
		d.notifyRefresh(movedPath)
	}
	// 删除/移动要单独报一次「删除」：Emby 侧的条目不会因为文件没了自己消失，
	// 不通知的话网盘删了片子、strm 也删了，Emby 里条目还在，点进去播放 404。
	// 与新增分开发是因为删除场景要先把目标上移到还存在的父目录（见 notifyEmbyDeleted）
	if len(deletedPaths) > 0 {
		d.notifyDeleted(false, dedupeStrings(deletedPaths)...)
	}
	if len(panDeleted) > 0 {
		d.notifyDeleted(true, dedupeStrings(panDeleted)...)
	}

	// 本轮真正动过的路径（新增的最浅目录 / 删除 / 整目录搬迁）：
	// 给流水线用它判断「哪些媒体库受影响」。空转轮次留空 = 下游可以整段跳过。
	// ⚠ 不能用上面的 refreshBases：它在没有变动时被兜底成库根，
	// 而库根会让下游把「所有库」都判成命中，等于回到全量
	changed := make([]string, 0, len(shallowest)+len(relocatedPaths)+len(deletedPaths)+len(panDeleted))
	for _, rel := range shallowest {
		changed = append(changed, filepath.Join(p.LocalPath, filepath.FromSlash(rel)))
	}
	changed = append(changed, relocatedPaths...)
	changed = append(changed, deletedPaths...)
	changed = append(changed, panDeleted...)
	sum.ChangedPaths = dedupeStrings(changed)

	// 封面 / 角标数字跟着变：只重画本轮命中的媒体库（incrcover.go）。
	// 定时增量会把事件先吃掉，流水线的 ② 阶段就只剩空转、⑧ 永远报「无变动」，
	// 所以这一步必须由增量轮自己做；流水线跑的时候让路给它的 ⑧（p.NoCoverTail）
	// 增量只处理片目变化，不触发媒体库级海报重绘。

	sum.Elapsed = time.Since(incrStart).Truncate(time.Second).String()

	// ---- 本轮账单 ----
	//
	// 一行说清这一轮干了什么、贵在哪、最后有没有消费掉。空转轮次照旧静默
	// （30 秒一轮，不能刷屏），但只要动过手就一定留一行 —— 出问题时
	// 把相邻几个轮次号的账单排在一起，是重放还是真有变化一眼就分得出来
	h.DB.Model(&model.SyncEvent{}).Where("status = ? AND account = ?", "pending", acct).Count(&sum.PendingLeft)
	// 停滞检测放在账单之前：账单要报「已经连续几轮没消费」（见 incrtrace.go）
	if acct == acctMain && (len(pending) > 0 || !sum.Consumed) {
		sum.StallRounds = noteIncrRoundOutcome(lg, sum.Consumed, sum.NotConsumed, sum.PendingLeft)
	}
	if len(pending) > 0 || sum.ListCalls > 0 {
		outcome := "事件已消费，游标已推进"
		if !sum.Consumed {
			outcome = fmt.Sprintf("事件未消费（%s），下轮原样重来；已连续 %d 轮", sum.NotConsumed, sum.StallRounds)
		}
		perm := ""
		if n := sum.DirsOutside + sum.DirsGone + sum.DirsNoParent; n > 0 {
			perm = fmt.Sprintf("｜永久跳过 %d（库外 %d/已删 %d/无目录 id %d）",
				n, sum.DirsOutside, sum.DirsGone, sum.DirsNoParent)
		}
		bill := fmt.Sprintf("本轮增量同步汇总\n"+
            "  - 事件：拉取 %d 条，新事件 %d 条，待处理 %d 条，本轮已消费 %d 条；精确落盘 %d 个文件\n"+
            "  - 目录扫描：回退 %d 个（递归 %d，单层 %d）；访问 %d 个，列目录 %d 次\n"+
            "  - 文件变更：删除 %d 项，移动或改名 %d 项，库外/排除区事件 %d 条（消费但不改本地）\n"+
            "  - STRM：写入 %d 个，已存在 %d 个\n"+
            "  - 附属文件：下载 %d 个，跳过 %d 个，失败 %d 个%s\n"+
            "  - 处理结果：耗时 %s；%s；剩余待处理 %d 条",
			sum.EventsTotal, sum.EventsFresh, sum.EventsPending, sum.EventsProcessed, preciseDone,
			sum.DirsShallow+sum.DirsDeep, sum.DirsDeep, sum.DirsShallow, sum.DirsVisited, sum.ListCalls,
			sum.Deleted, sum.Moved, sum.Ignored, sum.StrmCreated, sum.StrmExisting,
			sum.AssetsDownloaded, sum.AssetsSkipped, sum.AssetsFailed, perm,
			sum.Elapsed, outcome, sum.PendingLeft)
		// 平平无奇的轮次（全是整理自产、或本来就无关的事件）只在详细日志里留账：
		// 30 秒一轮，不能每轮都往日志里塞一条长行。
		// 但只要**花了 115 请求**或者**没消费掉**，这一行就必须出现——
		// 「为什么一直在轮询/为什么反复扫同样的目录」全靠它回答
		if sum.ListCalls > 0 || !sum.Consumed || sum.StallRounds > 0 ||
			sum.DirsSkipped+sum.DirsOutside+sum.DirsGone+sum.DirsNoParent > 0 {
			lg.infof("%s", bill)
		} else {
			lg.vlogf("%s", bill)
		}
	}

	// 完成汇总（大白话）：只要本轮真的处理了变化就给一条结论。
	// 此前的术语行（媒体相关/结构性/非库区忽略…）普通用户读不懂，
	// 且"处理了但全部无关"的轮次会整行消失，让人以为卡死没处理
	var parts []string
	if sum.StrmCreated > 0 {
		parts = append(parts, fmt.Sprintf("新增视频文件 %d 个", sum.StrmCreated))
	}
	if sum.AssetsDownloaded > 0 {
		parts = append(parts, fmt.Sprintf("下载字幕/封面 %d 个", sum.AssetsDownloaded))
	}
	if sum.Deleted > 0 {
		parts = append(parts, fmt.Sprintf("清理已删除内容 %d 项", sum.Deleted))
	}
	if sum.Moved > 0 {
		parts = append(parts, fmt.Sprintf("跟随网盘移动/改名 %d 项", sum.Moved))
	}
	detail := "均与媒体库无关，无需改动本地文件"
	if len(parts) > 0 {
		detail = strings.Join(parts, "，")
	}
	// 完成摘要只在真的动了媒体库时输出：定时任务每 10 分钟一轮，
	// "均与媒体库无关"的空转轮次（占绝大多数）静默不刷屏
	if len(parts) > 0 {
		ignoredNote := ""
		if sum.Ignored > 0 {
			ignoredNote = fmt.Sprintf("（另有 %d 条整理目录内变动已忽略）", sum.Ignored)
		}
		lg.infof("○ 本地增量同步阶段结束：%s%s。用时 %s；后续刮削、Emby入库与通知按各自进度确认", detail, ignoredNote, sum.Elapsed)
	}
	// 整理自产的变更单独报一行：它们的 STRM 在整理时就已经落好，这里跳过是正常的，
	// 不说清楚会让人以为增量把变更漏了
	if sum.Suppressed > 0 {
		lg.infof("○ 已跳过自产变更 %d 条（整理时已生成 STRM）", sum.Suppressed)
	}
	return sum, nil
}

// absPathOf 目录绝对路径（如 /整理/已存在）；取不到返回 ""。
// 网盘根（cid 为空或 "0"）同样返回 ""——调用方一律按「判不了」处理，
// 这是改造前就有的约定，别改成 "/"
func absPathOf(cookie, cid string) string {
	if cid == "" || cid == "0" {
		return ""
	}
	p, err := resolveDirAbs(cookie, cid)
	if err != nil {
		return ""
	}
	return p
}

// absPathOfFresh 同上，但绕过缓存强制重查。
//
// 给「拿错路径会删错/搬错文件」的判定用。为什么不是所有地方都用它：
// 作用域判定（scopeOf）是每条事件一次的热路径，全走 Fresh 等于每条事件一个请求，
// 比改造前还慢。缓存的正确性由 pan115Ops 的失效钩子（move/rename/delete）
// 与目录改名事件共同保证，Fresh 只留给低频且后果严重的地方
func absPathOfFresh(cookie, cid string) string {
	if cid == "" || cid == "0" {
		return ""
	}
	p, err := resolveDirAbsFresh(cookie, cid)
	if err != nil {
		return ""
	}
	return p
}

// relocateLocalDir 网盘目录改名/移动后，本地目录跟着搬 + 台账整棵子树换前缀。零 115 请求。
//
// 改造前这里只是「重遍历新位置」，旧名子树原样留在本地等失效 STRM 检测来收 ——
// 而目录【移动】更糟：台账按 file_id 索引存的是文件行，目录的 fid 根本不在里面，
// removeSyncedItem 找不到、返回 false，旧树就永远留着了。
//
// 拿不到旧路径（缓存里没有）时返回 false，调用方回退重遍历 —— 不猜。
// SQL 用 length(?) 而不是 Go 的 len()：Go 数字节、SQLite 数字符，中文路径下对不上
func (h *Handler) relocateLocalDir(oldRel, newRel, localRoot string) bool {
	if oldRel == "" || newRel == "" || oldRel == newRel {
		return false
	}
	oldAbs := filepath.Join(localRoot, filepath.FromSlash(oldRel))
	newAbs := filepath.Join(localRoot, filepath.FromSlash(newRel))
	if st, err := os.Stat(oldAbs); err != nil || !st.IsDir() {
		return false // 本地没有这棵树
	}
	if _, err := os.Stat(newAbs); err == nil {
		return false // 目标已存在，不覆盖，交给重遍历
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o755); err != nil {
		return false
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		log.Printf("[同步] ○ 本地目录改名失败（改用重新遍历）: %s → %s: %v", oldRel, newRel, err)
		return false
	}
	h.DB.Model(&model.SyncedFile{}).
		Where("rel_path = ? OR rel_path LIKE ?", oldRel, oldRel+"/%").
		Update("rel_path", gorm.Expr("? || substr(rel_path, length(?) + 1)", newRel, oldRel))
	log.Printf("[同步] ✓ 跟随网盘改名: %s → %s", oldRel, newRel)
	return true
}

// removeSyncedFile 按文件 id 从台账定位并删除本地文件（仅删除本工具生成过的文件）
// 返回清理成功的本地路径，供调用方通知 Emby；空串表示未清理。
func (h *Handler) removeSyncedFile(fileID, localRoot string) string {
	if fileID == "" {
		return ""
	}
	var sf model.SyncedFile
	if err := h.DB.Where("file_id = ?", fileID).First(&sf).Error; err != nil {
		return "" // 台账无记录（从未同步过），无需处理
	}
	full := filepath.Join(localRoot, filepath.FromSlash(sf.RelPath))
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		vlog("[同步] 清理失败 %s: %v", full, err)
		return ""
	}
	h.DB.Delete(&sf)
	vlog("[同步] 已清理: %s", sf.RelPath)
	dropStrmCompanions(localRoot, sf.RelPath)
	return full
}

// dropStrmCompanions 删掉的是 STRM 时，连它的集 NFO / 剧照一起删（台账里有的网盘镜像不碰，见 removeStrmCompanions）。
// 此前增量只删 STRM：网盘上删掉 / 改名一集，本地留下「xxx.nfo」「xxx-thumb.jpg」孤儿，
// Emby 里那一集还挂着（2026-10-06 现场：越狱 S04E22 两份删一份）
func dropStrmCompanions(localRoot, rel string) {
	if strings.HasSuffix(strings.ToLower(rel), ".strm") {
		removeStrmCompanions(localRoot, rel)
	}
}

// removeSyncedItem 清理 move/rename/delete 事件的旧位置，三级定位：
//  1. 台账按 file_id 精确匹配（本工具生成且已登记的文件）
//  2. 路径推导：解析父目录相对路径 + 事件文件名；目标是目录则整树删除
//     （覆盖"删除整个影视目录"及台账启用前同步的历史文件）
//  3. 台账按文件名模糊匹配兜底（父目录已被连带删除导致路径推导失败时）
//
// removeSyncedDir 网盘上删掉的目录在本地对应的那棵树：整树删除并清掉树下的台账行。
// rel 是含库名前缀的本地相对路径。本地没有这个目录时 done=false（调用方接着用别的办法找）；
// 删失败时 done=true、removed=""
func (h *Handler) removeSyncedDir(localRoot, rel string) (removed string, done bool) {
	local := filepath.Join(localRoot, filepath.FromSlash(rel))
	if st, err := os.Stat(local); err != nil || !st.IsDir() {
		return "", false
	}
	if err := os.RemoveAll(local); err != nil {
		log.Printf("[同步] 删除本地目录失败 %s: %v", rel, err)
		return "", true
	}
	h.DB.Where("rel_path = ? OR rel_path LIKE ?", rel, rel+"/%").Delete(&model.SyncedFile{})
	log.Printf("[同步] 目录删除-执行成功: %s", rel)
	return local, true
}

// removeSyncedItem 清理本地同步产物（strm/附属实体+台账行）。
// ledgerOnly=true 时只允许按台账 file_id 精确删除：move/rename 事件的
// Cid 是【新】父目录、FileName 是【新】名，路径推导与按名模糊兜底
// （LIKE %/名/% 整树删、全盘同名删）都会指向错误目标——工作区里与库内
// 同名的文件（重复转存同名片名极常见）会被误删媒体库 STRM 树。
// delete 事件（Cid=被删位置）才允许全级联
// 返回实际清理路径，保留台账/兜底定位的结果，避免通知时重新猜测目录。
func (h *Handler) removeSyncedItem(d incrDeps, ev model.SyncEvent, rootCid, libName, localRoot string, quiet, ledgerOnly bool) string {
	return h.removeSyncedItemIn(d, ev, incrLibSet{{cid: rootCid, name: libName}}, localRoot, quiet, ledgerOnly)
}

// removeSyncedItemIn 同 removeSyncedItem，事件目录按几个媒体库逐个认（libs.dirRel）
func (h *Handler) removeSyncedItemIn(d incrDeps, ev model.SyncEvent, libs incrLibSet, localRoot string, quiet, ledgerOnly bool) string {
	// 1) 台账精确匹配
	if removed := h.removeSyncedFile(ev.FileID, localRoot); removed != "" {
		return removed
	}
	if ledgerOnly {
		if !quiet {
			log.Printf("[同步] ○ 移动/改名无台账记录，跳过清理: %s（file_id=%s）", ev.FileName, ev.FileID)
		}
		return ""
	}
	// 事件所在目录的本地相对路径（**含库名前缀**）。
	// 台账里的 rel_path 一律带库名（applySyncResults 写的是 path.Join(f.Path, …)，
	// 而 f.Path = path.Join(libName, base)），推导时漏掉这一层就永远匹配不上——
	// 改造前第 2 级就是这么废掉的，活儿全落到了第 4 级的全库按名搜索上
	dirRel, dirOK := "", false
	if ev.Cid != "" {
		if l, base, ok, err := libs.dirRel(d, ev.Cid); err == nil && ok {
			dirRel, dirOK = path.Join(l.name, base), true
		}
	}

	// 2) 路径推导
	if dirOK && ev.FileName != "" {
		{
			rel := path.Join(dirRel, ev.FileName)
			// 目录：整树删除（strm/附属全在树内），并清理台账
			if removed, done := h.removeSyncedDir(localRoot, rel); done {
				return removed
			}
			// 文件：strm（新旧两种命名，见 strmname.go）与附属实体
			cands := []string{rel}
			if isVideoName(ev.FileName) {
				cands = append(strmRelCandidates(rel), rel)
			}
			for _, cand := range cands {
				if h.strmOwnedByOther(cand, ev.FileID) {
					continue // 同目录同基名的另一个视频的 STRM，不是这个
				}
				full := filepath.Join(localRoot, filepath.FromSlash(cand))
				if _, err := os.Stat(full); err == nil {
					if err := os.Remove(full); err != nil {
						log.Printf("[同步] 删除本地文件失败 %s: %v", cand, err)
						return ""
					}
					h.DB.Where("rel_path = ?", cand).Delete(&model.SyncedFile{})
					vlog("[同步] 已清理: %s", cand)
					dropStrmCompanions(localRoot, cand)
					return full
				}
			}
		}
	}
	// 3) 台账按文件名模糊兜底
	if ev.FileName != "" {
		var sfs []model.SyncedFile
		names := map[string]bool{ev.FileName: true, legacyStrmNameOf(ev.FileName): true}
		if isVideoName(ev.FileName) {
			names[strmNameOf(ev.FileName)] = true
		}
		nameList := make([]string, 0, len(names))
		for n := range names {
			nameList = append(nameList, n)
		}
		h.DB.Where("rel_path IN ?", nameList).Find(&sfs)
		// 进一步按文件名后缀精确过滤（rel_path 最后一段必须完全等于）
		for _, sf := range sfs {
			// 新写法的 STRM 名不带视频扩展名，同目录同基名的另一个视频可能正占着它
			otherVideo := path.Base(sf.RelPath) == strmNameOf(ev.FileName) && ev.FileID != "" && sf.FileID != ev.FileID
			if names[path.Base(sf.RelPath)] && !otherVideo {
				full := filepath.Join(localRoot, filepath.FromSlash(sf.RelPath))
				if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
					continue
				}
				h.DB.Delete(&sf)
				vlog("[同步] 已清理: %s", sf.RelPath)
				dropStrmCompanions(localRoot, sf.RelPath)
				return full
			}
		}
		// 目录事件：台账中出现过该名称路径段的，整树删除。
		//
		// ⚠️ 这里只能删**事件真正指向的那个目录**。改造前取的是「最浅前缀」：
		// 网盘上删掉 影视/剧集/动漫番剧（本地没同步过这条路径，第 2 级落空）后，
		// 台账里 影视/动漫番剧/… 的行同样匹配 "%/动漫番剧/%"，最浅前缀算成
		// 影视/动漫番剧，把用户整个番剧库的 STRM 树删了。
		//
		// 推得出父目录（dirOK）时，候选只认 dirRel/FileName 这一条；
		// **推不出就不删**，漏删交给失效 STRM 检测。
		//
		// 原来推不出时还会「按名匹配、台账里只有一处就删」。2026-10-17 现场：用户在
		// 已存在 / 冗余里清掉「我不是大师.2026.{tmdbid=289078}」等目录（洗版 / 重新整理
		// 搬过去的旧标题目录，名字与库里那部一模一样），删除事件没带可用的父目录，
		// 缓存与回收站也没认出来，台账里同名的只有媒体库那一处 —— 本地片目连同 Emby 条目
		// 一起被删了三部。台账只记媒体库，工作区里的同名目录它根本看不见，
		// 「台账里唯一」证明不了被删的就是库里那个，别把这条兜底加回来
		if dirOK {
			want := path.Join(dirRel, ev.FileName)
			// 不用 LIKE：片名里的 _ / % 是通配符，会连带别的目录。
			// 按字节区间取 want/ 下的行（'/' 后面紧跟的字节是 '0'）
			under := "rel_path = ? OR (rel_path >= ? AND rel_path < ?)"
			args := []any{want, want + "/", want + "0"}
			var n int64
			h.DB.Model(&model.SyncedFile{}).Where(under, args...).Count(&n)
			if n > 0 {
				full := filepath.Join(localRoot, filepath.FromSlash(want))
				if err := os.RemoveAll(full); err == nil {
					h.DB.Where(under, args...).Delete(&model.SyncedFile{})
					log.Printf("[同步] ✓ 本地目录已清理: %s", want)
					return full
				}
			}
		}
	}
	// 4) 本地磁盘按名搜索兜底：目录精确名匹配取最浅层整树删除；文件匹配 实体/strm 两种形态。
	//
	// ⚠️ 只在【本次事件推导出的那个目录】子树内搜。改造前是从 localRoot 整库扫，
	// 万级库是秒级 IO，更要命的是按裸文件名全盘匹配后 RemoveAll——
	// 重复片名在媒体库里极常见。推不出范围就放弃：宁可漏删留给失效 STRM 检测，
	// 也不能误删
	if ev.FileName != "" && dirOK {
		searchRoot := filepath.Join(localRoot, filepath.FromSlash(dirRel))
		var hitDir, hitFile string
		filepath.WalkDir(searchRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if name == ev.FileName {
				if d.IsDir() {
					if hitDir == "" || len(p) < len(hitDir) {
						hitDir = p
					}
				} else {
					hitFile = p
				}
			} else if name == legacyStrmNameOf(ev.FileName) ||
				(isVideoName(ev.FileName) && name == strmNameOf(ev.FileName) && !h.strmOwnedByOther(localRelOrEmpty(localRoot, p), ev.FileID)) {
				hitFile = p
			}
			return nil
		})
		if hitDir != "" {
			if err := os.RemoveAll(hitDir); err == nil {
				rel, _ := filepath.Rel(localRoot, hitDir)
				h.DB.Where("rel_path = ? OR rel_path LIKE ?", filepath.ToSlash(rel), filepath.ToSlash(rel)+"/%").Delete(&model.SyncedFile{})
				log.Printf("[同步] ✓ 本地目录已清理: %s", rel)
				return hitDir
			}
		}
		if hitFile != "" {
			if err := os.Remove(hitFile); err == nil {
				rel, _ := filepath.Rel(localRoot, hitFile)
				h.DB.Where("rel_path = ?", filepath.ToSlash(rel)).Delete(&model.SyncedFile{})
				log.Printf("[同步] ✓ 本地文件已清理: %s", rel)
				dropStrmCompanions(localRoot, filepath.ToSlash(rel))
				return hitFile
			}
		}
	}
	if !quiet {
		if !dirOK {
			log.Printf("[同步] ○ 定位不到 %s 所在的网盘目录，跳过本地搜索（避免全库按名误删）", ev.FileName)
		} else {
			log.Printf("[同步] ○ 本地未找到对应文件: %s", ev.FileName)
		}
	}
	return ""
}

// insertSyncEvents 批量插入生活事件（OnConflict DoNothing），返回**真正新插入**的那些行。
//
// 为什么不是只返回条数：调用方拿条数无从区分新旧，只能把整页事件都当新的去消费。
// 一页里只要有 1 条新事件，同页那些早已 applied 的历史事件就会被重放一遍——
// 重放一条 delete 事件不只是白跑：台账行那时已经没了，removeSyncedItem 会落到
// 路径推导那一级，把用户后来重新上传的同名文件删掉
func insertSyncEvents(db *gorm.DB, batch []model.SyncEvent) []model.SyncEvent {
	if db == nil || len(batch) == 0 {
		return nil
	}
	ids := make([]string, 0, len(batch))
	for _, se := range batch {
		ids = append(ids, se.EventID)
	}
	var existing []string
	db.Model(&model.SyncEvent{}).Where("event_id IN ?", ids).Pluck("event_id", &existing)
	ex := map[string]bool{}
	for _, id := range existing {
		ex[id] = true
	}
	fresh := make([]model.SyncEvent, 0, len(batch))
	dupInBatch := map[string]bool{}
	for _, se := range batch {
		if ex[se.EventID] || dupInBatch[se.EventID] {
			continue
		}
		dupInBatch[se.EventID] = true
		fresh = append(fresh, se)
	}
	if len(fresh) == 0 {
		return nil
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&fresh, 200).Error; err != nil {
		return nil
	}
	return fresh
}

// mergePendingEvents 合并「上轮遗留的 pending 行」与「本轮新插入的行」，按 event_id 去重。
// 两边必然重叠：本轮刚插入的行状态就是 pending，会被 stale 那条查询一起捞出来，
// 不去重就是同一个事件在一轮里被应用两次
func mergePendingEvents(stale, fresh []model.SyncEvent) []model.SyncEvent {
	if len(stale) == 0 {
		return fresh
	}
	seen := make(map[string]bool, len(fresh))
	for _, ev := range fresh {
		seen[ev.EventID] = true
	}
	merged := make([]model.SyncEvent, 0, len(stale)+len(fresh))
	for _, ev := range stale {
		if seen[ev.EventID] {
			continue
		}
		seen[ev.EventID] = true
		merged = append(merged, ev)
	}
	return append(merged, fresh...)
}
