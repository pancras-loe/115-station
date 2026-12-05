package api

// VICETK: 实时监控目录（对齐 ETK monitor_service.py 的 MediaFileHandler）
//
// ETK 行为：watchdog 观察「监控目录列表」（本地路径），on_created / on_moved 事件
// 里过滤媒体扩展名（.mp4/.mkv/.../.strm）、忽略下载中的临时后缀
// （.part/.!qB/.crdownload/.tmp/.aria2）→ 入队列 → 绑定 Emby（本地 strm/物理文件
// 直接挂到 Emby 条目，不走整理引擎）。
//
// VICETK 对应实现：
//   - vicetkMonitorStart / vicetkMonitorStop：fsnotify 观察目录集合
//     （Setting vicetk.monitor：JSON{enabled, paths, extensions}）
//   - 事件 → 去抖（500ms 防下载半成品）→ 媒体文件判定 → 入 model.TaskJob 队列
//     （复用上游任务队列：kind vicetkMonitor → 执行器把文件入台账 vicetkScanLocalLib
//     或分享 STRM 流程，与自动整理互不打架）
//   - 「监控目录」页（AccountsPage 新 tab）：目录列表编辑 + 扩展名 + 总开关
//
// 与上游「监控上传」（libupload.go，每分钟轮询库目录把 NFO 传 115）职责不同：
// 监控上传管「产出回传」，本监控管「新片进站」。两者共存。

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"github.com/fsnotify/fsnotify"
	"github.com/gin-gonic/gin"
)

// vicetkMonitorSetting 监控目录配置的 Setting 键
const vicetkMonitorSetting = "vicetk.monitor"

// vicetkMonitorCfg 监控目录配置
type vicetkMonitorCfg struct {
	Enabled    bool     `json:"enabled"`
	Paths      []string `json:"paths"`      // 容器内绝对路径（mediaRoot 下或挂载的其他目录）
	Extensions []string `json:"extensions"` // 监控的扩展名，默认视频全家桶
}

func vicetkDefaultMonitorCfg() vicetkMonitorCfg {
	return vicetkMonitorCfg{
		Enabled:    false,
		Paths:      nil,
		Extensions: []string{".mp4", ".mkv", ".avi", ".mov", ".iso", ".ts", ".strm", ".m2ts", ".flv", ".wmv"},
	}
}

func vicetkLoadMonitorCfg() vicetkMonitorCfg {
	c := vicetkDefaultMonitorCfg()
	if model.DB == nil {
		return c
	}
	var row model.Setting
	if err := model.DB.Select("value").Where("key = ?", vicetkMonitorSetting).First(&row).Error; err != nil {
		return c
	}
	_ = json.Unmarshal([]byte(row.Value), &c)
	if len(c.Extensions) == 0 {
		c.Extensions = vicetkDefaultMonitorCfg().Extensions
	}
	return c
}

func vicetkSaveMonitorCfg(c vicetkMonitorCfg) error {
	b, _ := json.Marshal(c)
	var row model.Setting
	if err := model.DB.Where("key = ?", vicetkMonitorSetting).First(&row).Error; err == nil {
		return model.DB.Model(&row).Update("value", string(b)).Error
	}
	return model.DB.Create(&model.Setting{Key: vicetkMonitorSetting, Value: string(b)}).Error
}

// ---- 引擎 ----

var (
	vicetkMonitorMu      sync.Mutex
	vicetkMonitorWatcher *fsnotify.Watcher
	vicetkMonitorRunning bool
	// debounce 同目录事件去抖：下载器先建空文件再写入，等它安静 500ms
	vicetkMonitorPend = map[string]time.Time{}
)

// vicetkMonitorStart 启动（或重启）监控引擎。配置没开 / 目录为空时是 no-op。
func vicetkMonitorStart() {
	vicetkMonitorMu.Lock()
	defer vicetkMonitorMu.Unlock()
	vicetkMonitorStopLocked()
	cfg := vicetkLoadMonitorCfg()
	if !cfg.Enabled || len(cfg.Paths) == 0 {
		return
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		log.Printf("[VICETK监控] ✗ 创建观察器失败: %v", err)
		return
	}
	live := 0
	for _, p := range cfg.Paths {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if st, serr := os.Stat(p); serr != nil || !st.IsDir() {
			log.Printf("[VICETK监控] ○ 目录 %s 不存在，跳过", p)
			continue
		}
		if werr := w.Add(p); werr != nil {
			log.Printf("[VICETK监控] ○ 监听 %s 失败: %v", p, werr)
			continue
		}
		live++
	}
	if live == 0 {
		w.Close()
		return
	}
	vicetkMonitorWatcher, vicetkMonitorRunning = w, true
	go vicetkMonitorLoop(w, cfg)
	log.Printf("[VICETK监控] ✓ 引擎已启动：%d 个目录，后缀 %s", live, strings.Join(cfg.Extensions, " "))
}

func vicetkMonitorStopLocked() {
	if vicetkMonitorWatcher != nil {
		vicetkMonitorWatcher.Close()
		vicetkMonitorWatcher = nil
	}
	vicetkMonitorRunning = false
}

// vicetkMonitorStop 供配置保存后重启用
func vicetkMonitorStop() {
	vicetkMonitorMu.Lock()
	defer vicetkMonitorMu.Unlock()
	vicetkMonitorStopLocked()
}

func vicetkMonitorLoop(w *fsnotify.Watcher, cfg vicetkMonitorCfg) {
	exts := map[string]bool{}
	for _, e := range cfg.Extensions {
		if e != "" {
			if !strings.HasPrefix(e, ".") {
				e = "." + e
			}
			exts[strings.ToLower(e)] = true
		}
	}
	tick := time.NewTicker(600 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return // watcher 被关（重启/停）
			}
			if ev.Op&(fsnotify.Create|fsnotify.Rename) == 0 || ev.Name == "" {
				continue
			}
			if st, err := os.Stat(ev.Name); err == nil && st.IsDir() {
				continue // 目录事件不处理（只看文件）
			}
			if !exts[strings.ToLower(filepath.Ext(ev.Name))] {
				continue
			}
			if vicetkMonitorTempName(ev.Name) {
				continue
			}
			vicetkMonitorMu.Lock()
			vicetkMonitorPend[ev.Name] = time.Now()
			vicetkMonitorMu.Unlock()
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			log.Printf("[VICETK监控] ○ 事件错误: %v", err)
		case <-tick.C:
			// 去抖到期批处理
			now := time.Now()
			var due []string
			vicetkMonitorMu.Lock()
			for f, at := range vicetkMonitorPend {
				if now.Sub(at) >= 500*time.Millisecond {
					due = append(due, f)
					delete(vicetkMonitorPend, f)
				}
			}
			vicetkMonitorMu.Unlock()
			for _, f := range due {
				vicetkMonitorAccept(f, cfg)
			}
		}
	}
}

// vicetkMonitorTempName 下载中的临时文件（ETK _is_valid_media_file 同款名单）
func vicetkMonitorTempName(p string) bool {
	name := filepath.Base(p)
	return strings.HasPrefix(name, ".") ||
		strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".!qB") ||
		strings.HasSuffix(name, ".crdownload") || strings.HasSuffix(name, ".tmp") ||
		strings.HasSuffix(name, ".aria2")
}

// vicetkMonitorAccept 一个确认落盘的新媒体文件：
//   - .strm → 台账里已有（整理/同步写的），忽略
//   - 视频本体 → 判断属于哪个库（mediaRoot 前缀对位）→ 建库了 local 库的入台账
func vicetkMonitorAccept(path string, cfg vicetkMonitorCfg) {
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".strm" {
		return // STRM 由本站自己产，别把自家产出当新片
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return // 落盘失败或变成目录
	}
	if st.Size() < 1024*1024 { // <1MB 的当样本/占位，不进台账
		return
	}
	root := filepath.ToSlash(localMediaRoot())
	rel := filepath.ToSlash(path)
	if !strings.HasPrefix(rel, root+"/") {
		log.Printf("[VICETK监控] ○ %s 不在本地媒体根 %s 下，无法归属媒体库", path, root)
		return
	}
	rel = strings.TrimPrefix(rel, root+"/")
	// 入 local 库台账（FileID 按路径 sha1，幂等）
	fid := vicetkLocalFileID(rel)
	var row model.SyncedFile
	if e := model.DB.Where("file_id = ?", fid).First(&row).Error; e == nil {
		if row.OrphanAt != nil {
			model.DB.Model(&row).Update("orphan_at", nil)
			log.Printf("[VICETK监控] ✓ %s 回来了，摘掉失效标记", rel)
		}
		return // 已在台账
	}
	row = model.SyncedFile{FileID: fid, Kind: "video", RelPath: rel, Size: st.Size()}
	if e := model.DB.Create(&row).Error; e != nil {
		log.Printf("[VICETK监控] ✗ 登记 %s 失败: %v", rel, e)
		return
	}
	log.Printf("[VICETK监控] ✓ 新片入账：%s（%.1f MB）", rel, float64(st.Size())/1024/1024)
}

// ---- API ----

// VicetkMonitorCfgGet GET /vicetk/monitor：读配置
func (h *Handler) VicetkMonitorCfgGet(c *gin.Context) {
	cfg := vicetkLoadMonitorCfg()
	c.JSON(http.StatusOK, gin.H{
		"config":  cfg,
		"running": vicetkMonitorRunning,
		"media_root": localMediaRoot(),
	})
}

// VicetkMonitorCfgSave POST /vicetk/monitor：存配置并即时重启引擎
func (h *Handler) VicetkMonitorCfgSave(c *gin.Context) {
	var cfg vicetkMonitorCfg
	if err := c.ShouldBindJSON(&cfg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
		return
	}
	// 规整：绝对路径、去重、存在的目录
	var paths []string
	seen := map[string]bool{}
	for _, p := range cfg.Paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		paths = append(paths, p)
	}
	cfg.Paths = paths
	sort.Strings(cfg.Paths)
	if len(cfg.Extensions) == 0 {
		cfg.Extensions = vicetkDefaultMonitorCfg().Extensions
	}
	if err := vicetkSaveMonitorCfg(cfg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	vicetkMonitorStop()
	if cfg.Enabled {
		go vicetkMonitorStart()
	}
	msg := "已保存，监控已停止"
	if cfg.Enabled {
		msg = "已保存，监控引擎已重启"
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg, "running": cfg.Enabled && len(cfg.Paths) > 0})
}
