package api

import (
 "115-station/internal/model"
	"log"
	"path/filepath"
	"strings"
)

// 增量专用通知：只提交发生变化的路径，禁止调用整库回退链。
func notifyEmbyIncremental(paths []string, kind embyRefreshKind, pan bool) {
	layout := loadLibCategoryLayout()
	var scoped []string
	for _, p := range paths {
		rel, err := filepath.Rel(localMediaRoot(), p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		rel = filepath.ToSlash(rel)
		dir := rel
		if strings.HasSuffix(strings.ToLower(dir), ".strm") {
			dir = filepath.ToSlash(filepath.Dir(dir))
		}
		if incrTitleBoundary(layout, dir) || (kind == embyRefreshDeleted && recordedDeletedTitle(dir)) {
			scoped = append(scoped, p)
		} else {
			log.Printf("[Emby] 增量边界拒绝通知宽目录: %s", p)
		}
	}
	paths = scoped
	if len(paths) == 0 {
		return
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok || !cfg.enabled() {
		return
	}
	if kind == embyRefreshDeleted {
		for _, p := range paths {
			markEmbyDeleted(embyPathOf(cfg, p), pan)
		}
	}
	// 插件的 added 已改成原始路径发现与定向回填；删除只移除精确条目。
	if tryNotifyEmbyPlugin(cfg, paths, kind) {
		return
	}
	if kind == embyRefreshDeleted {
		paths = embyDeleteItems(cfg, func() []embyMediaFolder { return embyMediaFolders(cfg) }, paths)
	}
	var changed []string
	for _, p := range paths {
		if ep := embyPathOf(cfg, p); ep != "" {
			changed = append(changed, ep)
		}
	}
	if len(changed) == 0 {
		return
	}
	log.Printf("[Emby] 增量仅提交变动路径：%d 条，不回退媒体库扫描", len(changed))
	embyReportUpdated(cfg, dedupeStrings(changed), kind.updateType())
	if kind == embyRefreshAdded {
		go embyVerifyIngest(cfg, dedupeStrings(changed))
	}
}

// 删除后台账已清空，使用明确整理记录证明这是片目，不扩大到分类根或整个媒体库。
func recordedDeletedTitle(rel string)bool{
 if model.DB==nil{return false}
 rel=strings.Trim(strings.ReplaceAll(rel,"\\","/"),"/")
 for _,lib:=range loadLibraries(){
  prefix:=normLibLocal(lib.Local);if prefix==""{prefix=normLibLocal(vicetkLocalNameOfLib(lib))};if prefix==""||!strings.HasPrefix(rel,prefix+"/"){continue}
  target:=strings.TrimPrefix(rel,prefix+"/");var count int64
  if model.DB.Model(&model.OrganizeRecord{}).Where("lib_id = ? AND target_dir = ? AND status = ?",lib.ID,target,"success").Count(&count).Error==nil&&count>0{return true}
 }
 return false
}

// 目录必须落在可识别的单部电影/剧集内；分类目录和库根不属于增量遍历目标。
func incrTitleBoundary(layout libCategoryLayout, rel string) bool {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	key, _, _, _, ok := layout.titleOf(rel + "/__incremental_boundary__.strm")
	if ok && key != "" && !layout.isCollectionKey(key) && (rel == key || strings.HasPrefix(rel, key+"/")) {
		return true
	}
	// 自定义分类无需事先写入分类方案；带明确TMDB标记的目录自身及其季目录仍是片目范围。
	// 不从子目录反推父目录，防止分类根因包含影片而被放行。
	for _, segment := range strings.Split(rel, "/") {
		if id, _ := extractTmdbID(segment); id > 0 {
			return !layout.isCollectionKey(rel)
		}
	}
	return false
}
