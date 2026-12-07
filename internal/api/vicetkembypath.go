package api

// VICETK: Emby 路径映射的简化（ETK 式）
//
// 上游设计：映射拆「本地侧 / Emby 侧」两个输入 + 跟随模式 + 推算证据链 + 对账联动，
// 复杂度高。用户实际只需要两件事：
//  1. 从 Emby 拿到媒体库路径（API 密钥调 /Library/VirtualFolders，ETK 同款）；
//  2. 在本地挂载目录里点选对应的目录。
//
// 本文件提供两个只读接口（不动 path_mapping 的存储格式，5 个下游消费者零改动）：
//   GET /emby/libraries-paths  → Emby 里每个媒体库的名字 + 路径（Locations）
//   GET /emby/local-paths?sub= → 本地媒体根下的目录树（点选用）
//
// 前端「从 Emby 读取」按钮拉前者；本地侧改成目录选择器用后者。选中后照旧拼成
// 「本地#Emby」存 path_mapping——所有下游逻辑（embyPathToLocal 等）不需要知道
// 映射是怎么填出来的。

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// VicetkEmbyLibrariesPaths GET /emby/libraries-paths
// 用已保存的 Emby 连接（地址+API密钥）拉媒体库清单：名字 + Locations（Emby 侧路径）。
// 这是 ETK get_emby_libraries / VirtualFolders 的同款做法。
func (h *Handler) VicetkEmbyLibrariesPaths(c *gin.Context) {
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		c.JSON(http.StatusOK, gin.H{"configured": false, "error": "先填好 Emby 服务器地址与 API 密钥并保存"})
		return
	}
	libs, err := embyVirtualFolders(cfg)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"configured": true, "error": "读取 Emby 媒体库失败：" + err.Error()})
		return
	}
	type lib struct {
		Name      string   `json:"name"`
		Locations []string `json:"locations"`
	}
	out := make([]lib, 0, len(libs))
	for _, l := range libs {
		// 收集型（盒子）没有 Location 也列出，用户能看到全貌
		out = append(out, lib{Name: l.Name, Locations: l.Locations})
	}
	c.JSON(http.StatusOK, gin.H{"configured": true, "libraries": out})
}

// VicetkEmbyLocalPaths GET /emby/local-paths?sub=电影
// 本地媒体根（MEDIA_ROOT）下的目录树浏览：不带 sub 列根层，带 sub 列该子目录下一层。
// 给路径映射的本地侧选择器用（点选替代手填）。
func (h *Handler) VicetkEmbyLocalPaths(c *gin.Context) {
	root := localMediaRoot()
	sub := strings.Trim(c.Query("sub"), "/ ")
	base := root
	if sub != "" {
		// 防越界：只允许 root 下的相对子目录
		cand := filepath.Join(root, filepath.FromSlash(sub))
		if !strings.HasPrefix(cand, root) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "路径越界"})
			return
		}
		base = cand
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "目录读不了：" + err.Error()})
		return
	}
	type dirItem struct {
		Name  string `json:"name"`
		Path  string `json:"path"` // root 下的相对路径（选择器回填用）
		Empty bool   `json:"empty"`
	}
	var dirs []dirItem
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		rel := name
		if sub != "" {
			rel = sub + "/" + name
		}
		empty := false
		if inner, ierr := os.ReadDir(filepath.Join(base, name)); ierr == nil {
			empty = len(inner) == 0
		}
		dirs = append(dirs, dirItem{Name: name, Path: rel, Empty: empty})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Name < dirs[j].Name })
	if dirs == nil {
		dirs = []dirItem{}
	}
	c.JSON(http.StatusOK, gin.H{"root": root, "sub": sub, "dirs": dirs})
}
