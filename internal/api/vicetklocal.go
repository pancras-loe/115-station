package api

// VICETK: 本地影视库（Kind = "local"）
//
// 两类媒体库（用户需求 2026-11-25）：
//   - strm 库：视频在 115 网盘，本地只放 .strm（302 重定向直链）—— 上游原生形态
//   - local 库：视频文件就在本地磁盘 / 内网存储，不走 115 与 302
//
// 本地库的媒体发现：扫描 mediaRoot()/库名 目录树，把视频文件登记进台账
// （model.SyncedFile，FileID 用本地指纹 "local:"+sha1(绝对路径)），RelPath 与
// strm 库同口径（库名/分类/片目/文件名）。台账是海报墙/刮削/翻译/统计的
// 唯一数据源，本地库入了台账，这些能力全部免费复用：
//   - 海报墙卡片（scanLedgerTitles 聚合，不分 strm/local）
//   - 刮削（execScrapeJob 按台账 key 跑，产物写本地 —— localTitleEmby 同路径）
//   - 角色名翻译（roletranslate 挂在刮削链上，自动生效）
//
// local 库没有 115 语义（Cid 空、无转存、无增量同步、不参与整理引擎的搬移），
// 文件结构由用户自己维护；本扫描器只读不搬。
//
// FileID 唯一性：local: 前缀 + sha1(库内相对路径) —— 同一库内路径唯一即文件唯一，
// 重扫 upsert（FirstOrCreate / OnConflict 不覆盖已有行，避免把刮削状态冲掉）。

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// vicetkLocalKinds 库类型的常量（model.Library.Kind）
const (
	vicetkLibKindStrm  = "strm"  // 302 直链库（默认，老数据空值同义）
	vicetkLibKindLocal = "local" // 本地影视库
)

// vicetkIsLocalLib 这个库是不是本地库（空 Kind 按 strm 处理）
func vicetkIsLocalLib(l model.Library) bool {
	return l.Kind == vicetkLibKindLocal
}

// vicetkLocalFileID 本地文件的台账 FileID：local: + 路径 sha1（库内相对路径）
func vicetkLocalFileID(rel string) string {
	sum := sha1.Sum([]byte(rel))
	return "local:" + hex.EncodeToString(sum[:])
}

// vicetkLocalNameOfLib 本地目录留空的库 → 推断网盘目录名做本地第一层。
// 候选顺序：① PathCache（FileID=cid 的当前目录名，同步/建库时缓存过）
// ② Library.Path（建库时记下的网盘显示路径）的最后一段。零 115 请求。
func vicetkLocalNameOfLib(lib model.Library) string {
	if model.DB == nil {
		return ""
	}
	var pc model.PathCache
	if err := model.DB.Where("file_id = ?", lib.Cid).First(&pc).Error; err == nil {
		if pc.Name != "" {
			return normLibLocal(pc.Name)
		}
		if pc.Path != "" {
			return normLibLocal(path.Base(strings.TrimRight(pc.Path, "/")))
		}
	}
	if p := strings.TrimSpace(lib.Path); strings.HasPrefix(p, "/") {
		return normLibLocal(path.Base(strings.TrimRight(p, "/")))
	}
	return ""
}

// vicetkLocalVideoExists local 库的视频本体在不在（Name 不带扩展名，按所有视频扩展名试一遍）
func vicetkLocalVideoExists(dir, name string) bool {
	if dir == "" || name == "" {
		return false
	}
	for _, ext := range vicetkVideoExts() {
		if fileExists(filepath.Join(dir, name+ext)) {
			return true
		}
	}
	return false
}

// vicetkDirHasVideo 目录树下有没有视频文件（local 库的「还活着」判断）
func vicetkDirHasVideo(dir string) bool {
	if dir == "" {
		return false
	}
	found := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && vicetkIsVideoFile(d.Name()) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// vicetkVideoExts 视频扩展名清单（vicetkIsVideoFile 的表）
func vicetkVideoExts() []string {
	return []string{".mkv", ".mp4", ".avi", ".wmv", ".flv", ".mov", ".m2ts", ".ts", ".rmvb", ".iso"}
}

// vicetkBaseName 视频文件名去扩展名：strm 库剥 .strm；local 库剥视频扩展名
// （xxx.mkv → xxx；NFO 同基名 xxx.nfo，Emby 对本地文件的匹配口径）
func vicetkBaseName(name string) string {
	if strings.EqualFold(filepath.Ext(name), ".strm") {
		return strings.TrimSuffix(name, ".strm")
	}
	for _, ext := range vicetkVideoExts() {
		if strings.EqualFold(filepath.Ext(name), ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

// vicetkScanLocalLib 扫描一个本地库的目录树，把视频文件登记进台账。
// 返回新增/跳过/移除的数量。只读文件系统与台账，不搬任何文件。
//
// 移除 = 上次在台账、这次磁盘上没有的行（置 OrphanAt，与 strm 库失效标记同口径，
// 海报墙自动隐藏，不删行——文件可能只是暂时下线）。
func vicetkScanLocalLib(lib model.Library) (added, orphaned int, err error) {
 return vicetkScanLocalLibMode(lib,true)
}
func vicetkScanLocalLibMode(lib model.Library,markOrphans bool)(added,orphaned int,err error){
	if !vicetkIsLocalLib(lib) {
		return 0, 0, fmt.Errorf("「%s」不是本地库", lib.Name)
	}
	if lib.LocalPaths != "" {
		totalA, totalO := 0, 0
		for _, root := range localDirectoryRoots(lib) {
			one := lib
			one.LocalPaths = ""
			one.Local = localRootKey(lib, root)
			one.Path = root
			a, o, e := vicetkScanLocalLibMode(one,markOrphans)
			totalA += a
			totalO += o
			if e != nil {
				return totalA, totalO, e
			}
		}
		return totalA, totalO, nil
	}
	root := filepath.Join(mediaRoot(), normLibLocal(lib.Local))
	if strings.Contains(lib.Local, "/root-") && filepath.IsAbs(lib.Path) {
		root = lib.Path
	}
	if _, serr := os.Stat(root); serr != nil {
		return 0, 0, fmt.Errorf("本地目录 %s 不存在: %w", root, serr)
	}
	prefix := normLibLocal(lib.Local) + "/"
	seen := map[string]bool{}
    var oldRows []model.SyncedFile
    model.DB.Where("file_id LIKE 'local:%' AND rel_path LIKE ?", prefix+"%").Find(&oldRows)
    bySignature:=map[string]*model.SyncedFile{}
    for i:=range oldRows{if key:=localRenameIdentity(oldRows[i].LocalSignature);key!=""{if _,exists:=bySignature[key];exists{bySignature[key]=nil}else{bySignature[key]=&oldRows[i]}}}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			log.Printf("[VICETK本地库] ○ 访问 %s 失败，跳过: %v", p, werr)
			return werr // 无法完整读取时禁止将未访问文件标记为删除
		}
		if d.IsDir() {
            if p!=root&&strings.HasPrefix(d.Name(),"."){return filepath.SkipDir}
			return nil
		}
        if d.Type()&os.ModeSymlink!=0{return nil}
		if vicetkMonitorTempName(d.Name()) {
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			b, e := os.ReadFile(p)
			if e != nil {
				return e
			}
			u := strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff"))
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
                rel,_:=filepath.Rel(root,p);seen[vicetkLocalFileID(prefix+filepath.ToSlash(rel))]=true
				return nil
			}
		}
		if !localDirectoryExtension(lib, d.Name()) {
			return nil // 只登记视频；NFO/海报等附属文件不进台账（刮削产物自己管理）
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = prefix + filepath.ToSlash(rel)
		fid := vicetkLocalFileID(rel)
		var row model.SyncedFile
		if e := model.DB.Where("file_id = ?", fid).First(&row).Error; e != nil {
			info, infoErr := d.Info();if infoErr!=nil{return infoErr}
            signature:=localFileSignature(info)
            if prev:=bySignature[localRenameIdentity(signature)];prev!=nil&&prev.LocalSignature==signature&&prev.RelPath!=rel{
                oldRel:=strings.TrimPrefix(prev.RelPath,prefix);oldAbs:=filepath.Join(root,filepath.FromSlash(oldRel))
                if _,statErr:=os.Lstat(oldAbs);os.IsNotExist(statErr){
                    if e:=renameLocalSidecars(oldAbs,p);e!=nil{return e}
                    prev.FileID,prev.RelPath,prev.OrphanAt=fid,rel,nil
                    if e:=model.DB.Save(prev).Error;e!=nil{return e};row=*prev;seen[fid]=true;return nil
                }
            }
			row = model.SyncedFile{
				FileID: fid, Kind: "video", RelPath: rel,
				Size: info.Size(),
			}
			if e2 := model.DB.Create(&row).Error; e2 != nil {
				log.Printf("[VICETK本地库] ✗ 登记 %s 失败: %v", rel, e2)
				return e2
			}
			added++
		}
		if info, e := d.Info(); e == nil {
			signature := localFileSignature(info)
			if row.Size != info.Size() || row.LocalSignature != signature {
				model.DB.Model(&row).Updates(map[string]interface{}{"size": info.Size(), "local_signature": signature})
			}
		}
		seen[fid] = true
		return nil
	})
	if err != nil {
		return added, orphaned, err
	}
    if !markOrphans{return added,0,nil}
	// 本库不在磁盘上的行 → 置失效标记
	var rows []model.SyncedFile
	model.DB.Where("file_id LIKE 'local:%' AND rel_path LIKE ?", prefix+"%").Find(&rows)
	now := time.Now()
	for _, r := range rows {
		if !seen[r.FileID] && r.OrphanAt == nil {
			model.DB.Model(&r).Update("orphan_at", now)
			orphaned++
		} else if seen[r.FileID] && r.OrphanAt != nil {
			model.DB.Model(&r).Update("orphan_at", nil) // 回来了，摘掉失效标记
		}
	}
	return added, orphaned, nil
}

// VicetkScanLocalLibs POST /media-libs/local-scan：扫全部本地库（手动触发）
func (h *Handler) VicetkScanLocalLibs(c *gin.Context) {
	libs := loadLibraries()
	type oneResult struct {
		Name     string `json:"name"`
		Added    int    `json:"added"`
		Orphaned int    `json:"orphaned"`
		Error    string `json:"error,omitempty"`
	}
	var out []oneResult
	for _, l := range libs {
		if !vicetkIsLocalLib(l) {
			continue
		}
		a, o, err := vicetkScanLocalLib(l)
		r := oneResult{Name: l.Name, Added: a, Orphaned: o}
		if err != nil {
			r.Error = err.Error()
		}
		out = append(out, r)
	}
	if out == nil {
		out = []oneResult{}
	}
	log.Printf("[VICETK本地库] ✓ 扫描完成：%d 个本地库", len(out))
	c.JSON(http.StatusOK, gin.H{"results": out})
}

// vicetkEnsureKindLocalRoute 把 Kind 写进库创建链 —— mediaLibReq 已扩展 kind 字段，
// applyTo 落库。本地库的 cid 约束放开：validateLibraries 要求 Cid 非空去重，
// local 库 cid 用 "local-<name>" 占位，不会与 115 cid 撞车。

// vicetkLocalLibCid 本地库的占位 cid
func vicetkLocalLibCid(name string) string {
	sum := sha1.Sum([]byte("vicetk-local-lib:" + name))
	return "vicetklocal-" + hex.EncodeToString(sum[:8])
}

// vicetkScanPlanLocal 扫描本地目录树产出建库计划（与网盘版 vicetkScanLibPlan 同口径，
// 数据源是本地文件系统）。limit 层数：最多往下钻 maxDepth 层找分类/子分类；
// 任何一层出现「视频文件」即认定为片目层，不再往下。
func vicetkScanPlanLocal(root string, maxDepth int) ([]vicetkLibPlan, error) {
	if _, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("目录不存在: %w", err)
	}
	if maxDepth < 2 {
		maxDepth = 2
	}
	var plans []vicetkLibPlan
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		plan := vicetkLibPlan{Name: e.Name()}
		vicetkScanCatsLocal(filepath.Join(root, e.Name()), &plan, 1, maxDepth)
		sort.Strings(plan.Cats)
		plans = append(plans, plan)
	}
	return plans, nil
}

// vicetkScanCatsLocal 递归认分类：目录里全是目录 → 子目录是分类；
// 目录里有视频文件 → 它是片目层（TitleDirs++，停）。
// 分类再带子分类时合并成「分类/子分类」路径（用户的三级结构：大陆TV 之类）。
func vicetkScanCatsLocal(dir string, plan *vicetkLibPlan, depth, maxDepth int) {
	if depth >= maxDepth {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	hasVideo := false
	var subdirs []fs.DirEntry
	for _, e := range entries {
		if e.IsDir() {
			subdirs = append(subdirs, e)
		} else if vicetkIsVideoFile(e.Name()) {
			hasVideo = true
		}
	}
	if hasVideo {
		plan.TitleDirs++
		return // 片目层，不往下
	}
	for _, sd := range subdirs {
		name := sd.Name()
		subEntries, serr := os.ReadDir(filepath.Join(dir, name))
		subHasVideo := false
		var subSubs []fs.DirEntry
		if serr == nil {
			for _, se := range subEntries {
				if se.IsDir() {
					subSubs = append(subSubs, se)
				} else if vicetkIsVideoFile(se.Name()) {
					subHasVideo = true
				}
			}
		}
		if subHasVideo {
			// 二级目录本身就是片目（库不分类，片目平铺在库根下）
			plan.TitleDirs++
			continue
		}
		if len(subSubs) == 0 || depth+1 >= maxDepth {
			plan.Cats = append(plan.Cats, name) // 二级分类（片目在它下面）
			continue
		}
		// 子分类：把「分类/子分类」合成一条（刮削落位时按整段相对路径建目录）
		for _, ssd := range subSubs {
			plan.Cats = append(plan.Cats, name+"/"+ssd.Name())
		}
	}
}
