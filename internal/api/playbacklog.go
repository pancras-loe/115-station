package api

// 播放日志的「一行说清楚」格式（对齐 ETK web115 的播放日志）：
//
//	➜ 获取直连成功 - a7q3d13kay64chhoe - 超感神探(2014).S07E14.1080P.英语.中字.WEB-DL.H264-BlackTV.mkv - Emby的请求-Lavf/59.27.100 - 172.17.0.1
//
// 改之前只有「[播放] ✓ 返回 CDN 302（取链 12ms，172.17.0.1，UA="Lavf/59.27.100"）」：
// pickcode 是随机串，看不出是哪部片；UA 是原始串，看不出是 Emby 在探测还是人在看。
// 现在每条播放日志都按「动作 - pickcode - 文件名 - 客户端-UA - IP」五段写。

import (
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"gorm.io/gorm"
)

// playUA 认得出的播放客户端（按 UA 里出现的标识，越靠前越优先）。
// 顺序有讲究：Emby 客户端 UA 里也带 "Emby"，而 ffprobe 的 Lavf 会被当成 Emby 探测，
// 所以先认 Lavf/ffmpeg，再认具体播放器，最后才是泛化的 Emby/Jellyfin。
var playUALabels = []struct{ key, label string }{
	{"lavf/", "Emby的请求"},   // Emby/Jellyfin 调 ffprobe、ffmpeg 取流
	{"ffmpeg", "Emby的请求"},  // 同上（部分版本 UA 只有 ffmpeg）
	{"ffprobe", "Emby的请求"}, // 同上
	{"infuse", "Infuse"},
	{"vlc", "VLC"},
	{"nplayer", "nPlayer"},
	{"iina", "IINA"},
	{"kodi", "Kodi"},
	{"fileball", "Fileball"},
	{"vidhub", "VidHub"},
	{"senplayer", "SenPlayer"},
	{"hills", "Hills"},
	{"yamby", "Yamby"},
	{"emby", "Emby客户端"},
	{"jellyfin", "Jellyfin客户端"},
}

// playClientLabel 日志里的「谁在请求」：客户端名-UA。
// 来源 IP 是本站配置的 Emby 服务器时一律算「Emby的请求」（它自己来拉 STRM 时 UA 可能是空的）。
// UA 原样拼在后面（ETK 同款），超过 72 字符截断——浏览器 UA 一百多字符，打全了日志没法看。
func playClientLabel(ip, ua string) string {
	ip = hostOnly(ip)
	ua = strings.TrimSpace(ua)
	label := ""
	lower := strings.ToLower(ua)
	switch {
	case ua == "":
		label = "未知客户端"
		if proxyIsEmbyServer(ip) {
			label = "Emby的请求"
		}
	case proxyIsEmbyServer(ip):
		label = "Emby的请求"
	default:
		for _, k := range playUALabels {
			if strings.Contains(lower, k.key) {
				label = k.label
				break
			}
		}
		if label == "" {
			if strings.HasPrefix(lower, "mozilla/") {
				label = "浏览器"
			} else {
				// 认不出的客户端：UA 第一个产品段当名字（「某某播放器/1.2.3」）
				label = "其它客户端"
			}
		}
	}
	if ua == "" {
		return label
	}
	if len(ua) > 72 {
		ua = ua[:69] + "..."
	}
	return label + "-" + ua
}

// playForwardedIP 反代钩子里认客户端 IP：原请求已被 reverse proxy 转走，
// 只剩 X-Forwarded-For / X-Real-IP；都没有才退回 RemoteAddr（那是本机到 Emby 的连接）
func playForwardedIP(req *http.Request) string {
	if x := req.Header.Get("X-Forwarded-For"); x != "" {
		first, _, _ := strings.Cut(x, ",")
		return strings.TrimSpace(first)
	}
	if x := req.Header.Get("X-Real-IP"); x != "" {
		return strings.TrimSpace(x)
	}
	return req.RemoteAddr
}

// hostOnly 去掉「ip:端口」（反向代理内部请求的 RemoteAddr 带端口）
func hostOnly(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// playFileLabel 这个 pickcode 对应的片名：/d/ 地址里带的原名优先，其次台账、分享登记。
// 都查不到返回空 —— 调用方会省掉这一段，不让「pickcode - pickcode」占两格。
func playFileLabel(db *gorm.DB, pc, hint string) string {
	if h := strings.Trim(hint, "/"); h != "" {
		if v, err := url.PathUnescape(h); err == nil && v != "" {
			return path.Base(v)
		}
	}
	if db == nil {
		return ""
	}
	if isSharePlayID(pc) {
		if _, fid, ok := parseSharePlayID(pc); ok {
			var f model.ShareFile
			if db.Select("name").Where("file_id = ?", fid).First(&f).Error == nil && f.Name != "" {
				return f.Name
			}
		}
		return ""
	}
	// 直链里是 {账号}~{pickcode}.mkv 这种带扩展名的形态，台账存的是纯 pickcode，先归一化再查
	_, raw := decodePlayID(normalizePlaybackID(pc))
	if raw == "" {
		return ""
	}
	var sf model.SyncedFile
	if db.Select("rel_path").Where("pick_code = ?", raw).First(&sf).Error == nil && sf.RelPath != "" {
		return strings.TrimSuffix(path.Base(sf.RelPath), ".strm")
	}
	return ""
}

// playLogLine 拼「动作 - pickcode - 文件名 - 客户端 - IP」。
// extra 非空时接在最后（取链耗时、缓存命中之类）。
func playLogLine(db *gorm.DB, pc, hint, ip, ua, extra string) string {
	line := pc + " - "
	if name := playFileLabel(db, pc, hint); name != "" && name != pc {
		line += name + " - "
	}
	line += playClientLabel(ip, ua) + " - " + hostOnly(ip)
	if extra != "" {
		line += "（" + extra + "）"
	}
	return line
}

// playLogWindow 同一 pickcode + IP 的播放日志在这个窗口内只打第一行。
// 播放器起播要回来换好几次直链（ffprobe 探测、每次 Range 重连都是一次 302），
// 每行都写日志会刷屏；30 秒足够盖住一次起播的所有重连，seek 间隔大的仍各记一行
const playLogWindow = 30 * time.Second

var playLogSeen struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// playLogFirst 这个 pickcode 从这台机器来要直链，是不是窗口内第一次
func playLogFirst(pc, ip string) bool {
	now := time.Now()
	key := pc + "|" + hostOnly(ip)
	playLogSeen.mu.Lock()
	defer playLogSeen.mu.Unlock()
	if playLogSeen.m == nil {
		playLogSeen.m = map[string]time.Time{}
	}
	if t, ok := playLogSeen.m[key]; ok && now.Sub(t) < playLogWindow {
		return false
	}
	playLogSeen.m[key] = now
	if len(playLogSeen.m) > 4096 { // 定期清过期项，防无界增长
		for k, t := range playLogSeen.m {
			if now.Sub(t) > playLogWindow {
				delete(playLogSeen.m, k)
			}
		}
	}
	return true
}
