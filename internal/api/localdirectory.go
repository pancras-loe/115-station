package api

import (
	"115-station/internal/model"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func localDirectoryRoots(l model.Library) []string {
	out := []string{}
	for _, s := range strings.Split(l.LocalPaths, "\n") {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, filepath.Clean(s))
		}
	}
	if len(out) == 0 && l.Local != "" {
		out = append(out, filepath.Join(mediaRoot(), l.Local))
	}
	return out
}

var localDirectoryScanMu sync.Mutex
var localDirectoryMonitorOnce sync.Once
var localDirectoryRetry = map[uint][]string{}

func (h *Handler) startLocalDirectoryMonitor() {
	localDirectoryMonitorOnce.Do(func() {
		h.migrateLocalMonitorLibraries()
		go func() {
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			for range tick.C {
				h.syncLocalDirectoryLibrariesMode(true)
			}
		}()
	})
}
func (h *Handler) syncLocalDirectoryLibraries() { h.syncLocalDirectoryLibrariesMode(false) }
func (h *Handler) syncLocalDirectoryLibrariesMode(realtime bool) {
 if model.DB==nil{return}
	localDirectoryScanMu.Lock()
	defer localDirectoryScanMu.Unlock()
	for _, l := range loadLibraries() {
		if !vicetkIsLocalLib(l) || (realtime && l.Scrape != "auto") {
			continue
		}
		var before []model.SyncedFile
		model.DB.Where("file_id LIKE 'local:%' AND orphan_at IS NULL").Find(&before)
		known := map[string]string{}
		for _, f := range before {
			known[f.FileID] = f.LocalSignature
		}
		a, o, e := vicetkScanLocalLib(l)
		if e != nil {
			log.Printf("[本地增量] ✗ %s：%v", l.Name, e)
			continue
		}
		var after []model.SyncedFile
		model.DB.Where("file_id LIKE 'local:%' AND orphan_at IS NULL").Find(&after)
		var changed []string
		for _, f := range after {
			if n, ok := known[f.FileID]; !ok || n != f.LocalSignature {
				changed = append(changed, f.RelPath)
			}
		}
		changed = dedupeStrings(append(changed, localDirectoryRetry[l.ID]...))
		if a+o > 0 || len(changed) > 0 {
			invalidateLedgerTitles()
			log.Printf("[本地增量] %s：新增 %d，移除 %d", l.Name, a, o)
			for _, root := range localDirectoryRoots(l) {
				handed := false
				var rootChanged []string
                prefix:=localRootKey(l,root)+"/";for _,rel:=range changed{if strings.HasPrefix(rel,prefix){rootChanged=append(rootChanged,rel)}}
				if len(rootChanged) > 0 {
					keys, _ := syncScrapeKeys(loadLibCategoryLayout(), rootChanged)
					if len(keys) > 0 {
						cfg := loadScrapeCfg()
						opts := cfg.opts()
						opts.Upload = false
						opts.Probe = true
						p := &localScrapeParams{Keys: keys, Scrape: opts, Origin: "local", EmbyRefresh: []string{root}}
						_, enqueueErr := enqueueJob(h.DB, jobSpec{Kind: jobKindScrape, Title: "本地目录变更刮削", DedupeKey: fmt.Sprintf("local-directory-scrape:%d", l.ID), Source: "local", Priority: jobPriorityBackground, Params: jobParams{Local: p}, Merge: mergeAutoScrape})
						handed = enqueueErr == nil
						if enqueueErr != nil {
							localDirectoryRetry[l.ID] = changed
							log.Printf("[本地增量] 刮削入队失败：%v", enqueueErr)
						} else {
							delete(localDirectoryRetry, l.ID)
						}
					}
				}
				if !handed {
					h.notifyEmbyRefresh(root)
				}
			}
		}
	}
}

// localRootKey 使用路径哈希稳定区分多根目录，添加或重排目录不改变已有台账键。
func localRootKey(l model.Library, p string) string {
	return normLibLocal(l.Local) + "/root-" + strings.TrimPrefix(vicetkLocalFileID(filepath.ToSlash(filepath.Clean(p))), "local:")[:12]
}
func resolveLocalMediaPath(base, rel string) string {
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	for _, l := range loadLibraries() {
		if !vicetkIsLocalLib(l) || l.LocalPaths == "" {
			continue
		}
		for _, root := range localDirectoryRoots(l) {
			key := localRootKey(l, root)
			if clean == key {
				return root
			}
			if strings.HasPrefix(clean, key+"/") {
				return filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(clean, key+"/")))
			}
		}
	}
	return filepath.Join(base, filepath.FromSlash(rel))
}
func (h *Handler) migrateLocalMonitorLibraries() {
	if model.DB == nil {
		return
	}
	var done model.Setting
	if model.DB.Where("key = ?", "migrate.local-monitor.v1").First(&done).Error == nil {
		return
	}
	cfg := vicetkLoadMonitorCfg()
	for _, root := range cfg.Paths {
		found := false
		for _, l := range loadLibraries() {
			for _, p := range localDirectoryRoots(l) {
				if filepath.Clean(p) == filepath.Clean(root) {
					found = true
				}
			}
		}
		if found {
			continue
		}
		name := "本地-" + filepath.Base(root)+"-"+strings.TrimPrefix(vicetkLocalFileID(root),"local:")[:6]
		l := model.Library{Name: name, Local: name, Cid: vicetkLocalLibCid(root), Kind: vicetkLibKindLocal, SyncMode: "local", LocalPaths: root, MonitorExtensions: strings.Join(cfg.Extensions, " "), Scrape: "manual"}
		if cfg.Enabled {
			l.Scrape = "auto"
		}
		if e := model.DB.Create(&l).Error; e != nil {
			log.Printf("[本地库] 迁移失败：%v", e)
			return
		}
		forgetLibraries()
	}
	cfg.Enabled = false
	if e := vicetkSaveMonitorCfg(cfg); e != nil {
		return
	}
	model.DB.Create(&model.Setting{Key: "migrate.local-monitor.v1", Value: "done"})
}

// 本地待整理只移动已准确识别的片目；保留目录结构及第三方文件名，避免破坏STRM关联。
func (h *Handler) organizeLocalDirectoryLibraries() {
 if !orgStepEnabled("move")||!orgStepEnabled("recognize"){return}
 localDirectoryScanMu.Lock();defer localDirectoryScanMu.Unlock()
	for _, l := range loadLibraries() {
		if !vicetkIsLocalLib(l) || l.LocalPending == "" {
			continue
		}
		roots := localDirectoryRoots(l)
		if len(roots) == 0 {
			continue
		}
		entries, e := os.ReadDir(l.LocalPending)
		if e != nil {
			log.Printf("[本地整理] %s：%v", l.Name, e)
			continue
		}
		tc, e := loadTmdbClient()
		if e != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() && !localDirectoryExtension(l, entry.Name()) {
				continue
			}
			source := filepath.Join(l.LocalPending, entry.Name())
			parsed := parseFileName(entry.Name())
			m, e := tc.recognize(parsed)
			if e != nil {
				continue
			}
			if m != nil && len(m.Twins) > 0 {
				log.Printf("[本地整理] 同名待确认，保留原处：%s", entry.Name())
                rec:=model.OrganizeRecord{Source:entry.Name(),SourceFid:vicetkLocalFileID(source),SourceKind:"local",SourceCid:l.LocalPending,TargetDir:source,LibID:l.ID,Status:orgStatusAwaiting,Stage:"confirm",TmdbID:m.TmdbID,MediaType:m.MediaType,Title:m.Title,Year:m.Year,HoldTwin:true,Message:twinHoldReason(m)};var n int64;h.DB.Model(&model.OrganizeRecord{}).Where("source_fid = ? AND status = ?",rec.SourceFid,orgStatusAwaiting).Count(&n);if n==0{h.DB.Create(&rec)}
				continue
			}
			targetRoot := roots[0]
			if m == nil {
				if l.LocalUnrecognized == "" {
					continue
				}
				targetRoot = l.LocalUnrecognized
			}
			if e := os.MkdirAll(targetRoot, 0755); e != nil {
				continue
			}
			target := filepath.Join(targetRoot, entry.Name())
			if _, e := os.Lstat(target); !os.IsNotExist(e) {
				log.Printf("[本地整理] 保留原处，目标已存在：%s", entry.Name())
				continue
			}
			if e := os.Rename(source, target); e != nil {
				log.Printf("[本地整理] 移动失败，保留原处：%v", e)
			} else {
				log.Printf("[本地整理] %s → %s", entry.Name(), targetRoot)
                if m==nil{rec:=model.OrganizeRecord{Source:entry.Name(),SourceFid:vicetkLocalFileID(target),SourceKind:"local",SourceCid:targetRoot,TargetDir:target,LibID:l.ID,Status:orgStatusAwaiting,Stage:"confirm",Message:"本地内容无法识别，已移入未识别目录，请指定TMDB条目"};model.DB.Create(&rec)}
			}
		}
	}
}
func (h *Handler) confirmLocalDirectoryRecord(rec model.OrganizeRecord,pick *confirmPick)(model.OrganizeRecord,error){
 lib,ok:=libraryByID(rec.LibID);if !ok||!vicetkIsLocalLib(lib){return rec,fmt.Errorf("本地媒体库已不存在")};roots:=localDirectoryRoots(lib);if len(roots)==0{return rec,fmt.Errorf("本地目标目录为空")};id,kind:=rec.TmdbID,rec.MediaType;if pick!=nil{id,kind=pick.TmdbID,pick.MediaType};tc,e:=loadTmdbClient();if e!=nil{return rec,e};m,e:=tc.getByTmdbID(id,kind=="tv");if e!=nil||m==nil{return rec,fmt.Errorf("指定TMDB条目读取失败")}
 source:=filepath.Join(rec.SourceCid,filepath.Base(rec.Source));if (filepath.Clean(rec.SourceCid)!=filepath.Clean(lib.LocalUnrecognized)&&filepath.Clean(rec.SourceCid)!=filepath.Clean(lib.LocalPending))||filepath.Clean(source)!=filepath.Clean(rec.TargetDir){return rec,fmt.Errorf("源路径不在当前未识别目录")};target:=filepath.Join(roots[0],filepath.Base(source));if _,e=os.Lstat(target);!os.IsNotExist(e){return rec,fmt.Errorf("目标已存在，保留原文件")};if e=os.Rename(source,target);e!=nil{return rec,e};rec.Status="success";rec.TmdbID=id;rec.MediaType=kind;rec.Title=m.Title;rec.Year=m.Year;rec.TargetDir=target;rec.Message="人工确认后已移入本地媒体目录";h.DB.Save(&rec);h.syncLocalDirectoryLibraries();var rows []model.SyncedFile;h.DB.Where("file_id LIKE 'local:%' AND orphan_at IS NULL").Find(&rows);var rels []string;for _,r:=range rows{actual:=resolveLocalMediaPath(mediaRoot(),r.RelPath);if actual==target||strings.HasPrefix(actual,target+string(filepath.Separator)){rels=append(rels,r.RelPath)}};keys,_:=syncScrapeKeys(loadLibCategoryLayout(),rels);if len(keys)>0{cfg:=loadScrapeCfg();opts:=cfg.opts();opts.Upload=false;hints:=map[string]scrapeHint{};for _,k:=range keys{hints[k]=scrapeHint{Kind:kind,Title:m.Title,Year:m.Year,TmdbID:id}};_,e=enqueueJob(h.DB,jobSpec{Kind:jobKindScrape,Title:"本地人工确认后刮削",Source:"local",Params:jobParams{Local:&localScrapeParams{Keys:keys,Hints:hints,Scrape:opts,Origin:"local",EmbyRefresh:[]string{target}}}})};return rec,e
}
func localDirectoryExtension(l model.Library, name string) bool {
	raw := l.MonitorExtensions
	if strings.TrimSpace(raw) == "" {
		raw = ".mp4 .mkv .avi .mov .iso .ts .strm .m2ts .flv .wmv"
	}
	ext := strings.ToLower(filepath.Ext(name))
	for _, s := range strings.Fields(raw) {
		if !strings.HasPrefix(s, ".") {
			s = "." + s
		}
		if ext == strings.ToLower(s) {
			return true
		}
	}
	return false
}
func validateLocalDirectoryLibrary(l model.Library) error {
	if strings.TrimSpace(l.Name) == "" {
		return fmt.Errorf("媒体库名称不能为空")
	}
	roots := localDirectoryRoots(l)
	if len(roots) == 0 {
		return fmt.Errorf("请至少设置一个本地目录")
	}
	for i, p := range roots {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("本地目录必须是服务端绝对路径")
		}
		for _, q := range roots[:i] {
			if p == q || strings.HasPrefix(p, q+string(filepath.Separator)) || strings.HasPrefix(q, p+string(filepath.Separator)) {
				return fmt.Errorf("本地目录不能重复或互相包含")
			}
		}
	}
	for _, p := range []string{l.LocalPending, l.LocalUnrecognized} {
		if p != "" && !filepath.IsAbs(p) {
			return fmt.Errorf("工作目录必须是服务端绝对路径")
		}
		for _, q := range roots {
			if p != "" && (p == q || strings.HasPrefix(p, q+string(filepath.Separator)) || strings.HasPrefix(q, p+string(filepath.Separator))) {
				return fmt.Errorf("待整理和未识别目录须与媒体目录分开")
			}
		}
	}
	for _, other := range loadLibraries() {
		if other.ID == l.ID {
			continue
		}
		if vicetkIsLocalLib(other) {
			for _, a := range roots {
				for _, b := range localDirectoryRoots(other) {
					if a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator)) {
						return fmt.Errorf("本地目录与媒体库「%s」重叠", other.Name)
					}
				}
			}
		}
	}
	if l.LocalPending != "" && l.LocalPending == l.LocalUnrecognized {
		return fmt.Errorf("待整理和未识别目录不能相同")
	}
	return nil
}
