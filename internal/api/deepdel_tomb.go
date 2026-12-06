package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ==================== 只清本地的深度删除 ====================
//
// 一条 Emby 删除事件有两种落地方式，由 deepdel.pan_source 决定：
//
//	pan_source = true  → runDeepDelete：先删 115 网盘源文件（进回收站），再清本地与台账。
//	                     STRM 路径与网盘一致，网盘目录删了本地也就空了，没有复活问题。
//	pan_source = false → runLocalMirrorDelete（本文件）：网盘源文件一个不动，
//	                     只删本地 STRM 树与台账行。用户点删除通常只是不想在媒体库里看到，
//	                     不代表要销毁网盘上的原始视频，这也是 emby-toolkit 的做法
//	                     （它那条 library.deleted 里 del_pcs / del_123 都是空的）。
//
// 只清本地有一个必须配套的东西：墓碑。网盘文件还在，下一次全量同步照网盘清单
// 把 STRM 原样生成回来、Emby 重新入库、海报墙重新出现，删除等于白做。
// 所以每个被删掉的路径都记进 DeepDeleteTombstone，applySyncResults 落盘前跳过它。

// tombstoneSet 墓碑按粒度分开：目录走前缀命中，文件走完全相等。
//
// 分开是必须的：删了整部剧，它下面每一集都不该再生成（前缀）；
// 只删了第 5 集，同目录别的集还要照常生成（相等）。
// 混在一张表里按前缀判，「E05.strm」会命中「E05.strm.bak」这种同前缀的别的文件
type tombstoneSet struct {
	dirs  []string
	files []string
}

func (s tombstoneSet) empty() bool { return len(s.dirs) == 0 && len(s.files) == 0 }

// tombstoned 这个本地相对路径是否落在已删除的路径上
func (s tombstoneSet) hit(rel string) bool {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return false
	}
	for _, d := range s.dirs {
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	for _, f := range s.files {
		if rel == f {
			return true
		}
	}
	return false
}

// buildTombstoneSet 读全表墓碑并分好粒度。
//
// 读失败时返回空集并打日志，不阻断落盘：墓碑读不出来是数据库故障，
// 那种情况下同步本身也走不远。宁可这一次可能复活，也不要让整轮同步停摆
func buildTombstoneSet(db *gorm.DB) tombstoneSet {
	if db == nil {
		return tombstoneSet{}
	}
	var rows []model.DeepDeleteTombstone
	if err := db.Select("rel_path", "kind").Find(&rows).Error; err != nil {
		log.Printf("[同步] ✗ 读不出删除墓碑，本次不做墓碑过滤（刚删掉的片可能被重新生成）: %v", err)
		return tombstoneSet{}
	}
	var out tombstoneSet
	for _, r := range rows {
		p := strings.Trim(strings.TrimSpace(r.RelPath), "/")
		if p == "" {
			continue
		}
		if r.Kind == "dir" {
			out.dirs = append(out.dirs, p)
		} else {
			out.files = append(out.files, p)
		}
	}
	return out
}

// runLocalMirrorDelete 只清本地的深度删除：删本地 STRM 树与台账行，不碰网盘。
//
// 与 runDeepDelete 的顺序不同：这里没有网盘删除，所以先算清要收哪些目录，
// 再依次「删本地 → 删台账 → 留墓碑 → 通知 Emby」。台账与墓碑必须一起写：
// 只删台账不留墓碑，下一次全量同步会照网盘清单原样生成回来。
func (h *Handler) runLocalMirrorDelete(rows []model.SyncedFile, reason string) (deepDelResult, error) {
	res := deepDelResult{}
	if len(rows) == 0 {
		return res, nil
	}
	root := h.orphanLocalRoot()
	if strings.TrimSpace(root) == "" {
		return res, fmt.Errorf("未配置本地媒体目录")
	}
	res.Videos, res.Assets = countKinds(rows)

	// 认标题目录。三级回退，越往后越保守：
	//   1) 布局认得出（layout.titleOf）—— 最准，分类规则、多级库、合集目录都覆盖
	//   2) 认不出时用这行的共同父目录 —— Events 的 rows 全来自同一条 Series/Season 事件，
	//      共同前缀就是标题目录。必须再过一道「不是分类目录」的检查，
	//      否则多路径事件（Description 里带好几部片）会把前缀退到分类目录
	//   3) 还不行就逐文件删 —— 宁可留下空目录让用户手删，也不能把分类目录当成一部剧收掉
	layout := loadLibCategoryLayout()
	dirs := map[string]bool{}
	fileRels := make([]string, 0, len(rows))
	fids := make([]string, 0, len(rows))
	allRels := make([]string, 0, len(rows))
	seenFid := map[string]bool{}
	for _, r := range rows {
		if r.RelPath == "" {
			continue
		}
		allRels = append(allRels, strings.Trim(filepath.ToSlash(r.RelPath), "/"))
		if r.FileID != "" && !seenFid[r.FileID] {
			seenFid[r.FileID] = true
			fids = append(fids, r.FileID)
		}
	}
	titleKeys := map[string]bool{}
	unresolved := make([]string, 0, len(rows))
	for _, rel := range allRels {
		if key, _, _, _, ok := layout.titleOf(rel); ok && key != "" {
			titleKeys[key] = true
		} else {
			unresolved = append(unresolved, rel)
		}
	}
	// 布局认出的标题目录必须唯一：一条事件里出现两个片目，说明这行混了，
	// 按任何一个删都可能越界，整体退回逐文件
	if len(titleKeys) > 1 {
		log.Printf("[深度删除] ○ 本次事件跨越 %d 个片目，改为逐文件清理（不整目录删）", len(titleKeys))
		unresolved = allRels
		titleKeys = map[string]bool{}
	}
	for k := range titleKeys {
		dirs[k] = true
	}
	if len(dirs) == 0 && len(unresolved) > 0 {
		if key := deepDelCommonTitleDir(unresolved, layout); key != "" {
			dirs[key] = true
			unresolved = nil
		}
	}
	fileRels = append(fileRels, unresolved...)
	res.Fids = len(fids)
	res.Title = deepDelTitle(allRels)

	// 整目录收掉。网盘上没了、Emby 也可能已经删了 STRM，
	// 但目录里还躺着 Emby 与刮削写的 NFO、剧照，不整个删会永远留着
	var removed []string
	for d := range dirs {
		full := filepath.Join(root, filepath.FromSlash(d))
		if st, err := os.Stat(full); err == nil && st.IsDir() {
			if err := os.RemoveAll(full); err != nil {
				log.Printf("[深度删除] ✗ 删本地目录失败 %s: %v", d, err)
				return res, fmt.Errorf("删本地目录失败 %s: %w", d, err)
			}
			removed = append(removed, d)
		}
		// 台账里这个目录下的所有行（含没进 rows 的附属文件行）
		h.DB.Where(`rel_path = ? OR rel_path LIKE ? ESCAPE '\'`, d, likeEscape(d)+"/%").Delete(&model.SyncedFile{})
		if err := h.saveTombstone(d, "dir", res.Title, reason); err != nil {
			return res, err
		}
	}

	// 认不出片目的零散文件：逐个删
	for _, rel := range fileRels {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			log.Printf("[深度删除] ✗ 删本地文件失败 %s: %v", rel, err)
			return res, fmt.Errorf("删本地文件失败 %s: %w", rel, err)
		}
		h.DB.Where("rel_path = ?", rel).Delete(&model.SyncedFile{})
		if strings.EqualFold(path.Ext(rel), ".strm") {
			dropStrmCompanions(root, rel)
		}
		if err := h.saveTombstone(rel, "file", res.Title, reason); err != nil {
			return res, err
		}
	}

	// 台账兜底：带 fid 但上面两条都没覆盖到的附属行，按 fid 精确删，
	// 避免台账里留孤儿行让海报墙继续显示
	if len(fids) > 0 {
		h.DB.Where("file_id IN ?", fids).Delete(&model.SyncedFile{})
	}

	if len(removed) > 0 {
		log.Printf("[深度删除] ○ 已清本地目录 %d 个（网盘源文件保留，已留墓碑防复活）", len(removed))
		go notifyEmbyDeleted(absUnder(root, removed)...)
	}
	log.Printf("[深度删除] ✓ %s：只清本地（视频 %d / 附属 %d），网盘源文件未动",
		res.Title, res.Videos, res.Assets)
	h.noteDeepDelete(reason, res, allRels, fids, "done", "只清本地，网盘源文件保留")
	if h.loadDeepDelCfg().notify() && reason != reasonEmbyWebhook {
		go NotifyMessage(kindDelete, "🗑️ 深度删除（只清本地）", fmt.Sprintf(
			"%s\n已清掉本地 %d 个文件（视频 %d / 附属 %d）\n115 网盘源文件保留，没有删除",
			res.Title, res.Fids, res.Videos, res.Assets))
	}
	return res, nil
}

// deepDelCommonTitleDir 布局认不出片目时的第二级回退：取这批文件的共同父目录。
//
// 同一条 Series/Season 事件的 rows 必然落在同一个标题目录下，共同前缀就是它。
// 但共同前缀可能退到分类目录（多路径事件、或认库失败），所以还要过三道：
//   - 不是分类目录 / 库根（deepDelIsCategoryDir）
//   - 至少比库根深一层（前面那句已经覆盖，这里只是显式再说一次）
//   - 这个目录名本身有「是剧」的证据（deepDelTitleEvidence）
//
// 任何一道不过就返回空，调用方退化成逐文件清理 —— 保留一个空目录，
// 比误删一整个分类目录便宜得多。
func deepDelCommonTitleDir(rels []string, layout libCategoryLayout) string {
	if len(rels) == 0 {
		return ""
	}
	parts := strings.Split(path.Dir(rels[0]), "/")
	for _, r := range rels[1:] {
		p := strings.Split(path.Dir(r), "/")
		n := 0
		for n < len(parts) && n < len(p) && parts[n] == p[n] {
			n++
		}
		parts = parts[:n]
		if len(parts) == 0 {
			return ""
		}
	}
	key := strings.Join(parts, "/")
	if key == "" || key == "." {
		return ""
	}
	if deepDelIsCategoryDir(layout, key) {
		return ""
	}
	// 取台账里这个前缀下的行做证据判断（不含本批已确认缺失的行也没关系：
	// 那些行还没删，仍在表里）
	var rows []model.SyncedFile
	if err := model.DB.Where(`rel_path LIKE ? ESCAPE '\'`, likeEscape(key)+"/%").Find(&rows).Error; err != nil {
		return ""
	}
	if !deepDelTitleEvidence(rows, path.Base(key)) {
		return ""
	}
	return key
}

// saveTombstone 记一笔墓碑。同一个路径重复删除时覆盖，不堆积
func (h *Handler) saveTombstone(rel, kind, title, reason string) error {
	rel = strings.Trim(strings.TrimSpace(rel), "/")
	if rel == "" {
		return nil
	}
	if err := h.DB.Where("rel_path = ?", rel).Delete(&model.DeepDeleteTombstone{}).Error; err != nil {
		return err
	}
	return h.DB.Create(&model.DeepDeleteTombstone{
		RelPath: rel, Kind: kind, Title: title, Reason: reason,
	}).Error
}

// clearTombstonesUnder 清掉某个目录（含其后代）下所有墓碑，返回清掉的条数。
//
// 给「手动同步 STRM」用：用户在某个目录上点了同步，就是明确要求这个目录的 STRM 存在，
// 之前的删除意图到此为止。不这么做的话，同步完看着好了，下一次全量同步又给它跳过 ——
// 用户只会觉得「同步坏了」。prefix 为空（库根）时不动手，避免一次误点清空全表。
func clearTombstonesUnder(db *gorm.DB, prefix string) int {
	if db == nil {
		return 0
	}
	prefix = strings.Trim(filepath.ToSlash(strings.TrimSpace(prefix)), "/")
	if prefix == "" {
		return 0
	}
	var tombs []model.DeepDeleteTombstone
	if err := db.Select("id", "rel_path").Find(&tombs).Error; err != nil {
		return 0
	}
	ids := make([]uint, 0, len(tombs))
	for _, t := range tombs {
		p := strings.Trim(t.RelPath, "/")
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return 0
	}
	if err := db.Where("id IN ?", ids).Delete(&model.DeepDeleteTombstone{}).Error; err != nil {
		return 0
	}
	return len(ids)
}

// tombstoneMatchIDs 这次删除的 rel 覆盖到哪几块墓碑：rel 是墓碑的祖先、本身或后代都算。
//
// 逐条比对而不是写 SQL：路径里的 _ / % 会被 LIKE 当成元字符（「第1_集」这种名字
// 在真实数据里就有），墓碑总共几百条，Go 侧比一遍更准也够快。
func tombstoneMatchIDs(tombs []model.DeepDeleteTombstone, rels []string) []uint {
	norm := make([]string, 0, len(rels))
	for _, rel := range rels {
		if p := strings.Trim(filepath.ToSlash(rel), "/"); p != "" {
			norm = append(norm, p)
		}
	}
	if len(norm) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(tombs))
	for _, t := range tombs {
		p := strings.Trim(t.RelPath, "/")
		if p == "" {
			continue
		}
		for _, rel := range norm {
			// 墓碑是标题目录（rel 的祖先）、rel 本身、或 rel 的后代，都算这次删除的产物
			if rel == p || strings.HasPrefix(rel, p+"/") || strings.HasPrefix(p, rel+"/") {
				ids = append(ids, t.ID)
				break
			}
		}
	}
	return ids
}

// RestoreDeepDelete 撤销一次「只清本地」的删除：清掉这次删除留下的墓碑，
// 下一次全量同步（或扫库）就会照着网盘清单把 STRM 生成回来，片也重新入库。
//
// 不改网盘、也不改 Emby：恢复靠的是重扫，所以这里只负责「把挡路的那块牌子拿掉」。
// 判断「该清哪几条」在 Go 里做，不用 SQL 通配符 —— 路径里的 _ / % 会被 LIKE 当成元字符，
// 墓碑总共几百条，逐条比对更准也够快。
func (h *Handler) RestoreDeepDelete(c *gin.Context) {
	id := c.Param("id")
	var rec model.DeepDeleteRecord
	if err := h.DB.First(&rec, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "没有这条删除记录"})
		return
	}
	var rels []string
	_ = json.Unmarshal([]byte(rec.RelPaths), &rels)
	if len(rels) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "这条记录没留下路径，无法判断该清哪些墓碑"})
		return
	}
	var tombs []model.DeepDeleteTombstone
	if err := h.DB.Find(&tombs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ids := tombstoneMatchIDs(tombs, rels)
	if len(ids) == 0 {
		c.JSON(http.StatusOK, gin.H{"cleared": 0,
			"message": "这次删除没留墓碑（可能是「同时删网盘」模式下删的，网盘文件已经没了，恢复不了）"})
		return
	}
	if err := h.DB.Where("id IN ?", ids).Delete(&model.DeepDeleteTombstone{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	log.Printf("[深度删除] ○ 恢复「%s」：清掉 %d 条删除记录，下次全量同步会把它带回来", rec.Title, len(ids))
	c.JSON(http.StatusOK, gin.H{"cleared": len(ids),
		"message": fmt.Sprintf("已放开 %d 条删除记录。到「同步」页对 %s 所在的库跑一次全量同步，片就会重新生成 STRM 并入库", len(ids), rec.Title)})
}
