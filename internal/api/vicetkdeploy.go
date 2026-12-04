package api

// ==================== 部署 compose 生成（2026-12-05，VICETK：多路径映射） ====================
//
// 用户诉求：VICETK 部署的 compose.yaml 要按媒体库配置生成挂载映射——
// 每个库按类型各成一段：
//   strm 库（Kind=strm）：宿主机媒体根下的库目录 ↔ 容器 /media/<Local>（strm 落盘）
//   本地媒体库（Kind=local）：宿主机真实媒体目录 ↔ 容器 /media/<Local>（direct 读）
//   挂载库（SyncMode=dual）：宿主机挂载根 ↔ 容器 /mnt/cloudnas/<Local>（探测用，只读）
//
// 生成的是「 volumes 挂载段 + 环境变量提示」的完整 compose 文本，前端展示/下载；
// 不直接写宿主机文件（部署动作永远由用户手动执行，避免容器改自己宿主机 compose 的风险）。
//
// 宿主机侧路径怎么来：容器内媒体根（/media）是 compose 挂的，宿主机一侧用户自己填
// （VICETK 不猜宿主机路径——同一份 compose 在 NAS/VPS 上宿主机路径各不同）。
// 生成规则：以「容器内约定路径」为基准输出相对注释，用户只改冒号左侧的宿主机前缀。

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"115-station/internal/model"
)

// DeployComposeEntry 一个库的挂载映射行
type DeployComposeEntry struct {
	LibID      uint   `json:"lib_id"`
	LibName    string `json:"lib_name"`
	Kind       string `json:"kind"`        // strm | local
	SyncMode   string `json:"sync_mode"`   // strm302 | dual
	Local      string `json:"local"`       // 库在媒体根下的相对路径
	HostMedia  string `json:"host_media"`  // 建议的宿主机 strm/本地路径（占位，用户改）
	HostMount  string `json:"host_mount"`  // dual：建议的宿主机挂载路径（占位）
	CtrMedia   string `json:"ctr_media"`   // 容器内 strm/本地路径（约定 /media/<Local>）
	CtrMount   string `json:"ctr_mount"`   // dual：容器内挂载路径（约定 /mnt/cloudnas/<Local>）
	MountRO    bool   `json:"mount_ro"`    // dual 挂载恒只读
}

// DeployComposeResult GET /media-libs/deploy-compose 的返回
type DeployComposeResult struct {
	GeneratedAt string                `json:"generated_at"`
	MediaRoot   string                `json:"media_root"`  // 容器内媒体根（MEDIA_ROOT，默认 /media）
	MountRoot   string                `json:"mount_root"`  // 容器内挂载根（约定 /mnt/cloudnas）
	Entries     []DeployComposeEntry  `json:"entries"`
	ComposeYAML string                `json:"compose_yaml"` // 完整可用的 compose 文本（挂载段按库展开）
	Notice      []string              `json:"notice"`
}

// VicetkDeployCompose GET /media-libs/deploy-compose
// 按当前媒体库配置生成 docker-compose.vicetk.yml（多 strm/本地/挂载路径映射）
func (h *Handler) VicetkDeployCompose(c *gin.Context) {
	var libs []model.Library
	if err := h.DB.Order("sort ASC, id ASC").Find(&libs).Error; err != nil {
		c.JSON(500, gin.H{"error": "读媒体库失败: " + err.Error()})
		return
	}

	const ctrMountRoot = "/mnt/cloudnas" // 容器内挂载根（探测用，与 Link 插件/Emby 侧约定一致）
	mediaRoot := mediaRoot()

	entries := make([]DeployComposeEntry, 0, len(libs))
	var notice []string
	seenMedia := map[string]string{}  // 容器内媒体路径 → 库名（查重）
	seenMount := map[string]string{}  // 容器内挂载路径 → 库名（查重）

	for i := range libs {
		l := libs[i]
		// 存量库 Local 可能为空（老配置迁移：空 = 跟随网盘目录名）——
		// 从网盘绝对路径取最后一段当本地目录名
		local := l.Local
		if strings.TrimSpace(local) == "" {
			seg := strings.Trim(strings.ReplaceAll(filepath.ToSlash(l.Path), "\\", "/"), "/")
			if seg != "" {
				local = seg[strings.LastIndex(seg, "/")+1:]
			}
			if strings.TrimSpace(local) == "" {
				local = l.Name
			}
		}
		e := DeployComposeEntry{
			LibID:    l.ID,
			LibName:  l.Name,
			Kind:     libKind(&l),
			SyncMode: libSyncMode(&l),
			Local:    local,
			MountRO:  true,
		}
		// 容器内路径（约定）
		e.CtrMedia = pathJoinRoot(mediaRoot, local)
		if e.SyncMode == "dual" && l.MountRoot != "" {
			e.CtrMount = pathJoinRoot(ctrMountRoot, local)
		}
		// 宿主机建议值：占位（用户按自己的宿主机目录改左侧）
		e.HostMedia = fmt.Sprintf("/opt/115-station/media/%s", l.Local)
		if e.SyncMode == "dual" && l.MountRoot != "" {
			// 挂载库：宿主机挂载根直接引用用户配置的 MountRoot（它本身就是宿主机路径——
			// VICETK 与 Emby 同宿主机时 /mnt/cloudnas 即宿主机路径）。库子目录拼在挂载根下
			e.HostMount = strings.TrimSuffix(l.MountRoot, "/") + "/" + local
		}

		// 查重：两个库映射到同一容器路径会互相覆盖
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

	sort.Slice(entries, func(a, b int) bool { return entries[a].LibID < entries[b].LibID })

	yaml := renderCompose(entries, mediaRoot, ctrMountRoot, notice)
	c.JSON(200, DeployComposeResult{
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05"),
		MediaRoot:   mediaRoot,
		MountRoot:   ctrMountRoot,
		Entries:     entries,
		ComposeYAML: yaml,
		Notice:      notice,
	})
}

// libKind 库类型（空按 strm 老数据兼容）
func libKind(l *model.Library) string {
	if l == nil || l.Kind == "" {
		return "strm"
	}
	return l.Kind
}

// pathJoinRoot 根 + 相对路径（正斜杠规范）
func pathJoinRoot(root, rel string) string {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
	if rel == "" {
		return root
	}
	return root + "/" + rel
}

// renderCompose 渲染完整 compose 文本。
// 结构对齐现有 docker-compose.vicetk.yml（services.vicetk），挂载段按库展开：
//   strm/本地库：宿主机<占位> ↔ /media/<Local>
//   dual 库：宿主机 MountRoot ↔ /mnt/cloudnas/<Local>（ro）——VICETK 探测读它
func renderCompose(entries []DeployComposeEntry, mediaRoot, ctrMountRoot string, notice []string) string {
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
	// 媒体根：基础挂载（库里 Local 是它下面的相对路径）
	b.WriteString("      - ./media:" + mediaRoot + "   # 媒体根（strm 落盘 / 本地库）\n")
	// 每库一行显式映射（与媒体根共存不冲突：显式行优先，方便用户把某库指去别处）
	if len(entries) > 0 {
		b.WriteString("      # ---- 按媒体库逐库映射（改冒号左侧宿主机路径）----\n")
		for _, e := range entries {
			kind := "strm"
			if e.Kind == "local" {
				kind = "本地媒体库"
			}
			b.WriteString(fmt.Sprintf("      - %s:%s   # [%s] %s\n",
				e.HostMedia, e.CtrMedia, kind, e.LibName))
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
