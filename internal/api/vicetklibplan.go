package api

// ==================== VICETK 库结构共享辅助（2026-12-05 从 vicetkautolib.go 迁出） ====================
//
// 「子目录自动建库」功能已移除（全量/增量 strm 同步本身就按网盘目录层级自动建目录与 strm）。
// 这里只保留 vicetklocal.go（本地库扫描）仍在用的最小集合：
//   vicetkIsVideoFile  视频扩展名判定
//   vicetkLibPlan      本地库扫描的片目/分类结构（vicetkScanLibPlan 产出）

import (
	"path/filepath"
	"strings"

	"115-station/internal/model"
)

// vicetkIsVideoFile 视频文件判定（.strm 也算：strm 库目录同样按它认片目）
func vicetkIsVideoFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".wmv", ".flv", ".mov", ".m2ts", ".ts", ".rmvb", ".strm", ".iso":
		return true
	}
	return false
}

// vicetkLibPlan 库扫描计划（vicetkScanLibPlan / vicetklocal.go 的本地库入台账共用）
type vicetkLibPlan struct {
	Name      string   `json:"name"`        // 库名（= 一级目录名）
	Cid       string   `json:"cid"`         // 115 cid
	PanPath   string   `json:"pan_path"`    // 网盘完整路径（/ESrtm/电影）——存进 Library.Path，卡片映射行直接显示
	Cats      []string `json:"cats"`        // 二级分类目录名（空 = 不分类）
	TitleDirs int      `json:"title_dirs"`  // 识别出的片目目录数（信息展示用）
}

// vicetkHandler 拿一个可写配置的 Handler。Settings 写入统一走它。
// api 包里没有全局 cfg，从 notifyConfigSource（SetupRoutes 时注入的同一个 Config）借。
var vicetkHandler = func() *Handler {
	if notifyConfigSource == nil || model.DB == nil {
		return nil
	}
	return &Handler{DB: model.DB, Config: notifyConfigSource}
}
