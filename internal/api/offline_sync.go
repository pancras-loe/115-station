package api

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// ==================== 离线任务外部落点同步（方案 A） ====================
//
// 115 的离线下载完成不会产生生活事件（behavior/detail）。
// StartOfflineTaskMonitor 本来就在 30 秒轮询账号级的离线任务列表（web/lixian/?ac=task_lists）：
//   - 本站提交的任务（mine=true）：照旧发完成/失败通知、回填来源链接、触发转存整理；
//   - 其他工具提交的任务（mine=false，如 115 App / CloudDrive / 其他机器人 / 插件）：
//     不发离线完成/失败通知（避免个人下载刷屏），但按目标目录 wp_path_id 自动判落点：
//       1) 落在转存/待整理目录下 → 立刻触发整理+增量（不等 60 秒转存守望者）；
//       2) 直接落在主号媒体库目录下 → 只同步产物目录（file_id）或父目录（wp_path_id），
//          若单文件直接落在媒体库根目录则只同步该单个文件，不扫整库；
//       3) 落在无关目录或冗余/已存在工作区 → 忽略。
//     外部任务在排队/下载中且落点在转存目录或媒体库内时，同样武装 10 秒快速轮询。

type offlineDropKind int

const (
	offlineDropIgnore  offlineDropKind = iota
	offlineDropStaging                 // 落在转存/待整理目录下
	offlineDropLibrary                 // 直接落在主号媒体库目录下
)

type offlineDropPlan struct {
	kind    offlineDropKind
	syncCid string        // kind=offlineDropLibrary 时要同步的目录 cid
	fileID  string        // 仅当单文件直接落在媒体库根目录时非空：只同步这一个文件
	name    string        // 任务展示名
	chain   []browseCrumb // 可选面包屑（避免重复查链）
}

// offlineSyncSettle 外部离线刚完成就排目录同步前的沉淀等待，防 115 目录列表晚 1~2 秒刷出新文件。
// 做成变量只为测试不必真等
var offlineSyncSettle = 3 * time.Second

// offlineMonitorDeps 离线监视器单轮所需的外部依赖，抽出来以便整体单测
type offlineMonitorDeps struct {
	roles             func() map[string]string
	resolveChain      func(cid string) ([]browseCrumb, error)
	triggerOrganize   func()
	enqueueDirSync    func(cid, fileID, name string, chain []browseCrumb) error
	armFastPoll       func()
	syncDownloadLink  func(t offlineTaskInfo)
	markSubFailed     func(t offlineTaskInfo)
	notifyDone        func(names []string)
	notifyFailed      func(names []string)
}

type offlineMonitor struct {
	bootAt     int64
	lastStatus map[string]int
	notified   map[string]bool
}

func newOfflineMonitor(bootAt int64) *offlineMonitor {
	return &offlineMonitor{
		bootAt:     bootAt,
		lastStatus: map[string]int{},
		notified:   map[string]bool{},
	}
}

// offlineDropRoles 合并工作区角色与 V2 媒体库表（主号的库 cid + 转存 cid），
// 确保不论配置走老 setting 还是 V2 媒体库表都能认出落点
func (h *Handler) offlineDropRoles() map[string]string {
	roles := h.workspaceRoles()
	for _, l := range loadLibraries() {
		if l.Account != acctMain {
			continue
		}
		if cid := strings.TrimSpace(l.Cid); cid != "" && cid != "0" {
			roles[cid] = "library"
		}
		if scid := strings.TrimSpace(l.StagingCid); scid != "" && scid != "0" {
			roles[scid] = "pending"
		}
	}
	return roles
}

// planOfflineDrop 根据任务的 wp_path_id 与 file_id 决定外部离线任务该怎么处理。
// forSync=true 表示任务已完成，需要算出具体的 dirsync 目标（可能会多查一次 file_id 判它是不是目录）；
// forSync=false 表示任务还在排队/下载中，只需判断是不是落在本站关心的区域里（决定要不要武装快速轮询）
func planOfflineDrop(t offlineTaskInfo, roles map[string]string, resolve func(cid string) ([]browseCrumb, error), forSync bool) offlineDropPlan {
	wp := strings.TrimSpace(t.wpPathID)
	if wp == "" || wp == "0" {
		return offlineDropPlan{kind: offlineDropIgnore}
	}
	// 快速路径：wp_path_id 直接命中已登记的角色，省一次查链请求
	switch roles[wp] {
	case "pending", "stagesub":
		return offlineDropPlan{kind: offlineDropStaging}
	case "existing", "redundant":
		return offlineDropPlan{kind: offlineDropIgnore}
	}
	if resolve == nil {
		return offlineDropPlan{kind: offlineDropIgnore}
	}
	parentChain, err := resolve(wp)
	if err != nil || len(parentChain) == 0 {
		return offlineDropPlan{kind: offlineDropIgnore}
	}
	role, _ := chainZone(parentChain, roles)
	switch role {
	case "pending", "stagesub":
		return offlineDropPlan{kind: offlineDropStaging}
	case "library":
		// 落在媒体库内（且离得最近的工作区不是 pending/existing/redundant）
	default:
		return offlineDropPlan{kind: offlineDropIgnore}
	}
	if !forSync {
		return offlineDropPlan{kind: offlineDropLibrary}
	}
	// 产物本身是目录时优先只扫产物目录（最常见：多文件种子/文件夹离线），
	// 既避免扫兄弟目录，也能处理直接离线到媒体库根目录的文件夹
	fid := strings.TrimSpace(t.fileID)
	if fid != "" && fid != wp {
		if subChain, serr := resolve(fid); serr == nil && len(subChain) > 0 {
			if _, why := dirSyncBlock(subChain, roles); why == "" {
				return offlineDropPlan{
					kind:    offlineDropLibrary,
					syncCid: fid,
					name:    firstNonEmpty(t.name, subChain[len(subChain)-1].Name),
					chain:   subChain,
				}
			}
		}
	}
	// 产物是单文件（或查不到产物目录链）：父目录是库内子目录则扫父目录
	if _, why := dirSyncBlock(parentChain, roles); why == "" {
		return offlineDropPlan{
			kind:    offlineDropLibrary,
			syncCid: wp,
			name:    firstNonEmpty(t.name, parentChain[len(parentChain)-1].Name),
			chain:   parentChain,
		}
	}
	// 单文件直接落在媒体库根目录：只同步这一个文件，绝不递归扫整个库根
	if fid != "" && roles[wp] == "library" {
		return offlineDropPlan{
			kind:    offlineDropLibrary,
			syncCid: wp,
			fileID:  fid,
			name:    firstNonEmpty(t.name, fid),
			chain:   parentChain,
		}
	}
	return offlineDropPlan{kind: offlineDropIgnore}
}

// tick 处理一轮离线任务列表（纯编排，便于单测）
func (m *offlineMonitor) tick(tasks []offlineTaskInfo, mine map[string]int64, deps offlineMonitorDeps) {
	var doneNames, failedNames []string
	triggerExtOrganize := false
	type extSyncReq struct {
		cid, fileID, name string
		chain             []browseCrumb
	}
	var extSyncs []extSyncReq
	seenExtSync := map[string]bool{}

	// 单轮内缓存角色表与祖先链查询，避免同一批任务落在同一个目录时重复打接口
	var roles map[string]string
	getRoles := func() map[string]string {
		if roles == nil && deps.roles != nil {
			roles = deps.roles()
		}
		return roles
	}
	chainMemo := map[string][]browseCrumb{}
	chainErr := map[string]error{}
	resolve := func(cid string) ([]browseCrumb, error) {
		if c, ok := chainMemo[cid]; ok {
			return c, nil
		}
		if e, ok := chainErr[cid]; ok {
			return nil, e
		}
		if deps.resolveChain == nil {
			return nil, errDirGone
		}
		c, err := deps.resolveChain(cid)
		if err != nil {
			chainErr[cid] = err
			return nil, err
		}
		chainMemo[cid] = c
		return c, nil
	}

	for _, t := range tasks {
		key := t.key
		prev, seen := m.lastStatus[key]
		m.lastStatus[key] = t.status
		if m.notified[key] || (seen && prev == t.status) {
			continue
		}

		isMine := offlineMineMatch(nil, mine, key, t.name)
		if isMine {
			// 来源链接回填：补任务名与产物 fid（整理认领靠它），
			// 放在「启动前旧任务」闸门之前——重启前提交、重启后才完成的任务该回填还是要填
			if deps.syncDownloadLink != nil {
				deps.syncDownloadLink(t)
			}
			// 排队 → 下载中：115 真正开始下载，再给 5 次快速轮询
			if seen && prev == 0 && t.status == 1 && deps.armFastPoll != nil {
				deps.armFastPoll()
			}
			if !seen && (t.delTime == 0 || t.delTime <= m.bootAt) {
				continue
			}
			switch t.status {
			case 2:
				log.Printf("[离线] 下载完成: %s，开始整理入库", truncateStr(t.name, 60))
				m.notified[key] = true
				doneNames = append(doneNames, truncateStr(t.name, 80))
			case -1:
				log.Printf("[离线] 下载失败: %s（资源问题或 115 任务报错，请重新提交）", truncateStr(t.name, 60))
				failedNames = append(failedNames, truncateStr(t.name, 80))
				m.notified[key] = true
				if deps.markSubFailed != nil {
					deps.markSubFailed(t)
				}
			}
			continue
		}

		// 外部工具提交的任务（115 App / CloudDrive / 其他机器人等）：
		// 排队/下载中且落点在本站关注的区域内时武装快速轮询（10s），下完立刻接管
		if t.status == 0 || t.status == 1 {
			if (!seen || prev != t.status) && deps.armFastPoll != nil {
				p := planOfflineDrop(t, getRoles(), resolve, false)
				if p.kind == offlineDropStaging || p.kind == offlineDropLibrary {
					deps.armFastPoll()
				}
			}
			continue
		}
		if t.status != 2 {
			continue
		}
		// 历史已完成任务：只处理本进程启动之后完成的，避免重启刷整库
		if !seen && (t.delTime == 0 || t.delTime <= m.bootAt) {
			continue
		}
		m.notified[key] = true
		plan := planOfflineDrop(t, getRoles(), resolve, true)
		switch plan.kind {
		case offlineDropStaging:
			log.Printf("[离线] 外部任务下载完成（落入转存目录）: %s，立即触发整理", truncateStr(t.name, 60))
			triggerExtOrganize = true
		case offlineDropLibrary:
			dedupe := plan.syncCid + ":" + plan.fileID
			if !seenExtSync[dedupe] {
				seenExtSync[dedupe] = true
				extSyncs = append(extSyncs, extSyncReq{
					cid: plan.syncCid, fileID: plan.fileID, name: plan.name, chain: plan.chain,
				})
			}
		}
	}

	if len(doneNames) > 0 {
		if deps.notifyDone != nil {
			deps.notifyDone(doneNames)
		}
		if deps.triggerOrganize != nil {
			deps.triggerOrganize()
		}
	} else if triggerExtOrganize && deps.triggerOrganize != nil {
		deps.triggerOrganize()
	}
	if len(failedNames) > 0 && deps.notifyFailed != nil {
		deps.notifyFailed(failedNames)
	}
	for _, s := range extSyncs {
		if deps.enqueueDirSync != nil {
			if err := deps.enqueueDirSync(s.cid, s.fileID, s.name, s.chain); err != nil {
				log.Printf("[离线] ○ 外部任务定向同步入队失败（%s）: %v", truncateStr(s.name, 60), err)
			} else {
				log.Printf("[离线] 外部任务下载完成（落入媒体库）: %s，已排定向同步", truncateStr(s.name, 60))
			}
		}
	}

	// 终态表防膨胀：只保留最近一轮见到的任务
	if len(m.notified) > 500 {
		m.notified = map[string]bool{}
	}
	if len(m.lastStatus) > 1000 {
		m.lastStatus = map[string]int{}
	}
}

// enqueueOfflineDirSync 外部离线任务落入媒体库后排一个后台定向同步任务
func (h *Handler) enqueueOfflineDirSync(cid, fileID, name string, chain []browseCrumb) error {
	if h == nil || h.DB == nil {
		return fmt.Errorf("没有可用的任务队列")
	}
	dedupe := "dirsync:" + cid
	if fileID != "" {
		dedupe += ":" + fileID
	}
	_, err := enqueueJob(h.DB, jobSpec{
		Kind:      "dirsync",
		Title:     "离线同步 STRM《" + shortTitle(firstNonEmpty(name, cid)) + "》",
		DedupeKey: dedupe,
		Source:    "offline",
		Priority:  jobPriorityBackground,
		Params: jobParams{DirSync: &dirSyncJobParams{
			Cid:    cid,
			FileID: fileID,
			Name:   name,
			Chain:  chain,
		}},
	})
	return err
}
