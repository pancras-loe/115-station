package api

import (
	"testing"

	"115-station/internal/model"
)

func TestParseOfflineTasksWPPathAndLastUpdate(t *testing.T) {
	raws := []map[string]interface{}{
		{
			"name":        "Movie.2026.mkv",
			"info_hash":   "abc123",
			"status":      float64(2),
			"percentDone": float64(100),
			"file_id":     "f100",
			"wp_path_id":  "d200",
			"last_update": float64(1700009999),
		},
		{
			"name":       "Old.mkv",
			"info_hash":  "def456",
			"status":     float64(2),
			"wp_path_id": "d300",
			"del_time":   float64(1700001111),
			"last_update": float64(1700002222),
		},
	}
	got := parseOfflineTasks(raws)
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if got[0].wpPathID != "d200" || got[0].fileID != "f100" || got[0].delTime != 1700009999 {
		t.Fatalf("task[0] mismatch: %+v", got[0])
	}
	// del_time 优先于 last_update
	if got[1].wpPathID != "d300" || got[1].delTime != 1700001111 {
		t.Fatalf("task[1] mismatch: %+v", got[1])
	}
}

func TestPlanOfflineDrop(t *testing.T) {
	roles := map[string]string{
		"LIB":   "library",
		"STAGE": "pending",
		"RED":   "redundant",
	}
	chains := map[string][]browseCrumb{
		"STAGE_SUB": {{"STAGE", "转存"}, {"STAGE_SUB", "子目录"}},
		"LIB":       {{"LIB", "影视"}},
		"LIB_MOV":   {{"LIB", "影视"}, {"LIB_MOV", "电影"}},
		"LIB_DIR":   {{"LIB", "影视"}, {"LIB_MOV", "电影"}, {"LIB_DIR", "新片目录"}},
		"LIB_ROOT_D": {{"LIB", "影视"}, {"LIB_ROOT_D", "根目录下的文件夹"}},
		"OTHER":     {{"OTHER", "个人资料"}},
		"LIB_RED":   {{"LIB", "影视"}, {"RED", "冗余"}, {"LIB_RED", "旧片"}},
	}
	resolveCalls := 0
	resolve := func(cid string) ([]browseCrumb, error) {
		resolveCalls++
		if c, ok := chains[cid]; ok {
			return c, nil
		}
		return nil, errDirGone
	}

	// 1. 直接命中转存目录：零查链
	p := planOfflineDrop(offlineTaskInfo{wpPathID: "STAGE", fileID: "f1"}, roles, resolve, true)
	if p.kind != offlineDropStaging || resolveCalls != 0 {
		t.Fatalf("直接命中转存应零请求: plan=%+v calls=%d", p, resolveCalls)
	}

	// 2. 转存子目录
	p = planOfflineDrop(offlineTaskInfo{wpPathID: "STAGE_SUB", fileID: "f1"}, roles, resolve, true)
	if p.kind != offlineDropStaging {
		t.Fatalf("转存子目录应走整理: %+v", p)
	}

	// 3. 冗余工作区 / 无关目录 → 忽略
	for _, wp := range []string{"RED", "LIB_RED", "OTHER", "0", ""} {
		if got := planOfflineDrop(offlineTaskInfo{wpPathID: wp, fileID: "f1"}, roles, resolve, true); got.kind != offlineDropIgnore {
			t.Fatalf("wp=%q 应忽略，实际 %+v", wp, got)
		}
	}

	// 4. 媒体库子目录 + 产物是文件夹 → 精确只同步产物目录
	p = planOfflineDrop(offlineTaskInfo{wpPathID: "LIB_MOV", fileID: "LIB_DIR", name: "新片目录"}, roles, resolve, true)
	if p.kind != offlineDropLibrary || p.syncCid != "LIB_DIR" || p.fileID != "" {
		t.Fatalf("目录产物应只同步产物目录: %+v", p)
	}

	// 5. 媒体库子目录 + 产物是单文件（查不到目录链）→ 同步父目录
	p = planOfflineDrop(offlineTaskInfo{wpPathID: "LIB_MOV", fileID: "SINGLE_FILE", name: "a.mkv"}, roles, resolve, true)
	if p.kind != offlineDropLibrary || p.syncCid != "LIB_MOV" || p.fileID != "" {
		t.Fatalf("库子目录下单文件应同步父目录: %+v", p)
	}

	// 6. 媒体库根目录 + 产物是文件夹 → 只同步产物目录
	p = planOfflineDrop(offlineTaskInfo{wpPathID: "LIB", fileID: "LIB_ROOT_D", name: "根目录下的文件夹"}, roles, resolve, true)
	if p.kind != offlineDropLibrary || p.syncCid != "LIB_ROOT_D" || p.fileID != "" {
		t.Fatalf("库根下文件夹应同步该文件夹: %+v", p)
	}

	// 7. 媒体库根目录 + 产物是单文件 → 单文件模式，绝不扫整库
	p = planOfflineDrop(offlineTaskInfo{wpPathID: "LIB", fileID: "ROOT_FILE", name: "b.mkv"}, roles, resolve, true)
	if p.kind != offlineDropLibrary || p.syncCid != "LIB" || p.fileID != "ROOT_FILE" {
		t.Fatalf("库根下单文件应带 fileID: %+v", p)
	}
}

func TestOfflineMonitorExternalAndMineRouting(t *testing.T) {
	roles := map[string]string{
		"LIB":   "library",
		"STAGE": "pending",
	}
	chains := map[string][]browseCrumb{
		"LIB_MOV": {{"LIB", "影视"}, {"LIB_MOV", "电影"}},
		"DIR_NEW": {{"LIB", "影视"}, {"LIB_MOV", "电影"}, {"DIR_NEW", "外部新片"}},
		"OTHER":   {{"OTHER", "个人软件"}},
	}
	var (
		orgTriggers int
		fastPolls   int
		doneNotice  []string
		failNotice  []string
		dirSyncs    []string
	)
	deps := offlineMonitorDeps{
		roles: func() map[string]string { return roles },
		resolveChain: func(cid string) ([]browseCrumb, error) {
			if c, ok := chains[cid]; ok {
				return c, nil
			}
			return nil, errDirGone
		},
		triggerOrganize: func() { orgTriggers++ },
		enqueueDirSync: func(cid, fileID, name string, _ []browseCrumb) error {
			dirSyncs = append(dirSyncs, cid+":"+fileID)
			return nil
		},
		armFastPoll:  func() { fastPolls++ },
		notifyDone:   func(names []string) { doneNotice = append(doneNotice, names...) },
		notifyFailed: func(names []string) { failNotice = append(failNotice, names...) },
	}

	mon := newOfflineMonitor(1000)
	mine := map[string]int64{"btih:MINE1": 900}

	// 第 1 轮：
	// - oldExt：重启前已完成 → 跳过
	// - extDL：外部下载中，落入媒体库 → 武装快速轮询
	// - extOtherDL：外部下载中，落入无关目录 → 不武装快速轮询
	// - extStageDone：启动后新完成，落入转存目录 → 触发整理，不发离线完成通知
	// - extLibDone：启动后新完成，落入媒体库 → 入队定向同步，不发离线完成通知
	mon.tick([]offlineTaskInfo{
		{key: "oldExt", name: "历史旧片", wpPathID: "LIB_MOV", fileID: "DIR_NEW", status: 2, delTime: 900},
		{key: "extDL", name: "外部下载中", wpPathID: "LIB_MOV", status: 1},
		{key: "extOtherDL", name: "外部软件", wpPathID: "OTHER", status: 1},
		{key: "extStageDone", name: "外部转存片", wpPathID: "STAGE", fileID: "f9", status: 2, delTime: 1005},
		{key: "extLibDone", name: "外部新片", wpPathID: "LIB_MOV", fileID: "DIR_NEW", status: 2, delTime: 1006},
	}, mine, deps)

	if fastPolls != 1 {
		t.Fatalf("应只对落入库内的下载中任务武装快速轮询: fastPolls=%d", fastPolls)
	}
	if orgTriggers != 1 {
		t.Fatalf("落入转存目录应触发 1 次整理: orgTriggers=%d", orgTriggers)
	}
	if len(doneNotice) != 0 || len(failNotice) != 0 {
		t.Fatalf("外部任务不应发离线完成/失败通知: done=%v fail=%v", doneNotice, failNotice)
	}
	if len(dirSyncs) != 1 || dirSyncs[0] != "DIR_NEW:" {
		t.Fatalf("外部库内任务应定向同步 DIR_NEW: %v", dirSyncs)
	}

	// 第 2 轮：extDL 完成了（1 → 2，单文件产物）+ 本站任务 MINE1 完成了
	mon.tick([]offlineTaskInfo{
		{key: "extDL", name: "外部下载中.mkv", wpPathID: "LIB_MOV", fileID: "FILE_SINGLE", status: 2, delTime: 1020},
		{key: "MINE1", name: "本站片.mkv", wpPathID: "STAGE", fileID: "f10", status: 2, delTime: 1025},
	}, mine, deps)

	if len(doneNotice) != 1 || doneNotice[0] != "本站片.mkv" {
		t.Fatalf("本站任务应发离线完成通知: %v", doneNotice)
	}
	if orgTriggers != 2 {
		t.Fatalf("本站任务完成应再触发整理: orgTriggers=%d", orgTriggers)
	}
	if len(dirSyncs) != 2 || dirSyncs[1] != "LIB_MOV:" {
		t.Fatalf("单文件外部任务完成应同步父目录 LIB_MOV: %v", dirSyncs)
	}
}

func TestApplySingleFileSyncDoesNotMarkOrphans(t *testing.T) {
	newTestDB(t, "single_file_sync.db")
	root := t.TempDir()
	// 台账里已有同库根下的其他文件
	model.DB.Create(&model.SyncedFile{FileID: "existing1", PickCode: "pc0", RelPath: "影视/老片.strm", Kind: "video"})
	h := &Handler{DB: model.DB}

	r := h.applySingleFileSync(nil, root, "影视", []remoteFile{
		{Fid: "new1", PickCode: "pc1", Name: "新片.mkv", Path: "影视"},
	}, nil)
	if r.st.StrmCreated != 1 || len(r.newStrms) != 1 {
		t.Fatalf("应写出 1 个 STRM: %+v", r)
	}
	var old model.SyncedFile
	if err := model.DB.Where("file_id = ?", "existing1").First(&old).Error; err != nil {
		t.Fatal(err)
	}
	if old.OrphanAt != nil {
		t.Fatalf("单文件同步绝不能把同目录其他台账标成失效: %+v", old)
	}
}
