package api

// ==================== 入库通知「已发送」路径台账 ====================
//
// Emby 每次重启后扫库会对「最近添加」整批重推 library.new（2026-12-06 真机：
// 凌晨反复重启期间，同一批片被推了三波，间隔远超 10 分钟的 mergeKey 窗口，
// 每波都发了 TG 卡）。现有去重全是短窗口回声抑制：
//   - mediaNotifSentWindow = 10 分钟（medianotify.go，按合并键，管防抖与键漂移）
//   - embySelfRenameTTL    = 15 分钟（embyrefresh.go，自产改名/元数据回声）
// 窗口一过全部穿透。
//
// 这里的台账按**本地文件路径**长期记录「这张卡已经发过了」：路径稳定唯一，
// 不会像合并键那样漂移（年份缺失时键会变）。真正的新增（新片、新集）有新路径，
// 自然放行。TTL 7 天：足够盖过任何一次重启风暴，又不会无限膨胀。
//
// 持久化到 setting（key media-notif-sent-paths），落盘模式照抄 webhookSeen
// （embywebhookseen.go）：周期写 + 紧急立即写。规模：全库 ~2400 条目 × ~120B
// ≈ 300KB，可接受。

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	// mediaNotifSentPathsKey setting 键
	mediaNotifSentPathsKey = "media-notif-sent-paths"
	// mediaNotifSentPathTTL 台账条目的有效期（7 天）
	mediaNotifSentPathTTL = 7 * 24 * time.Hour
	// mediaNotifSentPathMax 上限（防异常膨胀；超过裁最旧的）
	mediaNotifSentPathMax = 8000
)

// sentPathRecord setting 里的一行：路径 → 最近一次发送（unix 秒）
type sentPathRecord struct {
	Path string `json:"p"`
	At   int64  `json:"t"`
}

var sentPaths struct {
	sync.Mutex
	m       map[string]int64 // path → unix 秒
	loaded  bool
	savedAt time.Time
}

const sentPathsSaveEvery = 10 * time.Minute

// loadSentPathsLocked 读 setting（必须持锁调用）。格式 {"items":[{"p":..,"t":..}]}
func loadSentPathsLocked() {
	if sentPaths.loaded {
		return
	}
	sentPaths.loaded = true
	if raw := settingValueCompat(mediaNotifSentPathsKey); raw != "" {
		var v struct {
			Items []sentPathRecord `json:"items"`
		}
		if json.Unmarshal([]byte(raw), &v) == nil {
			m := make(map[string]int64, len(v.Items))
			cutoff := time.Now().Add(-mediaNotifSentPathTTL).Unix()
			for _, r := range v.Items {
				if r.At > cutoff { // 加载时裁剪过期
					m[r.Path] = r.At
				}
			}
			sentPaths.m = m
		}
	}
	if sentPaths.m == nil {
		sentPaths.m = map[string]int64{}
	}
}

// saveSentPathsLocked 落盘（必须持锁调用）。urgent=false 时距上次保存不足
// saveEvery 就只标记不写 —— 一波 50 条入库会连续 mark 几十次，逐次写盘没意义。
// 服务器异常退出丢的最多是 10 分钟内的标记，代价是这几条再收一次卡（可接受）
func saveSentPathsLocked(now time.Time) {
	if now.Sub(sentPaths.savedAt) < sentPathsSaveEvery {
		return
	}
	pruneSentPathsLocked(now)
	v := struct {
		Items []sentPathRecord `json:"items"`
	}{Items: make([]sentPathRecord, 0, len(sentPaths.m))}
	for p, at := range sentPaths.m {
		v.Items = append(v.Items, sentPathRecord{Path: p, At: at})
	}
	if b, err := json.Marshal(v); err == nil {
		if notifyConfigSource != nil {
			if notifyConfigSource.SaveSetting(mediaNotifSentPathsKey, string(b)) == nil {
				sentPaths.savedAt = now
			}
		}
		// notifyConfigSource 为 nil（极早期/测试）时没有可靠的写入通道，跳过：
		// 下次启动 setting 里没有台账，最坏情况是重发一遍卡片
	}
}

// markSentPaths 一批路径记入台账（卡片真正发出后调用，见 FlushMediaNotif）。
// **不能在收事件时记**：15 秒防抖窗口内同一部片会来几十条事件，第一张卡还没发出
// 就记了的话，后面合并集号的事件会被台账误拦
func markSentPaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	now := time.Now()
	sentPaths.Lock()
	defer sentPaths.Unlock()
	loadSentPathsLocked()
	for _, p := range normalizeSentPath(paths...) {
		if p != "" {
			sentPaths.m[p] = now.Unix()
		}
	}
	// 超上限时整体重算一遍最旧的裁掉（罕见路径，简单实现）
	if len(sentPaths.m) > mediaNotifSentPathMax {
		type kv struct {
			k string
			t int64
		}
		all := make([]kv, 0, len(sentPaths.m))
		for k, t := range sentPaths.m {
			all = append(all, kv{k, t})
		}
		// 按 t 升序裁掉最旧的
		for i := 0; i < len(all); i++ {
			for j := i + 1; j < len(all); j++ {
				if all[j].t < all[i].t {
					all[i], all[j] = all[j], all[i]
				}
			}
		}
		for _, x := range all[:len(all)-mediaNotifSentPathMax] {
			delete(sentPaths.m, x.k)
		}
	}
	saveSentPathsLocked(now)
}

// embySentPathEcho 这条入库事件的路径是否发过卡（7 天内）。
//
// 命中语义按「目录」匹配：卡片记的可能是影片目录，Emby 重推的可能是里面的
// .strm（与 embyMetaEcho 同样的双向问题）。但只做单向——事件路径 == 台账路径
// 或落在台账路径之下；反过来（事件路径比台账浅）不算，那会覆盖同一目录下的
// 其他片，真来了新片会被误吞
func embySentPathEcho(localPath string) bool {
	return sentPathEcho(localPath, false)
}

func sentPathEcho(localPath string, exact bool) bool {
	key := normalizeSentPath(localPath)
	if len(key) == 0 || key[0] == "" {
		return false
	}
	sentPaths.Lock()
	defer sentPaths.Unlock()
	loadSentPathsLocked()
	pruneSentPathsLocked(time.Now())
	for p := range sentPaths.m {
		if key[0] == p || (!exact && strings.HasPrefix(key[0], p+"/")) {
			return true
		}
	}
	return false
}

func seriesPreviouslyNotified(root string) bool {
	keys := normalizeSentPath(root)
	if len(keys) == 0 {
		return false
	}
	sentPaths.Lock()
	defer sentPaths.Unlock()
	loadSentPathsLocked()
	pruneSentPathsLocked(time.Now())
	for p := range sentPaths.m {
		if p == keys[0] || strings.HasPrefix(p, keys[0]+"/") {
			return true
		}
	}
	return false
}

// forgetSentPaths permits a genuine removal followed by re-ingestion at the same path.
func forgetSentPaths(localPath string) {
	keys := normalizeSentPath(localPath)
	if len(keys) == 0 {
		return
	}
	sentPaths.Lock()
	defer sentPaths.Unlock()
	loadSentPathsLocked()
	for p := range sentPaths.m {
		if p == keys[0] || strings.HasPrefix(p, keys[0]+"/") || strings.HasPrefix(keys[0], p+"/") {
			delete(sentPaths.m, p)
		}
	}
	sentPaths.savedAt = time.Time{}
	saveSentPathsLocked(time.Now())
}

// pruneSentPathsLocked 过期裁剪（必须持锁调用）
func pruneSentPathsLocked(now time.Time) {
	cutoff := now.Add(-mediaNotifSentPathTTL).Unix()
	for p, at := range sentPaths.m {
		if at < cutoff {
			delete(sentPaths.m, p)
		}
	}
}

// normalizeSentPath 路径归一：反斜杠转斜杠、去首尾斜杠与空段
func normalizeSentPath(paths ...string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
		p = strings.Trim(p, "/")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// resetSentPathsForTests 测试之间清台账（含 setting 里的旧数据留给各用例自己处理）
func resetSentPathsForTests() {
	sentPaths.Lock()
	sentPaths.m = nil
	sentPaths.loaded = false
	sentPaths.savedAt = time.Time{}
	sentPaths.Unlock()
}
