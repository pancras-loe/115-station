package api

// ==================== VICETK: 挂载库直探调度（2026-12-05，双库模式媒体信息获取） ====================
//
// 用户诉求：①「从挂载库获取媒体信息」要在日志里能看到（无法辨别生效）②全链路
// 各环节日志太简，无法得知做了什么、结果是什么。
//
// 本文件做两件事：
//  1. 双库直探队列：dual 库的条目不再走 Emby PlaybackInfo（strm 直链 ffprobe 3~5s/条
//     且占 115 额度），改经 Link 插件 /api/link/mediaInfo {Path, ProbePath}——
//     插件进程内 ffprobe 读挂载真实文件（CD2/rclone 只读挂载，1~1.4s/条）直写 Emby。
//     每一条都有明确的日志（✔ 成功带轨道数/时长，✗ 失败带原因）。
//  2. 队列入口：QueueDualProbe(strm路径, emby路径) —— metafill 探测分流与
//     全量同步收尾都会调它（dual 库的条目走这里，其余照旧走 embyextract）。
//
// 路径换算：strm 的 Emby 路径 ↔ 挂载内真实文件（同名换扩展名），用
// libsyncmode.go 的 MountFilePath（Local 空的库走 vicetkLocalNameOfLib 兜底）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
)

// dualProbeItem 一个待直探的条目
type dualProbeItem struct {
	EmbyPath string // strm 在 Emby 里的路径（/mnt/share1/ESrtm/电影/…/xxx.strm）
	Label    string // 给日志看的名字
}

// dualProbeQueue 直探队列（内存去重；worker 慢速消费——CD2 挂载 IO 别打满）
var dualProbeQueue struct {
	mu      sync.Mutex
	items   []dualProbeItem
	seen    map[string]bool
	started bool
}

// QueueDualProbe 排一条直探。EmbyPath 必填；重复排入自动去重。
func QueueDualProbe(embyPath, label string) {
	if strings.TrimSpace(embyPath) == "" {
		return
	}
	q := &dualProbeQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.seen == nil {
		q.seen = map[string]bool{}
	}
	if q.seen[embyPath] {
		return
	}
	q.seen[embyPath] = true
	item := dualProbeItem{EmbyPath: embyPath, Label: label}
	if err := persistDualProbe(item, false); err != nil {
		log.Printf("[挂载库探测] 持久化失败，不启动以免丢任务: %v", err)
		delete(q.seen, embyPath)
		return
	}
	q.items = append(q.items, item)
	if !q.started {
		q.started = true
		go dualProbeWorker()
		log.Printf("[挂载库探测] ▶ 队列启动（挂载直探：经 Link 插件 ffprobe 挂载文件直写 Emby）")
	}
}

// dualProbeWorker 按小批次并发探测挂载文件；批内不同路径并行，同路径由seen去重。
func dualProbeWorker() {
	for {
		q := &dualProbeQueue
		q.mu.Lock()
		if len(q.items) == 0 {
			q.started = false
			q.mu.Unlock()
			log.Printf("[挂载库探测] 待处理队列已清空，工作线程待机；单文件成功或失败请查看对应结果")
			return
		}
        n:=4;if len(q.items)<n{n=len(q.items)}
        batch:=append([]dualProbeItem(nil),q.items[:n]...)
		q.items = q.items[n:]
		q.mu.Unlock()

		select {
		case <-stopCh:
			return
		default:
		}
        var jobs []func()error
        for _,it:=range batch{it:=it;jobs=append(jobs,func()error{
            dualProbeOne(it)
            if err:=persistDualProbe(it,true);err!=nil{log.Printf("[挂载库探测] 保存消费状态失败，将在重启后重试: %v",err)}
            q.mu.Lock();delete(q.seen,it.EmbyPath);q.mu.Unlock();return nil
        })}
        log.Printf("[挂载库探测] 并发探测 %d 个媒体文件（上限4，无固定间隔）",len(batch))
        _=runLocalJobs(jobs)
	}
}

// dualProbeOne 探一条：找 dual 库 + 挂载文件 → POST Link 插件 mediaInfo。
// 每一步都有日志——用户要求「能辨别挂载库获取媒体信息生效」。
//
// 路径换算不再写在这里：① Emby 路径 → ② 台账 rel → ③ 挂载真实文件 三步
// 与 /api/emby/mediaInfo 出口**共用** resolveMediaInfoTarget（link_mediainfo.go）。
// 两处各写一遍必然漂移，而漂移的表现是「探的还是 strm」这种极难排查的故障
func dualProbeOne(it dualProbeItem) (success bool) {
	label := firstNonEmpty(it.Label, path2Base(it.EmbyPath))

	mode, mountFile, _, lib, err := resolveMediaInfoTarget(it.EmbyPath)
	switch {
	case err != nil:
		log.Printf("[挂载库探测] ✗ %s：%v", label, err)
		return
	case lib == nil:
		// 换算得出路径但认不出归属库：调用方只把 dual 库的排进来，走到这里说明库配置改过
		log.Printf("[挂载库探测] ○ %s：不属于任何已配置的媒体库，跳过", label)
		return
	case mode != mediaInfoModeProbe:
		// 归属 dual 库但挂载里没有对应文件（挂载断/文件被删/改名对不上）
		log.Printf("[挂载库探测] ✗ %s：挂载内无同名文件（%s）", label, mountPathShort(it.EmbyPath))
		return
	}

	// 经 link-service 转发到 Link 插件 /api/link/mediaInfo（双令牌由它注入——
	// install 轮换令牌后无需改 VICETK 配置）。地址：setting vicetk.link_service_url，
	// 留空按 Emby 同宿主机推导 http://<emby host>:5257
	cfg := loadEmbyRefreshCfgSilent()
	if cfg.ServerURL == "" {
		log.Printf("[挂载库探测] ✗ %s：Emby 未配置，无法定位 link-service", label)
		return
	}
	et := linkServiceEventToken()
	if et == "" {
		log.Printf("[挂载库探测] ✗ %s：link-service 令牌未配置（setting vicetk.link_token，抄 link-service state.json 的 push_token）", label)
		return
	}
	url := strings.TrimRight(cfg.ServerURL, "/")
	if url == "" {
		log.Printf("[挂载库探测] ✗ %s：link-service 地址无法确定（setting vicetk.link_service_url 为空且 Emby 地址不是 host:port 形态）", label)
		return
	}

	body, _ := json.Marshal(map[string]string{
		"Path":      it.EmbyPath,
		"ProbePath": mountFile,
	})
	req, _ := http.NewRequest(http.MethodPost, url+"/api/link/mediaInfo", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Link-Token", et)
	req.Header.Set("X-Emby-Token", cfg.APIKey)

	client := &http.Client{Timeout: 30 * time.Second}
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[挂载库探测] ✗ %s：调 Link 插件失败：%v", label, err)
		return
	}
	defer resp.Body.Close()
	var out struct {
		Status      string `json:"Status"`
		StreamCount int    `json:"StreamCount"`
		Detail      string `json:"Detail"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || out.Status != "ok" {
		log.Printf("[挂载库探测] ✗ %s：插件接口 /api/link/mediaInfo 返回 HTTP %d，状态=%s，详情=%s", label, resp.StatusCode, out.Status, out.Detail)
		return
	}
	// 轨道刚写进条目：Emby 会重新识别并回推一条 library.new —— 片子早在库里，
	// 那是回声不是入库（2026-12-06 真机：03:30 写完轨道 03:31 Emby 就重推四部）。
	// 标记口径与演职人员同步一致（embypeoplenfo.go）：记片目目录不记单个 strm，
	// Emby 报的可能是影片目录也可能是里面的 .strm
	if dir := ledgerDirOfRel(it.EmbyPath); dir != "" {
		markEmbyMetaRewrite(dir)
	}
	log.Printf("[挂载库探测] ✔ %s：挂载文件 %s → %d 条轨道写入 Emby（%.1fs）",
		label, mountPathShort(mountFile), out.StreamCount, time.Since(t0).Seconds())
    if out.StreamCount>0{kickLocalEmby(cfg,localMediaRoot(),true)}
    return out.StreamCount>0
}

// ledgerDirOfRel Emby 路径 → 本地层级里这条 strm 所在的片目目录（本地绝对路径）。
//
// 剧集的季目录不是片目（演职人员的口径是剧目录），往上找到没有季标记的那层为止；
// 电影本身就是片目目录。找不到（路径不在媒体根内）返回空串，调用方跳过标记
func ledgerDirOfRel(embyPath string) string {
	local := embyPathToLocal(loadEmbyRefreshCfgSilent().PathMapping, embyPath)
	if local == "" {
		return ""
	}
	p := filepath2Slash(local)
	dir := dirOfSlash(p)
	dirParsed := parseFileName(path2Base(dir))
	// 季目录（S01 / Season 1 / 第一季）：上一级才是片目。
	// 目录不是季目录时它本身就是片目（如 大时代(1992){tmdb}/大时代(1992).S01E30.strm
	// —— 没有季目录层），不再往上走
	if dirParsed.Season > 0 && !dirParsed.IsMovieTitle() {
		dir = dirOfSlash(dir)
	}
	if dir == "" || dir == "/" {
		return ""
	}
	return dir
}

// dirOfSlash 取父目录（/ 分隔；无父返回空串）
func dirOfSlash(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return ""
	}
	return p[:i]
}

// embyPathToLedgerRel Emby 路径 → 媒体根下相对路径（path_mapping 反向换算）
func embyPathToLedgerRel(embyPath string) string {
	cfg := loadEmbyRefreshCfgSilent()
	local := embyPathToLocal(cfg.PathMapping, embyPath)
	root := strings.TrimRight(localMediaRoot(), "/")
	if root == "" || local == "" {
		return ""
	}
	local = strings.TrimRight(filepath2Slash(local), "/")
	return localRelOrEmpty(root,local)
}

// dualLibOfRel 相对路径归属的库是 dual 模式吗（Local 空走 vicetkLocalNameOfLib 兜底名匹配）。
// 归属判定与 link_mediainfo.go 的 libOfRel 共用一份：那边要认出「单库」也要认，
// 这边只认 dual，各写一遍的话库前缀规则改一次就要修两处
func dualLibOfRel(rel string) *model.Library {
	l := libOfRel(rel)
	if l == nil || libSyncMode(l) != "dual" || strings.TrimSpace(l.MountRoot) == "" {
		return nil
	}
	return l
}

// vicetkLinkToken link-service 的鉴权令牌（push_token，state.json 双令牌之一；
// install 轮换不轮换它都由 link-service 侧鉴权兼容）。
func vicetkLinkToken() string {
	return strings.TrimSpace(settingValueCompat("vicetk.link_token"))
}

// vicetkLinkServiceURL link-service 基址：setting vicetk.link_service_url 优先；
// 留空时按「Emby 与 link-service 同宿主机」推导 http://<emby-host>:5257
func vicetkLinkServiceURL(embyURL string) string {
	if v := strings.TrimSpace(settingValueCompat("vicetk.link_service_url")); v != "" {
		return strings.TrimRight(v, "/")
	}
	// 从 Emby URL 取 host（去 scheme、去端口——8096 是 Emby 的，link-service 是 5257）
	u := embyURL
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexAny(u, "/"); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndex(u, ":"); i >= 0 && !strings.Contains(u[i:], "]") {
		u = u[:i]
	}
	if u == "" {
		return ""
	}
	return "http://" + u + ":5257"
}

// loadEmbyRefreshCfgSilent 不打日志读 Emby 配置（探测是高频路径）
func loadEmbyRefreshCfgSilent() embyRefreshCfg {
	cfg, _ := loadEmbyRefreshCfg()
	return cfg
}

// path2Base / filepath2Slash / mountPathShort 小工具
func path2Base(p string) string {
	p = filepath2Slash(p)
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func filepath2Slash(p string) string {
	return strings.ReplaceAll(p, "\\", "/")
}

func mountPathShort(p string) string {
	p = filepath2Slash(p)
	chars := []rune(p)
	if len(chars) > 42 {
		return "…" + string(chars[len(chars)-40:])
	}
	return p
}

// ProbeChangedDirs 只对「本轮变动目录」做挂载直探（2026-12-05 用户要求：
// 增量模式下挂载探测不必全库重来，变到哪探到哪）。
//
// paths 是本轮增量真正动过的本地绝对路径（新增/移动后的目录、被删的旧目录）。
// 被删的、已经不存在的路径直接跳过；剩下的逐个走 Emby 该目录下的条目，
// dual 库的排进直探队列，其余留给原有探测链路（这里不建任务，避免和 metafill 抢）。
// 返回排进队列的条数；0 表示本轮没有需要探的（日志一行说明）。
func (h *Handler) ProbeChangedDirs(paths []string) (int, string) {
	if len(paths) == 0 {
		return 0, "本轮无变动，无需探测"
	}
	ecfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return 0, "Emby 未配置，跳过探测"
	}
	// 同一目录下的多个路径只留最浅的一个：变动的常常是一批文件，逐个遍历是重复请求
	roots := shallowPaths(paths)
	ledger := scanLedgerTitlesCached()
	seen := map[string]bool{}
	queued, dirs := 0, 0
	for _, root := range roots {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue // 删掉的路径没什么可探
		}
		dirs++
		n, err := walkLocalEmby(ecfg, root, ledger, func(_ string, it embyExtractItem) {
			if it.ID == "" || seen[it.ID] || !it.needsProbe(ecfg.PathMapping) {
				return
			}
			rel := embyPathToLedgerRel(it.Path)
			if rel == "" || dualLibOfRel(rel) == nil {
				return // 只有双库（挂载直探）的条目走这里
			}
			seen[it.ID] = true
			QueueDualProbe(it.Path, it.label())
			queued++
		})
		if err != nil {
			log.Printf("[挂载库探测] ✗ 遍历 %s 失败: %v", mountPathShort(root), err)
			continue
		}
		_ = n
	}
	if queued == 0 {
		// 这句话只说「这一路没排任务」：本条通道只收「双库（有挂载副本）」的条目，
		// 单库的技术信息由入库提前探测负责。此前写的是「没有缺媒体信息」，
		// 遇上 Emby 里条目确实 0 条媒体流时会误导（2026-12-05 现场）
		return 0, fmt.Sprintf("已扫 %d 个变动目录，没有需要挂载直探的双库条目", dirs)
	}
	log.Printf("[挂载库探测] 已提交后台队列：检查目录 %d 个，待探测条目 %d 个；仅处理双库中缺少媒体信息的条目", dirs, queued)
	return queued, fmt.Sprintf("变动目录 %d 个，排入挂载直探 %d 条", dirs, queued)
}

// shallowPaths 去重并去掉被更上层覆盖的路径（/a 在，/a/b 就不必再列一次）
func shallowPaths(paths []string) []string {
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
		if p != "" {
			clean = append(clean, p)
		}
	}
	sort.Strings(clean)
	out := make([]string, 0, len(clean))
	for _, p := range clean {
		covered := false
		for _, kept := range out {
			if p == kept || strings.HasPrefix(p, kept+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}
