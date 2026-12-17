package api

// ==================== 库同步模式（2026-12-05，网盘+挂载双源） ====================
//
// SyncMode 两种：
//   strm302（默认/老数据空值）：传统 302 直链库。媒体信息获取与播放都走网盘
//             直链（VICETK 302 / 6086 /d/ → 115 CDN）。
//   dual     ：网盘+挂载双源。播放仍走 strm 302 直链（不占家宽）；媒体信息由
//             VICETK 对挂载内同名真实文件 ffprobe（~0.1-1.5s/条，可并发，
//             零 115 请求）后经 Link 插件 /api/link/mediaInfo 直写 Emby 条目
//             （vicetkprobe.go）。挂载根 = CD2/rclone 把 115 网盘树挂到本地的
//             只读目录（如 /mnt/cloudnas/115open/ESrtm）。
//
// 路径映射规则：SyncedFile.RelPath 的基名与挂载内真实文件同名（仅扩展名不同：
// .strm ↔ .mkv/.mp4/…）。目录层级两边一致（挂载树 = 115 库目录树镜像）。
// 改名/搬动的兜底走 FileID → PathCache（115 网盘绝对路径）+ 挂载根拼接。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"115-station/internal/model"
)

// normalizeSyncMode 归一化同步模式；未知值回退 strm302
func normalizeSyncMode(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "local":
        return "local"
	case "dual":
		return "dual"
	default:
		return "strm302"
	}
}

// libSyncMode 库的有效同步模式（空 = strm302 老数据兼容）
func libSyncMode(l *model.Library) string {
	if l == nil {
		return "strm302"
	}
	if vicetkIsLocalLib(*l){return "local"}
	if l.SyncMode == "" {
		return "strm302"
	}
	return l.SyncMode
}

// mountReadable dual 模式下挂载根是否可读（探测可用性预检，UI 显示“挂载就绪”）
func mountReadable(l *model.Library) bool {
	if l == nil || libSyncMode(l) != "dual" || l.MountRoot == "" {
		return false
	}
	fi, err := os.Stat(l.MountRoot)
	return err == nil && fi.IsDir()
}

// MountFilePath dual 库：给定 strm 相对路径（RelPath），换算挂载内真实媒体文件路径。
// 规则：同名换扩展名（.strm → 挂载内同名视频）；挂载内找不到时逐个常见扩展名回退。
// 返回空串 = 挂载内没有对应文件（调用方按“探测不可用”处理，走 302 兜底）。
func MountFilePath(l *model.Library, relPath string) string {
	if l == nil || libSyncMode(l) != "dual" || l.MountRoot == "" || relPath == "" {
		return ""
	}
	// strm 相对路径 → 挂载内同层级
	rel := filepath.ToSlash(strings.TrimPrefix(filepath.ToSlash(relPath), "/"))
	cand := filepath.Join(l.MountRoot, filepath.FromSlash(rel))
    // 一次列目录代替逐个Stat不存在的扩展名，减少网络挂载往返。
	// 兜底：目录都在但文件名不同（网盘改过名）——列目录按基名模糊匹配（大小写不敏感）
	dir := filepath.Dir(cand)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
    for _,ext:=range []string{".mkv",".mp4",".ts",".m2ts",".avi",".wmv",".mov",".flv",".webm"}{
        want:=strings.TrimSuffix(filepath.Base(rel),filepath.Ext(rel))+ext
        for _,e:=range entries{if !e.IsDir()&&e.Name()==want{if info,err:=e.Info();err==nil&&info.Mode().IsRegular(){return filepath.Join(dir,e.Name())}}}
    }
	relBase := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
	lowerBase := strings.ToLower(relBase)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name))) == lowerBase && !strings.EqualFold(filepath.Ext(name),".strm") && isVideoName(name) {
            if info,err:=e.Info();err==nil&&info.Mode().IsRegular(){return filepath.Join(dir,name)}
		}
	}
	return ""
}

// ValidateSyncModeReq 保存校验：dual 必须给挂载根且可读，给不出就拒绝并说明
func ValidateSyncModeReq(mode, mountRoot string) error {
	m := normalizeSyncMode(mode)
	if m != "dual" {
		return nil
	}
	if strings.TrimSpace(mountRoot) == "" {
		return fmt.Errorf("双库模式需要填写挂载根目录（CD2/rclone 把网盘挂到本地的只读路径）")
	}
	fi, err := os.Stat(strings.TrimSpace(mountRoot))
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("挂载根不可读: %s（确认 CD2/rclone 挂载已就绪、路径正确）", mountRoot)
	}
	return nil
}
