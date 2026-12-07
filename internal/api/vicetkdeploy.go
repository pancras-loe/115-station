package api

// ==================== VICETK 部署 compose 模板（2026-12-05，多路径映射） ====================
//
// 部署阶段用的 docker-compose.vicetk.yml 模板：多 Strm 库 / 本地媒体库 / 挂载库路径映射。
// 权威样例在仓库根 docker-compose.vicetk.example.yml（部署文档引用它）；
// 本文件的 BuildVicetkComposeEntries / RenderVicetkCompose 按 model.Library 配置
// 渲染同结构的 compose，供后续「导出部署文件」等自动化使用（当前无 HTTP 入口）。
//
// 映射约定（与 Emby / Link 插件三端一致）：
//   strm/本地库：宿主机路径 ↔ /media/<Local>（媒体根 MEDIA_ROOT，strm 落盘或 direct 读）
//   挂载库（SyncMode=dual）：CD2/rclone 挂载根 ↔ /mnt/cloudnas/<Local>（只读，探测源）

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"115-station/internal/model"
)

const vicetkCtrMountRoot = "/mnt/cloudnas"

// DeployComposeEntry 一个库的挂载映射行
type DeployComposeEntry struct {
	LibID     uint   `json:"lib_id"`
	LibName   string `json:"lib_name"`
	Kind      string `json:"kind"`      // strm | local
	SyncMode  string `json:"sync_mode"` // strm302 | dual
	Local     string `json:"local"`
	HostMedia string `json:"host_media"`
	HostMount string `json:"host_mount"`
	CtrMedia  string `json:"ctr_media"`
	CtrMount  string `json:"ctr_mount"`
	MountRO   bool   `json:"mount_ro"`
}

// libKind 库类型（空按 strm 老数据兼容）
func libKind(l *model.Library) string {
	if l == nil || l.Kind == "" {
		return "strm"
	}
	return l.Kind
}

// libLocalOrFallback 库本地目录名；Local 为空（老数据迁移）回退网盘路径末段，再回退库名
func libLocalOrFallback(l *model.Library) string {
	if strings.TrimSpace(l.Local) != "" {
		return l.Local
	}
	seg := strings.Trim(strings.ReplaceAll(filepath.ToSlash(l.Path), "\\", "/"), "/")
	if seg != "" {
		name := seg[strings.LastIndex(seg, "/")+1:]
		if strings.TrimSpace(name) != "" {
			return name
		}
	}
	return l.Name
}

// pathJoinRoot 根 + 相对路径（正斜杠规范）
func pathJoinRoot(root, rel string) string {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
	if rel == "" {
		return root
	}
	return root + "/" + rel
}

// BuildVicetkComposeEntries 从库列表构建映射行（含路径查重提示）
func BuildVicetkComposeEntries(libs []model.Library, mediaRoot string) ([]DeployComposeEntry, []string) {
	entries := make([]DeployComposeEntry, 0, len(libs))
	var notice []string
	seenMedia := map[string]string{}
	seenMount := map[string]string{}

	for i := range libs {
		l := libs[i]
		local := libLocalOrFallback(&l)
		mode := libSyncMode(&l)
		e := DeployComposeEntry{
			LibID:    l.ID,
			LibName:  l.Name,
			Kind:     libKind(&l),
			SyncMode: mode,
			Local:    local,
			MountRO:  true,
		}
		e.CtrMedia = pathJoinRoot(mediaRoot, local)
		e.HostMedia = fmt.Sprintf("/opt/115-station/media/%s", local)
		if mode == "dual" && strings.TrimSpace(l.MountRoot) != "" {
			e.CtrMount = pathJoinRoot(vicetkCtrMountRoot, local)
			e.HostMount = strings.TrimSuffix(l.MountRoot, "/") + "/" + local
		}

		if prev, dup := seenMedia[e.CtrMedia]; dup {
			notice = append(notice, fmt.Sprintf("「%s」与「%s」的容器媒体路径相同（%s）——检查本地目录是否互相包含", prev, l.Name, e.CtrMedia))
		} else {
			seenMedia[e.CtrMedia] = l.Name
		}
		if e.CtrMount != "" {
			if prev, dup := seenMount[e.CtrMount]; dup {
				notice = append(notice, fmt.Sprintf("「%s」与「%s」的挂载路径相同（%s）", prev, l.Name, e.CtrMount))
			} else {
				seenMount[e.CtrMount] = l.Name
			}
		}
		entries = append(entries, e)
	}
	return entries, notice
}

// RenderVicetkCompose 渲染完整 compose 文本（与 docker-compose.vicetk.example.yml 同构）
func RenderVicetkCompose(entries []DeployComposeEntry, mediaRoot string, notice []string) string {
	var b strings.Builder
	b.WriteString("# VICETK 部署 compose（由媒体库配置生成 " + time.Now().Format("2006-01-02 15:04") + "）\n")
	b.WriteString("# 使用：改好每行冒号左侧的宿主机路径后，保存为 docker-compose.vicetk.yml，docker compose up -d\n")
	b.WriteString("services:\n")
	b.WriteString("  vicetk:\n")
	b.WriteString("    image: 115-station-vicetk:latest   # 或 build: .\n")
	b.WriteString("    container_name: vicetk\n")
	b.WriteString("    restart: unless-stopped\n")
	b.WriteString("    stop_grace_period: 20s\n")
	b.WriteString("    ports:\n")
	b.WriteString("      - \"6060:6060\"   # 管理后台\n")
	b.WriteString("      - \"6086:6086\"   # 302 直链代理（含 /emby 反代）\n")
	b.WriteString("    volumes:\n")
	b.WriteString("      - ./config:/config\n")
	b.WriteString("      - ./data:/data\n")
	b.WriteString("      - ./logs:/logs\n")
	b.WriteString("      - ./media:" + mediaRoot + "   # 媒体根（strm 落盘 / 本地库）\n")
	if len(entries) > 0 {
		b.WriteString("      # ---- 按媒体库逐库映射（改冒号左侧宿主机路径）----\n")
		for _, e := range entries {
			kind := "strm"
			if e.Kind == "local" {
				kind = "本地媒体库"
			}
			b.WriteString(fmt.Sprintf("      - %s:%s   # [%s] %s\n", e.HostMedia, e.CtrMedia, kind, e.LibName))
			if e.SyncMode == "dual" && e.CtrMount != "" {
				ro := ""
				if e.MountRO {
					ro = ":ro"
				}
				b.WriteString(fmt.Sprintf("      - %s:%s%s   # [挂载库·探测源] %s（CD2/rclone 挂载，只读）\n",
					e.HostMount, e.CtrMount, ro, e.LibName))
			}
		}
	}
	b.WriteString("    environment:\n")
	b.WriteString("      - TZ=Asia/Shanghai\n")
	b.WriteString("      - MEDIA_ROOT=" + mediaRoot + "\n")
	b.WriteString("      - AUTH_USER=admin\n")
	b.WriteString("      - AUTH_PASSWORD=admin\n")
	if len(notice) > 0 {
		b.WriteString("    # ---- 生成时的检查提示 ----\n")
		for _, n := range notice {
			b.WriteString("    # ⚠ " + n + "\n")
		}
	}
	return b.String()
}
