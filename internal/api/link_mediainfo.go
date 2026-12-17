package api

// ==================== Link 2.0：媒体信息出口（Go 侧，T02） ====================
//
// GET /api/emby/mediaInfo?path=<Emby 视角路径>&token=<setting.yaml emby-notify.token>
//
// 插件（Emby.Plugin.Link）每刷新一个条目就先问这里「这个条目的媒体信息从哪来」，
// 按返回的 mode 三选一（契约见 docs/link2-etk-parity-design.md §10.2）：
//
//	probe  → 拿着 probePath 让 Emby 自己的 IMediaProbeManager 读挂载真实文件后直写条目
//	cached → VICETK 之前探过，轨道直接给插件写回条目
//	none   → 什么都不做，交给 Emby 原生 PlaybackInfo（**绝不**自己起 ffprobe）
//
// ---------------------------- 三种路径口径（别写混） ----------------------------
//
// 设计文档 §5.0，这是整条链最容易错的地方，半年后回来看先读这一段：
//
//	① Emby 视角的 strm 路径   /mnt/share1/Strms/电影/x/x.strm
//	   来源：插件手里的 item.Path。**只有 .strm，没有真实视频文件**，
//	   原样送进 ffprobe 100% 失败（ResourceNotFoundException）。
//	   在本文件里叫做 embyPath，是函数的**输入**。
//
//	② VICETK 本地 strm 路径   /media/Strms/电影/x/x.strm
//	   来源：台账 model.SyncedFile.RelPath（媒体根下相对路径，形如 "Strms/电影/x/x.strm"）。
//	   换算：①→② 走 embyPathToLocal（path_mapping 反向映射）+ 剥媒体根 → embyPathToLedgerRel。
//	   在本文件里叫做 rel，是**中间态**，不对外出口。
//
//	③ 挂载真实文件            /mnt/cloudnas/115open/Strms/电影/x/x.mkv
//	   来源：CD2/rclone 把 115 网盘树只读挂到宿主机 /mnt/cloudnas，
//	         **Emby 容器与 VICETK 容器挂的是同一个宿主路径、同一个容器内路径**。
//	   换算：②→③ 走 mountFileForLedgerRel（先剥库目录前缀，再 MountFilePath 同名换扩展名）。
//	   在本文件里叫 probePath，是 probe 模式的**唯一出口**。
//
//	⚠️ ②③ 不是同一个东西，①③ 更不是。probePath 已经是 Emby 容器内可直接访问的
//	   绝对路径，插件拿到后原样用，**不许再换算一次**。
//
// 五条硬约束（破了就是 bug，见设计文档 §5.0 / H5）：
//  1. libSyncMode != "dual" 时永远不返回 probePath —— 单库用户行为零变化的地基
//  2. probePath 必须由 MountFilePath 算出，绝不回显请求里的 path
//  3. 挂载文件必须实际存在，不存在就降级 cached，再没有就 none
//  4. cached 必须过 TTL，过期宁可给 none（让 Emby 自己探），也不给旧数据
//  5. 快：这是每条目每次刷新都会打的热路径，目标 <5ms，重 IO 一律挪后台或加缓存

import (
 "path"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"115-station/internal/mediaprobe"
	"115-station/internal/model"
)

// 三种 mode。字符串常量而不是 iota：这几个值是对外契约的一部分
const (
	mediaInfoModeProbe  = "probe"
	mediaInfoModeCached = "cached"
	mediaInfoModeNone   = "none"
)

// mediaInfoCacheTTL 缓存轨道的有效期。
//
// 文件换了（洗版/重新编码）意味着 sha1 变了 → 缓存 key 跟着变，天然不命中；
// pickcode 那条线在 115 上换文件同样会换 pickcode。所以这里给宽松的 30 天：
//   - 短了会频繁退化成 none，每条都要 Emby 自己 strm 直链 ffprobe（3~5s/条，占 115 额度）
//   - 长了的代价只是客户端显示的码率/分辨率可能旧一轮，播放本身走 strm 302，不受影响
const mediaInfoCacheTTL = 30 * 24 * time.Hour

// mediaInfoMountTTL 挂载文件存在性判定的缓存。
//
// MountFilePath 内部要 os.Stat（必要时还列目录）——挂载是网络文件系统，
// 首次可能几十毫秒、挂载将断未断时可能更久。这个判断对同一个条目是幂等的，
// 而一次全库刷新会把同一批条目连问几十遍，所以按「库 + rel」缓存一会儿。
//
// 负结果只缓存这么短：CD2 刚挂上、文件刚下载完时我们要尽快能看到它
const mediaInfoMountTTL = 60 * time.Second

// —— 挂载存在性缓存 ——

var mediaInfoMountCache struct {
	sync.Mutex
	m map[string]mediaInfoMountEntry
    pending map[string]*mediaInfoMountFlight
}

type mediaInfoMountFlight struct{done chan struct{};path string}

type mediaInfoMountEntry struct {
	path string // 空 = 挂载内没有这个文件
	at   time.Time
}

// mediaInfoTarget 解析结果（resolveMediaInfoTarget 的详细版）。
// Err / Reason 只进日志与诊断，不进 HTTP 响应
type mediaInfoTarget struct {
	Mode        string
	ProbePath   string
	LibSyncMode string
	Probe       *model.MediaProbe
	Lib         *model.Library
	Rel         string
	Reason      string
	Err         error
}

// resolveMediaInfoTarget 把「Emby 视角的条目路径」解析成媒体信息来源。
//
// 返回：
//   - mode      probe / cached / none
//   - probePath 仅 mode=probe 时非空，**已是 Emby 容器内可直接访问的绝对路径**
//   - cached    仅 mode=cached 时非空（Info 字段是 mediaprobe.Info 的 JSON）
//   - lib       归属库（nil = 认不出归属；单库时非 nil，调用方可据此区分
//     「单库正常降级」和「路径压根不在本站」，日志措辞不一样）
//   - err       换算失败原因（路径不在媒体根映射内等）。注意：非 nil **不代表**出错要报 5xx，
//     正常降级一样返回 none —— 它只是给日志用的
func resolveMediaInfoTarget(embyPath string) (mode string, probePath string, cached *model.MediaProbe, lib *model.Library, err error) {
	t := resolveMediaInfoTargetDetail(embyPath)
	return t.Mode, t.ProbePath, t.Probe, t.Lib, t.Err
}

// resolveMediaInfoTargetDetail resolveMediaInfoTarget 的详细版：多带 Reason / Rel / LibSyncMode。
// 逻辑只有这一份，薄封装 resolveMediaInfoTarget 给不关心细节的调用方（dualProbeOne）
func resolveMediaInfoTargetDetail(embyPath string) mediaInfoTarget {
	t := mediaInfoTarget{Mode: mediaInfoModeNone}
	embyPath = strings.TrimSpace(embyPath)
	if embyPath == "" {
		t.Reason = "path 为空"
		t.Err = fmt.Errorf("缺少 path 参数（要 Emby 视角的条目路径，形如 /mnt/share1/Strms/电影/x/x.strm）")
		return t
	}

	// ①→②：Emby 路径 → 媒体根下的台账相对路径（path_mapping 反向换算）
	rel := embyPathToLedgerRel(embyPath)
	if rel == "" {
		t.Reason = "路径不在媒体根映射内"
		t.Err = fmt.Errorf("路径换算不出台账相对路径: %s（检查 设置→Emby→路径映射 是否覆盖了这个前缀）", embyPath)
		return t
	}
	t.Rel = rel

	// 归属库（不要求 dual —— 单库条目也要能走 cached）
	lib := libOfRel(rel)
	t.Lib = lib
	if lib != nil {
		t.LibSyncMode = libSyncMode(lib)
	}

    // 本地库按实际文件分流。实体文件由Emby在自身路径直接探测；STRM交给原生PlaybackInfo解析地址。
    if lib!=nil&&vicetkIsLocalLib(*lib){t.Reason="本地实体媒体：使用 Emby 原生文件探测";if strings.EqualFold(path.Ext(embyPath),".strm"){t.Reason="本地 STRM：由 Emby 解析播放地址后探测"};return t}
	// ③ 只有 dual 库才有挂载副本。约束 1：单库永远不返回 probePath
	if lib != nil && t.LibSyncMode == "dual" && strings.TrimSpace(lib.MountRoot) != "" {
		if p := mountFileForLedgerRelCached(lib, rel); p != "" {
			t.Mode, t.ProbePath = mediaInfoModeProbe, p
			return t
		}
		t.Reason = "dual 库但挂载内找不到对应文件（挂载断/文件被删/改名对不上）"
	} else if lib != nil {
		t.Reason = "单库（strm302），没有挂载副本"
	} else {
		t.Reason = "不属于任何已配置的媒体库"
	}

	// ② 缓存：VICETK 早就探过的轨道（任一库都可能命中，单库靠这条路兜）
	// 约束 4：过期的不要，宁可 none
	if row := cachedMediaProbeOfRel(rel); row != nil {
		t.Mode, t.Probe, t.Reason = mediaInfoModeCached, row, ""
	}
	return t
}

// libOfRel 相对路径归属的库（Local 空时走 vicetkLocalNameOfLib 兜底名匹配）。
// 与库同步模式无关 —— 调用方自己看 libSyncMode
func libOfRel(rel string) *model.Library {
	libs := loadLibraries()
	rel = normLibLocal(rel)
	if rel == "" {
		return nil
	}
	for i := range libs {
		l := &libs[i]
		local := normLibLocal(l.Local)
		if local == "" {
			local = vicetkLocalNameOfLib(*l)
		}
		if local == "" {
			continue
		}
		if rel == local || strings.HasPrefix(rel, local+"/") {
			return l
		}
	}
	return nil
}

// mountFileForLedgerRel 台账相对路径 → 挂载内真实文件（③）。空串 = 挂载内没有。
//
// 两个调用方必须共用这一份：mediaInfo 出口（probePath）与挂载直探队列（dualProbeOne）。
// 各写一遍必然漂移，而漂移的表现是「插件按 probe 探失败」或「探的还是 strm」，
// 排查起来非常费劲。
//
// rel 含库目录前缀（Strms/…，媒体根下口径），而 MountRoot 本身已含库层
// （/mnt/cloudnas/115open/Strms）—— 先剥前缀再拼，否则路径重复
func mountFileForLedgerRel(lib *model.Library, rel string) string {
	if lib == nil {
		return ""
	}
	libPrefix := strings.Trim(normLibLocal(lib.Local), "/")
	if libPrefix == "" {
		libPrefix = vicetkLocalNameOfLib(*lib)
	}
	mountRel := rel
	if libPrefix != "" && (mountRel == libPrefix || strings.HasPrefix(mountRel, libPrefix+"/")) {
		mountRel = strings.TrimPrefix(strings.TrimPrefix(mountRel, libPrefix), "/")
	}
	return MountFilePath(lib, mountRel)
}

// mountFileForLedgerRelCached mountFileForLedgerRel 的带缓存版本（热路径用）。
// 缓存键带上库 ID：同一个 rel 在不同库下 MountRoot 不同，不能混
func mountFileForLedgerRelCached(lib *model.Library, rel string) string {
	if lib == nil || rel == "" {
		return ""
	}
	key := fmt.Sprintf("%d|%s|%s|%s|%s",lib.ID,lib.MountRoot,lib.Local,lib.Path,rel)
	now := time.Now()

	mediaInfoMountCache.Lock()
	if e, ok := mediaInfoMountCache.m[key]; ok && now.Sub(e.at) < mediaInfoMountTTL {
		mediaInfoMountCache.Unlock()
		return e.path
	}
    if f:=mediaInfoMountCache.pending[key];f!=nil{mediaInfoMountCache.Unlock();<-f.done;return f.path}
    if mediaInfoMountCache.pending==nil{mediaInfoMountCache.pending=map[string]*mediaInfoMountFlight{}}
    flight:=&mediaInfoMountFlight{done:make(chan struct{})};mediaInfoMountCache.pending[key]=flight
	mediaInfoMountCache.Unlock()
    defer func(){mediaInfoMountCache.Lock();delete(mediaInfoMountCache.pending,key);close(flight.done);mediaInfoMountCache.Unlock()}()
	// 同路径的冷缓存并发请求只执行一次挂载检查；不同文件仍可并行。
	p := mountFileForLedgerRel(lib, rel)
    flight.path=p

	mediaInfoMountCache.Lock()
	if mediaInfoMountCache.m == nil {
		mediaInfoMountCache.m = map[string]mediaInfoMountEntry{}
	}
	mediaInfoMountCache.m[key] = mediaInfoMountEntry{path: p, at: time.Now()}
	// 条目可能很多（一次全库刷新上万条），顺手清掉过期的，避免无界增长
	if len(mediaInfoMountCache.m) > 4096 {
		for k, e := range mediaInfoMountCache.m {
			if now.Sub(e.at) >= mediaInfoMountTTL {
				delete(mediaInfoMountCache.m, k)
			}
		}
	}
	mediaInfoMountCache.Unlock()
	return p
}

// cachedMediaProbeOfRel 台账 rel → 已探到的轨道缓存（未过期才返回）。
//
// key 口径与整理侧完全一致（probeKey）：有 sha1 用 sha1，否则 "pc:"+pickcode。
// 不重写一份 key 规则 —— 写重了这里永远查不到缓存，功能会「看起来正常但不生效」
func cachedMediaProbeOfRel(rel string) *model.MediaProbe {
	db := model.DB
	if db == nil || rel == "" {
		return nil
	}
	var sf model.SyncedFile
	if err := db.Select("rel_path", "pick_code", "sha1").
		Where("rel_path = ?", rel).Order("id").Limit(1).Find(&sf).Error; err != nil || sf.RelPath == "" {
		return nil
	}
	key := probeKey(remoteFile{PickCode: sf.PickCode, Sha1: sf.Sha1})
	if key == "" || key == "pc:" {
		return nil // pickcode 与 sha1 都没有，组不出 key
	}
	var row model.MediaProbe
	if err := db.Where(&model.MediaProbe{Key: key}).Limit(1).Find(&row).Error; err != nil || row.Key == "" {
		return nil
	}
	if row.Info == "" {
		return nil // 只记了「读失败」：不算命中，否则会把失败当成功回给插件
	}
	if mediaInfoCacheTTL > 0 && time.Since(row.ProbedAt) > mediaInfoCacheTTL {
		// 过期的不是「错的数据」，只是不再可信：给 none 让 Emby 自己探
		return nil
	}
	return &row
}

// ==================== HTTP 出口 ====================

// mediaInfoStream 一条轨道。
//
// 字段名与插件侧 DTO（MediaStreamInfo）逐字对齐，大小写不敏感但拼写必须一致；
// 插件按这些字段填 Emby 的 MediaStreamInfo，缺字段不会崩、但客户端轨道细节会缺
type mediaInfoStream struct {
	Index        int    `json:"index"`
	Type         string `json:"type"` // Video / Audio / Subtitle / EmbeddedImage / Data（Emby 英文枚举名）
	Codec        string `json:"codec"`
	Language     string `json:"language"`
	Title        string `json:"title"`
	DisplayTitle string `json:"displayTitle"`
	IsDefault    bool   `json:"isDefault"`
	IsForced     bool   `json:"isForced"`
	IsExternal   bool   `json:"isExternal"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	BitRate      int    `json:"bitRate"`
	// Channels 契约 12 项之外多给的一个：音频声道数。插件不消费也无害，
	// 将来想显示「5.1 / 7.1」直接取，不必再改这个接口
	Channels int `json:"channels,omitempty"`
}

// mediaInfoChapter 章节。T02 不消费，按 P8（章节注入）的形状先占位
type mediaInfoChapter struct {
	ChapterIndex       int    `json:"chapterIndex"`
	StartPositionTicks int64  `json:"startPositionTicks"`
	Name               string `json:"name"`
}

// mediaInfoResp 三种形态共用一个结构，靠 omitempty 把无关字段省掉，
// 免得插件侧遇到 null 数组
type mediaInfoResp struct {
	Mode         string             `json:"mode"`
	ProbePath    string             `json:"probePath,omitempty"`
	LibSyncMode  string             `json:"libSyncMode,omitempty"`
	MediaStreams []mediaInfoStream  `json:"mediaStreams,omitempty"`
	RunTimeTicks int64              `json:"runTimeTicks,omitempty"`
	TotalBitrate int                `json:"totalBitrate,omitempty"`
	Chapters     []mediaInfoChapter `json:"chapters,omitempty"`
}

// EmbyMediaInfo GET /api/emby/mediaInfo?path=&token=
//
// 鉴权与 webhook 同一份判断（embyNotifyTokenProblem），token 取 setting.yaml
// emby-notify 段（插件配置里的 VicetkToken 就是它）。**不是** Emby 的 api_key：
// 5257 是 link-service、6060 是 VICETK，两套服务两套令牌，混用必然 401
func (h *Handler) EmbyMediaInfo(c *gin.Context) {
	start := time.Now()
	if why, configured := h.embyNotifyTokenProblem(c); why != "" {
		mediaInfoRejectLog(why, configured)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "token 无效"})
		return
	}
	embyPath := strings.TrimSpace(c.Query("path"))
	if embyPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 path 参数"})
		return
	}

	t := resolveMediaInfoTargetDetail(embyPath)
	resp := mediaInfoResp{Mode: t.Mode, ProbePath: t.ProbePath, LibSyncMode: t.LibSyncMode}

	if t.Mode == mediaInfoModeCached {
		info := mediaInfoInfoOf(t.Probe)
		resp.MediaStreams = mediaInfoStreamsOf(info)
		if len(resp.MediaStreams) == 0 {
			// 缓存行在、但 Info 解析不出任何轨道（老版本写坏/只认出容器）：
			// 降级成 none，别拿一份空轨道去覆盖 Emby 自己探到的
			resp, t.Mode, t.Reason = mediaInfoResp{Mode: mediaInfoModeNone, LibSyncMode: t.LibSyncMode}, mediaInfoModeNone, "缓存里没有可用轨道"
		}
	}

	elapsed := time.Since(start)
	recordMediaInfoCall(t.Mode, t.LibSyncMode, embyPath, elapsed)
	mediaInfoLogCall(t, embyPath, resp, elapsed)
	c.JSON(http.StatusOK, resp)
}

// EmbyMediaInfoStats GET /api/emby/mediaInfo/stats?token=
//
// 只读诊断：最近 mediaInfoDiagKeep 次调用的 mode 分布 + 耗时分位。
// 「为什么某部片没媒体信息」光翻日志要很久（日志按时间滚），这里直接看比例。
// 数据只在内存，进程重启清零
func (h *Handler) EmbyMediaInfoStats(c *gin.Context) {
	if why, configured := h.embyNotifyTokenProblem(c); why != "" {
		mediaInfoRejectLog(why, configured)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "token 无效"})
		return
	}
	total, recent, p50, p99 := mediaInfoDiagSnapshot()
	c.JSON(http.StatusOK, gin.H{
		"total":     total, // 累计：{"probe":N,"cached":N,"none":N}
		"recent":    recent,
		"window":    mediaInfoDiagKeep,
		"p50Ms":     p50,
		"p99Ms":     p99,
		"cacheMiss": "none 里包含「单库正常降级」与「dual 库挂载缺文件」，看 recent 的 reason 字段",
	})
}

// mediaInfoInfoOf 缓存行 → mediaprobe.Info（解析失败当没有）
func mediaInfoInfoOf(row *model.MediaProbe) *mediaprobe.Info {
	if row == nil || row.Info == "" {
		return nil
	}
	var info mediaprobe.Info
	if json.Unmarshal([]byte(row.Info), &info) != nil {
		return nil
	}
	return &info
}

// mediaInfoStreamsOf mediaprobe.Info → Emby 口径的轨道数组。
//
// index 从 0 连续（契约要求）。video 在前、音轨按容器里的顺序，
// 与 ffprobe 给 Emby 的顺序基本一致，用户看到的轨道序号不会跳
func mediaInfoStreamsOf(info *mediaprobe.Info) []mediaInfoStream {
	if info == nil {
		return nil
	}
	out := make([]mediaInfoStream, 0, 1+len(info.Audios))
	if v := info.Video; v != nil && v.Codec != "" {
		out = append(out, mediaInfoStream{
			Type:         "Video",
			Codec:        mediaInfoCodecName(v.Codec),
			DisplayTitle: mediaInfoVideoTitle(v),
			Width:        v.Width,
			Height:       v.Height,
		})
	}
	for _, a := range info.Audios {
		if a.Codec == "" {
			continue
		}
		out = append(out, mediaInfoStream{
			Type:         "Audio",
			Codec:        mediaInfoCodecName(a.Codec),
			Language:     strings.TrimSpace(a.Lang),
			Title:        strings.TrimSpace(a.Name),
			DisplayTitle: mediaInfoAudioTitle(a),
			IsDefault:    a.Default,
			Channels:     a.Channels,
		})
	}
	for i := range out {
		out[i].Index = i
	}
	return out
}

// mediaInfoCodecName 容器里读到的编码 → Emby/ffprobe 的叫法。
//
// mediaprobe 内部为了认 Atmos / DTS-HD MA 把 dts 家族拆成了 dtshd / dtshd_ma / dtsx；
// ffprobe 一律叫 dts（差别在 profile 上）。这里合回去，免得客户端显示一个
// Emby 不认识的编码名
func mediaInfoCodecName(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "":
		return ""
	case "dtshd", "dtshd_ma", "dtsx":
		return "dts"
	case "mpeg2":
		return "mpeg2video"
	}
	return strings.ToLower(strings.TrimSpace(codec))
}

// mediaInfoVideoTitle 「2160p HEVC」形态（Emby 自己的 DisplayTitle 就是这个写法）
func mediaInfoVideoTitle(v *mediaprobe.Video) string {
	if v == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if pix := probePix(v.Width, v.Height); pix != "" {
		parts = append(parts, pix)
	}
	if c := mediaInfoCodecName(v.Codec); c != "" {
		parts = append(parts, strings.ToUpper(c))
	}
	return strings.Join(parts, " ")
}

// mediaInfoAudioTitle 「Eng - DTS - 5.1」形态；缺项自动省掉分隔符
func mediaInfoAudioTitle(a mediaprobe.Audio) string {
	parts := make([]string, 0, 3)
	if l := mediaInfoLangLabel(a.Lang); l != "" {
		parts = append(parts, l)
	}
	if c := mediaInfoCodecName(a.Codec); c != "" {
		parts = append(parts, strings.ToUpper(c))
	}
	if l := mediaInfoChannelLayout(a.Channels); l != "" {
		parts = append(parts, l)
	}
	return strings.Join(parts, " - ")
}

// mediaInfoLangLabel eng → Eng（Emby 的 DisplayTitle 用首字母大写，Language 字段保持小写）
func mediaInfoLangLabel(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	switch lang {
	case "", "und":
		return ""
	}
	return strings.ToUpper(lang[:1]) + lang[1:]
}

// mediaInfoChannelLayout 声道数 → 布局名
func mediaInfoChannelLayout(ch int) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 3:
		return "2.1"
	case 5:
		return "5.0"
	case 6:
		return "5.1"
	case 7:
		return "6.1"
	case 8:
		return "7.1"
	}
	return ""
}

// mediaInfoLogCall 打一行日志。热路径：probe / cached 只在详细模式打，
// none 默认一行不打（一条全库刷新会刷出上万行「没有」，把真正的入库日志淹掉）
func mediaInfoLogCall(t mediaInfoTarget, embyPath string, resp mediaInfoResp, d time.Duration) {
	switch t.Mode {
	case mediaInfoModeProbe:
		logTrace("[媒体信息] ✔ probe %s → %s（%s，%.1fms）",
			path2Base(embyPath), mountPathShort(t.ProbePath), t.LibSyncMode, float64(d.Microseconds())/1000)
	case mediaInfoModeCached:
		vlog("[媒体信息] ✔ cached %s → %d 条轨道（%s，%.1fms）",
			path2Base(embyPath), len(resp.MediaStreams), t.LibSyncMode, float64(d.Microseconds())/1000)
	default:
		logTrace("[媒体信息] ○ none %s：%s", path2Base(embyPath), firstNonEmpty(t.Reason, "无缓存"))
	}
	// 慢调用要能看见：目标 <5ms，超过 200ms 多半是挂载在拖，与「快」这条硬约束直接相关
	if d > 200*time.Millisecond {
        source:=map[string]string{mediaInfoModeProbe:"已找到挂载视频，将交给 Emby 提取媒体信息",mediaInfoModeCached:"已读取媒体信息缓存",mediaInfoModeNone:"交给 Emby 原生探测"}[t.Mode]
        log.Printf("[媒体信息·来源解析] 响应较慢（%dms）\n  - 文件：%s\n  - 结果：%s\n  - 说明：耗时为本次来源解析请求总耗时，不代表媒体信息提取完成或失败；%s",
            d.Milliseconds(),path2Base(embyPath),source,firstNonEmpty(t.Reason,"具体耗时来源待诊断"))
	}
}

// mediaInfoRejectLog 拒收日志节流（与 webhook 同样的理由：token 错了不该能刷满日志页）
func mediaInfoRejectLog(why string, configured bool) {
	kind := "mediainfo-token"
	if !configured {
		kind = "mediainfo-notoken"
	}
	webhookRejectLog(kind, "[媒体信息] ✗ 拒绝请求：%s", why)
}

// ==================== 可观测：最近 N 次调用的 mode 分布 ====================

const mediaInfoDiagKeep = 50

// mediaInfoCall 一次调用的留痕
type mediaInfoCall struct {
	At          time.Time `json:"at"`
	Mode        string    `json:"mode"`
	LibSyncMode string    `json:"libSyncMode"`
	Path        string    `json:"path"` // 只留基名 + 截断，避免诊断接口泄露整棵树的结构
	Ms          float64   `json:"ms"`
	Reason      string    `json:"reason,omitempty"`
}

var mediaInfoDiag struct {
	sync.Mutex
	ring  [mediaInfoDiagKeep]mediaInfoCall
	n     int // 已填几个（最多 mediaInfoDiagKeep）
	next  int // 下一个写入位置
	total map[string]int
}

// recordMediaInfoCall 记一次调用（环形缓冲 + 累计计数）
func recordMediaInfoCall(mode, libSyncMode, embyPath string, d time.Duration) {
	e := mediaInfoCall{
		At:          time.Now(),
		Mode:        mode,
		LibSyncMode: libSyncMode,
		Path:        truncateStr(path2Base(embyPath), 120),
		Ms:          float64(d.Microseconds()) / 1000,
	}
	mediaInfoDiag.Lock()
	if mediaInfoDiag.total == nil {
		mediaInfoDiag.total = map[string]int{}
	}
	mediaInfoDiag.total[mode]++
	mediaInfoDiag.ring[mediaInfoDiag.next] = e
	mediaInfoDiag.next = (mediaInfoDiag.next + 1) % mediaInfoDiagKeep
	if mediaInfoDiag.n < mediaInfoDiagKeep {
		mediaInfoDiag.n++
	}
	mediaInfoDiag.Unlock()
}

// mediaInfoDiagSnapshot 取一份快照：累计计数 + 最近若干次（按时间正序）+ 耗时 P50/P99
func mediaInfoDiagSnapshot() (total map[string]int, recent []mediaInfoCall, p50, p99 float64) {
	mediaInfoDiag.Lock()
	total = make(map[string]int, len(mediaInfoDiag.total))
	for k, v := range mediaInfoDiag.total {
		total[k] = v
	}
	n := mediaInfoDiag.n
	recent = make([]mediaInfoCall, 0, n)
	for i := 0; i < n; i++ {
		// 从最老的一个开始读：next 指向下一个写入位，往前推 n 个就是最老
		idx := (mediaInfoDiag.next - n + i + mediaInfoDiagKeep) % mediaInfoDiagKeep
		recent = append(recent, mediaInfoDiag.ring[idx])
	}
	mediaInfoDiag.Unlock()

	if len(recent) == 0 {
		return total, recent, 0, 0
	}
	ms := make([]float64, 0, len(recent))
	for _, r := range recent {
		ms = append(ms, r.Ms)
	}
	sort.Float64s(ms)
	return total, recent, mediaInfoPercentile(ms, 0.50), mediaInfoPercentile(ms, 0.99)
}

// mediaInfoPercentile 已排序数组的 p 分位（nearest-rank，样本少时不插值）
func mediaInfoPercentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(p*float64(len(sorted))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}
