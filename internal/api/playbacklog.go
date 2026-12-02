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

// playFileLabel 这个 pickcode 对应的片名：/d/ 地址里带的原名优先，其次台账、分享登记，
// 都没有就退回 pickcode（此时和第一段重复，但宁可重复也别少一段）。
func playFileLabel(db *gorm.DB, pc, hint string) string {
	if h := strings.Trim(hint, "/"); h != "" {
		if v, err := url.PathUnescape(h); err == nil && v != "" {
			return path.Base(v)
		}
	}
	if db != nil {
		if isSharePlayID(pc) {
			if _, fid, ok := parseSharePlayID(pc); ok {
				var f model.ShareFile
				if db.Select("name").Where("file_id = ?", fid).First(&f).Error == nil && f.Name != "" {
					return f.Name
				}
			}
			return pc
		}
		_, raw := decodePlayID(pc)
		var sf model.SyncedFile
		if db.Select("rel_path").Where("pick_code = ?", raw).First(&sf).Error == nil && sf.RelPath != "" {
			return strings.TrimSuffix(path.Base(sf.RelPath), ".strm")
		}
	}
	return pc
}

// playLogLine 拼「动作 - pickcode - 文件名 - 客户端 - IP」。
// extra 非空时接在最后（取链耗时、缓存命中之类）。
func playLogLine(db *gorm.DB, pc, hint, ip, ua, extra string) string {
	line := pc + " - " + playFileLabel(db, pc, hint) + " - " + playClientLabel(ip, ua) + " - " + hostOnly(ip)
	if extra != "" {
		line += "（" + extra + "）"
	}
	return line
}
