package api

import (
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"115-station/internal/model"
)

// 参考 qmediasync internal/controllers/emby.go 的事件定位执行、p115strmhelper
// helper/mediasyncdel 的 deep.delete 定位方式，独立实现仅限本次事件的台账筛选。
// 原生 library.deleted 也可能来自扫库，仍须检查挂载并复核本地确实已缺失。
func (h *Handler) deepDelOnEmbyDelete(payload map[string]interface{}, deep bool) deepDelOutcome {
	// Jellyfin 插件的删除事件不带文件路径（mediaserver.go），宁可不删
	if why := mediaServerBlock(msFeatDeepDelete); why != "" {
		log.Printf("[深度删除] ○ 跳过：%s", why)
		return deepDelOutcome{}
	}
	return h.processDeepDelEvent(payload, deep, h.runDeepDelete, func() bool {
		select {
		case <-stopCh:
			return false
		case <-time.After(2 * time.Second):
			return true
		}
	})
}

// deepDelOutcome 一条 Emby 事件的联动结果，交给删除通知合并进同一条消息（embydelnotify.go）。
// 全零 = 没动任何东西（开关关着、类型不归深删管、没命中台账、复核后不缺失）
type deepDelOutcome struct {
	Res      deepDelResult
	Rejected string // 被守卫拦下的原因
	Err      string // 执行失败
}

// 注入执行和短暂复核等待，让事件范围、重复事件及恢复场景可用假执行器验证。
func (h *Handler) processDeepDelEvent(payload map[string]interface{}, deep bool,
	execute func([]model.SyncedFile, string) (deepDelResult, error), pause func() bool) (out deepDelOutcome) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[深度删除] ✗ 事件处理异常: %v", r)
		}
	}()
	if !h.loadDeepDelCfg().Enabled {
		return
	}
	// 类型不在白名单是「不归深删管」，不是拦截：删一部片，Emby 刷新时会顺手收掉
	// 空了的片目 Folder 条目，每次都会跟一条 Folder 事件。当拦截报出来就是每删一部
	// 推一条「深度删除被拦下」，用户读成删除失败（2026-09-30 现场）。
	// 拦截记录与通知只留给真正越界的事件（路径 / 布局 / 库根校验失败）
	kind, err := deepDelMediaType(payload)
	if err != nil {
		log.Printf("[深度删除] ○ 跳过 Emby 事件：%v（只联动电影 / 剧 / 季 / 集）", err)
		return
	}
	rels, pcs := h.deepDelLocators(payload, deep)
	if len(rels) == 0 && len(pcs) == 0 {
		log.Printf("[深度删除] ○ 事件缺少有效路径或 pickcode，跳过")
		return
	}
	// 等待同步完成，不能像旧 TryLock 路径一样丢弃事件；等锁不启动任何全库扫描。
	// Acquire 会登记让路请求，正在跑的增量遍历看到有人排队就提前收工
	for !taskMu.Acquire("Emby 深度删除", 10*time.Second) {
		select {
		case <-stopCh:
			return
		default:
		}
	}
	defer taskMu.Unlock()
	cfg := h.loadDeepDelCfg()
	if !cfg.Enabled {
		// 静默丢弃的真实事故（2026-11-30 滚蛋吧！肿瘤君）：事件进来时开关还没开，
		// goroutine 等到锁、读到 disabled、一声不吭 return——用户几分钟后打开开关，
		// 后来的删除正常联动，这一条永远没人管，海报墙从此挂着一张 miss 卡。
		// 等锁最长等了几分钟，配置完全可能中途变过；丢弃必须留痕
		log.Printf("[深度删除] ○ 开关没开，事件不联动（%s %s）。刚打开开关的话，"+

			"这条删除已经错过了：到海报墙手动刮削/删除该片，或对它的目录点「同步 STRM」重建", kind, rels)
		return
	}
	if err := h.checkDeepDelScope(kind, rels); err != nil {
		out.Rejected = h.rejectDeepDelEvent(err.Error())
		return
	}
	rows, matched, err := h.deepDelEventRows(rels, pcs)
	if err != nil {
		out.Rejected = h.rejectDeepDelEvent(err.Error())
		return
	}
	if matched == 0 {
		log.Printf("[深度删除] ○ 事件未命中同步台账，跳过")
		return
	}
	// Emby 可能先发 webhook 再删本地文件；只对本次事件做一次短暂复核。
	// 原生事件保留两次本地确认，不再等待分钟级的后台全库扫描。
	if !deep || len(rows) < matched {
		if !pause() {
			return
		}
		second, _, e := h.deepDelEventRows(rels, pcs)
		if e != nil {
			out.Rejected = h.rejectDeepDelEvent(e.Error())
			return
		}
		if !deep {
			// 只接受两次均缺失的条目；首次尚在的条目再给一次短暂落盘时间。
			if len(rows) < len(second) {
				rows = second
				if !pause() {
					return
				}
				second, _, e = h.deepDelEventRows(rels, pcs)
				if e != nil {
					out.Rejected = h.rejectDeepDelEvent(e.Error())
					return
				}
			}
			before := map[uint]bool{}
			for _, r := range rows {
				before[r.ID] = true
			}
			rows = nil
			for _, r := range second {
				if before[r.ID] {
					rows = append(rows, r)
				}
			}
		} else {
			rows = second
		}
	}
	if len(rows) == 0 {
		log.Printf("[深度删除] ○ 事件命中 %d 条，但无通过本地缺失复核的文件，跳过", matched)
		return
	}
	cfg = h.loadDeepDelCfg()
	if !cfg.Enabled {
		return
	}
	// pickcode 命中的行也必须经过真实库边界校验，不能绕过路径守卫。
	targets := append([]string(nil), rels...)
	for _, row := range rows {
		targets = append(targets, row.RelPath)
	}
	if err := h.checkDeepDelLibraries(targets); err != nil {
		out.Rejected = h.rejectDeepDelEvent(err.Error())
		return
	}
	// 网络核验期间本地文件可能恢复、开关也可能关闭；最后只收缩候选。
	if !h.loadDeepDelCfg().Enabled {
		return
	}
	current, _, err := h.deepDelEventRows(rels, pcs)
	if err != nil {
		out.Rejected = h.rejectDeepDelEvent(err.Error())
		return
	}
	missing := make(map[uint]bool, len(current))
	for _, row := range current {
		missing[row.ID] = true
	}
	confirmed := rows[:0]
	for _, row := range rows {
		if missing[row.ID] {
			confirmed = append(confirmed, row)
		}
	}
	rows = confirmed
	if len(rows) == 0 {
		return
	}
	videos, assets := countKinds(rows)
	log.Printf("[深度删除] ○ 处理本次 Emby 事件：视频 %d / 附属 %d", videos, assets)
	res, err := execute(rows, reasonEmbyWebhook)
	out.Res = res
	if err != nil {
		log.Printf("[深度删除] ✗ 事件删除失败: %v", err)
		out.Err = err.Error()
	}
	return
}

// 不在这里推通知：拦截原因并进那次删除的「Emby 删除」消息（embydelnotify.go），
// 单推一条的话一次删除要收三条消息
func (h *Handler) rejectDeepDelEvent(why string) string {
	log.Printf("[深度删除] ✗ 事件删除已拦下: %s", why)
	h.noteDeepDelete(reasonEmbyWebhook, deepDelResult{}, nil, nil, "rejected", why)
	return why
}

// 只读台账校验库根；只对本次事件的路径执行文件检查，不消费旧 vanish_at 标记。
func (h *Handler) deepDelEventRows(rels, pcs []string) ([]model.SyncedFile, int, error) {
	root := h.orphanLocalRoot()
	if strings.TrimSpace(root) == "" {
		return nil, 0, fmt.Errorf("未配置本地媒体目录")
	}
	if _, err := os.ReadDir(root); err != nil {
		return nil, 0, fmt.Errorf("媒体库根不可访问: %w", err)
	}
	var ledger []model.SyncedFile
	if err := h.DB.Select("rel_path").Find(&ledger).Error; err != nil {
		return nil, 0, err
	}
	if err := checkLibRoots(root, ledger); err != nil {
		return nil, 0, err
	}
	var matches []model.SyncedFile
	for _, rel := range rels {
		// 不接受库根或路径穿越，防止目录前缀匹配扩展成整库删除。
		if path.Clean(rel) != rel || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || !strings.Contains(rel, "/") {
			return nil, 0, fmt.Errorf("事件路径越界或指向库根: %s", rel)
		}
		var part []model.SyncedFile
		query := h.DB.Where("rel_path = ?", rel)
		// STRM 文件永远精确匹配；目录范围已由媒体类型和剧/季布局单独核验。
		if !strings.EqualFold(path.Ext(rel), ".strm") {
			query = h.DB.Where(`rel_path LIKE ? ESCAPE '\'`, likeEscape(rel)+"/%")
		}
		if err := query.Find(&part).Error; err != nil {
			return nil, 0, err
		}
		matches = append(matches, part...)
	}
	for _, pc := range pcs {
		if pc == "" {
			continue
		}
		var part []model.SyncedFile
		if err := h.DB.Where("pick_code = ?", pc).Find(&part).Error; err != nil {
			return nil, 0, err
		}
		matches = append(matches, part...)
	}
	seen := map[uint]bool{}
	var rows []model.SyncedFile
	matched := 0
	for _, r := range matches {
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		if r.OrphanAt != nil || r.RelPath == "" || r.FileID == "" {
			continue
		}
		matched++
		full := filepath.Join(root, filepath.FromSlash(r.RelPath))
		rel, err := filepath.Rel(root, full)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, matched, fmt.Errorf("台账路径越界: %s", r.RelPath)
		}
		if _, err := os.Stat(full); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return nil, matched, fmt.Errorf("本地文件不可访问: %w", err)
		}
		rows = append(rows, r)
	}
	return rows, matched, nil
}

// 神医事件除 Item.Path 外，还可能在 Description 中携带多版本路径和 pickcode。
func (h *Handler) deepDelLocators(payload map[string]interface{}, deep bool) (rels, pickcodes []string) {
	root := h.orphanLocalRoot()
	addRel := func(embyPath string) {
		if embyPath == "" {
			return
		}
		rel := relPathFromLocal(root, h.mapFromEmbyPath(embyPath))
		if rel != "" {
			rels = append(rels, rel)
		}
	}

	item, _ := payload["Item"].(map[string]interface{})
	if p, ok := item["Path"].(string); ok {
		addRel(p)
	}

	if !deep {
		return rels, nil
	}
	// deep.delete 的 Description 是给人看的纯文本，但它是多版本删除时
	// 唯一能拿到全部条目的地方（Item.Path 只有一条）
	desc, _ := payload["Description"].(string)
	for _, p := range parseEmbyItemPaths(desc) {
		addRel(p)
	}
	for _, u := range parseEmbyMountPaths(desc) {
		if pc := pickcodeFromStrmURL(u); pc != "" {
			pickcodes = append(pickcodes, pc)
		}
	}
	return rels, pickcodes
}

// relPathFromLocal 本地绝对路径 → 台账 rel_path（去掉媒体库根前缀）。
// 不在根下面就返回空：拿一个库外的路径去前缀匹配台账是危险的
func relPathFromLocal(root, local string) string {
	root = strings.TrimRight(strings.ReplaceAll(root, "\\", "/"), "/")
	local = strings.TrimRight(strings.ReplaceAll(local, "\\", "/"), "/")
	if root == "" || local == "" || !strings.HasPrefix(local, root+"/") {
		return ""
	}
	return strings.Trim(local[len(root):], "/")
}

// parseEmbyItemPaths 从 deep.delete 的 Description 里抽出全部 Item Path。
//
// 格式（实测）：
//
//	Item Name:
//	海洋奇缘：启航
//
//	Item Path:
//	/media/影视/电影/…/xxx.mkv.strm
//
//	Mount Paths:
//	http://host:6086/d/{pickcode}.mkv?/xxx.mkv
//
// 多版本删除时 Item Path 下会有多行。思路取自 p115strmhelper 的
// parse_item_paths_from_description（Python），这里是重写的 Go 版本
func parseEmbyItemPaths(desc string) []string {
	return parseEmbySection(desc, "Item Path:", func(line string) bool {
		return strings.HasPrefix(line, "/") || strings.HasPrefix(line, `\`) ||
			(len(line) > 2 && line[1] == ':' && (line[2] == '/' || line[2] == '\\'))
	})
}

// parseEmbyMountPaths 同上，取 Mount Paths 段里的 URL（strm 的内容）
func parseEmbyMountPaths(desc string) []string {
	return parseEmbySection(desc, "Mount Paths:", func(line string) bool {
		return strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://")
	})
}

// embyDescSections Description 里的段标题。扫到任意一个就说明当前段结束了
var embyDescSections = []string{"Item Name:", "Item Path:", "Mount Paths:", "Description:", "Other Info:"}

func parseEmbySection(desc, header string, accept func(string) bool) []string {
	if desc == "" {
		return nil
	}
	var out []string
	in := false
	for _, raw := range strings.Split(desc, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if strings.HasPrefix(line, header) {
			in = true
			// 「Item Path: /x/y」这种同行写法也要收
			if v := strings.TrimSpace(strings.TrimPrefix(line, header)); v != "" && accept(v) {
				out = append(out, v)
			}
			continue
		}
		if !in {
			continue
		}
		if line == "" {
			continue
		}
		for _, sec := range embyDescSections {
			if strings.HasPrefix(line, sec) {
				in = false
				break
			}
		}
		if !in {
			continue
		}
		if accept(line) {
			out = append(out, line)
		}
	}
	return out
}

// pickcodeFromStrmURL 从 strm 内容里抠 pickcode：http://host:6086/d/{pickcode}[.ext][?/名字]。
// 剥后缀的规则与 302 端点 handleProxyRedirect 一致（115 pickcode 是纯字母数字）
func pickcodeFromStrmURL(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.Index(u, "?"); i >= 0 {
		u = u[:i]
	}
	i := strings.Index(u, "/d/")
	if i < 0 {
		return ""
	}
	seg := u[i+3:]
	if j := strings.Index(seg, "/"); j >= 0 {
		seg = seg[:j]
	}
	if j := strings.LastIndex(seg, "."); j > 0 {
		seg = seg[:j]
	}
	// 旧版 STRM 用数字 fid 生成 /d/{fid}/…，那不是 pickcode，交给路径那条线去匹配
	if seg == "" || isAllDigits(seg) {
		return ""
	}
	return seg
}
