package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// EmbyWebhook POST /api/emby/webhook —— 接收 Emby Webhooks 插件的事件推送，转发为企微/TG 通知
// 可选鉴权：配置的 Webhook 地址带 ?token=xxx 时，请求需携带相同 token 才被接受
func (h *Handler) EmbyWebhook(c *gin.Context) {
	// 鉴权 token：优先专用 token 字段（界面自动生成），兼容旧版存在 webhook URL 里的 token。
	// 判断与 /api/emby/mediaInfo 共用 embyNotifyTokenProblem（link_mediainfo.go），
	// 两处各写一份必然一处松一处紧
	if why, configured := h.embyNotifyTokenProblem(c); why != "" {
		// token 强制：未配置时拒绝处理（此前可空，任何人可伪造入库/播放事件，
		// 借站长通知通道外发垃圾内容）。界面会自动生成 token
		if !configured {
			h.noteEmbyWebhook("reject", "本站还没生成 Webhook token")
			log.Printf("[Emby] ✗ webhook 未配置鉴权 token，已拒绝处理（到 消息配置 生成 token 并更新 Emby 的 webhook URL）")
			c.JSON(http.StatusUnauthorized, gin.H{"error": "webhook 未配置鉴权 token：请到 消息配置 里生成，并更新 Emby 的 webhook URL（加 &token=xxx）"})
			return
		}
		// 此前这里不留日志，token 对不上与「Emby 根本没推」在本站看起来一模一样。
		// 只说带没带、对不对，不打明文：日志页谁都可能截图外传
		h.noteEmbyWebhook("reject", why)
		webhookRejectLog("token", "[Emby Webhook] ✗ 拒绝来自 %s 的推送：%s", c.ClientIP(), why)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "token 无效"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		webhookRejectLog("read", "[Emby Webhook] ✗ 读取来自 %s 的请求体失败: %v", c.ClientIP(), err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "读取请求失败"})
		return
	}
	payload, ok := webhookPayload(body)
	if !ok {
		h.noteEmbyWebhook("reject", "请求体不是 JSON（Emby 里的内容类型要选 application/json）")
		webhookRejectLog("json", "[Emby Webhook] ✗ 来自 %s 的请求体不是 JSON（Content-Type=%q），开头: %q",
			c.ClientIP(), c.ContentType(), truncateStr(string(body), 200))
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 JSON"})
		return
	}
	// Jellyfin Webhook 插件的扁平载荷换成 Emby 的形状（jellyfin.go），后面一套解析
	payload, jf := jellyfinWebhookPayload(payload)
	if jf {
		vlog("[Emby Webhook] Jellyfin 插件事件 %v", payload["JellyfinType"])
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := payload[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	event := strings.ToLower(getStr("Event", "event", "NotificationType", "notification_type"))
	// 片名：兼容 Emby 官方 Item.Name 与 Plex 兼容格式的 Metadata.title（社区 Webhooks 插件）
	getNested := func(holders []string, keys []string) string {
		for _, holder := range holders {
			if m, ok := payload[holder].(map[string]interface{}); ok {
				for _, k := range keys {
					if v, ok := m[k].(string); ok && v != "" {
						return v
					}
				}
			}
		}
		return ""
	}
	itemName := getNested([]string{"Item", "Metadata"}, []string{"Name", "title", "fullTitle"})
	userName := getNested([]string{"User", "Account"}, []string{"Name", "title"})
	// 剧集单集的 Name 通常只有"第 11 集"，拼上剧集名与季名（Emby: SeriesName/SeasonName；Plex 兼容: grandparentTitle/parentTitle）
	if series := getNested([]string{"Item", "Metadata"}, []string{"SeriesName", "grandparentTitle"}); series != "" && !strings.Contains(itemName, series) {
		ep := itemName
		if season := getNested([]string{"Item", "Metadata"}, []string{"SeasonName", "parentTitle"}); season != "" && !strings.Contains(itemName, season) {
			ep = season + " " + ep
		}
		itemName = series + " " + ep
	}

	category, title := embyEventCategory(event)
	if jf {
		title = strings.Replace(title, "Emby", "Jellyfin", 1)
	}
	switch category {
	case "test", "deleted":
		h.noteEmbyWebhook(map[string]string{"test": "test", "deleted": "delete"}[category], "")
	default:
		h.noteEmbyWebhook("any", "")
	}
	if category == "test" {
		// Emby 侧点「测试通知」发来的连通测试事件：转发一条测试消息，方便确认全链路
		log.Printf("[Emby Webhook] 收到 Emby 测试事件，转发连通测试通知")
		go NotifyMessage(kindSystem, "✅ Emby Webhook 连通测试", "Emby → 115-Station → 企微/TG 链路正常")
		c.JSON(http.StatusOK, gin.H{"message": "ok（测试事件，已转发）"})
		return
	}
	if category == "" {
		if jf {
			// 插件里多勾了别的事件（会话开始、计划任务完成 …），用不上
			vlog("[Emby Webhook] Jellyfin 事件 %v 用不上，已忽略", payload["JellyfinType"])
			c.JSON(http.StatusOK, gin.H{"message": "ok"})
			return
		}
		log.Printf("[Emby Webhook] 未识别的事件类型 %q，已忽略", event)
		c.JSON(http.StatusOK, gin.H{"message": "ok"})
		return
	}

	if category == "added" {
		// 入库事件走聚合富通知（封面/评分取自 Emby；15 秒防抖合并）
		go h.queueEmbyAddedNotif(payload)
		// 回查放弃过的入库（Emby 扫得太慢）在这里补上提前探测
		if ip := getNested([]string{"Item"}, []string{"Path"}); ip != "" {
			go embyLateIngestHit(ip)
		}
		itemType := getNested([]string{"Item", "Metadata"}, []string{"Type", "type"})
		if strings.EqualFold(itemType, "Episode") {
			logTrace("[Emby Webhook] 单集入库明细: %s", itemName)
		} else {
			log.Printf("[Emby Webhook] Emby 入库事件: %s", itemName)
		}
		c.JSON(http.StatusOK, gin.H{"message": "ok（已进入入库通知队列）"})
		return
	}
	if category == "deleted" && jf {
		// 插件的删除事件不带文件路径：分不清是用户删的还是本站删 STRM 的回声，推出去会刷屏；深删也做不了
		log.Printf("[Emby Webhook] ○ Jellyfin 删除事件（%s），不带文件路径，只记日志", itemName)
		c.JSON(http.StatusOK, gin.H{"message": "ok（Jellyfin 删除事件只记日志）"})
		return
	}
	if category == "deleted" {
		itemPath := getNested([]string{"Item"}, []string{"Path"})
		itemType := getNested([]string{"Item"}, []string{"Type"})
		if strings.EqualFold(filepath.Ext(itemPath), ".strm") {
			log.Printf("[Emby Webhook] 删除Strm: %s", deleteLogRelativePath(itemPath))
		} else {
			log.Printf("[Emby Webhook] 删除事件: %s（%s）", itemName, itemType)
		}

		// STRM 改名迁移之后 Emby 扫库清掉旧路径条目的回声：不深删、不通知。
		// 只对原生 library.deleted 生效 —— 神医 deep.delete 是用户在 Emby 里主动删的，照常处理
		deepEvent := strings.Contains(event, "deep.delete")
		if !deepEvent && strmMigrateEcho(h.mapFromEmbyPath(itemPath)) {
			vlog("[Emby Webhook] STRM 改名迁移的回声（%s），跳过深删与通知", itemName)
			c.JSON(http.StatusOK, gin.H{"message": "ok（STRM 改名迁移回声，已跳过）"})
			return
		}

		// 分享 STRM：用户在 Emby 里删的，记屏蔽、之后不再生成回来（只动本地记账，sharestrmapi.go）
		h.shareStrmOnEmbyDelete(h.mapFromEmbyPath(itemPath))

		// 通知与深删结果合成一条（embydelnotify.go）：
		//   - 目录条目（Folder）是 Emby 在收拾空目录，不推 —— 例外：认领到网盘删除时要推
		//     （网盘上整部片被删，Emby 推回来的就是 Folder，见下面的分支）；
		//   - 本站自己删的（洗版让位、增量同步清 strm、深度删除）是我们动作的回声，不推；
		//   - 装了神医助手时 deep.delete 与 library.deleted 两条都发（实测，不是替换），
		//     按条目 id 聚成一份。两条到达只差几毫秒且顺序不保证，不能假设谁先谁后。
		// 每条事件的深删都照跑：神医事件可能带着原生事件没有的定位信息
		label, notifiable := embyDeleteKind(itemType)
		title, content := "", itemName
		var panPaths []string
		if notifiable {
			panPaths = takeEmbyPanDeleted(itemPath, embyIsDirItemType(itemType))
		} else if !deepEvent {
			// 目录条目平时不推（Emby 收拾空目录）。但网盘上整部片 / 整季被删时，
			// 增量同步清掉本地目录、Emby 推回来的正是这条 Folder 事件（ProviderIds 为空，
			// 只有目录名里的 {tmdb=}）——认领到网盘删除就必须推，否则用户一条
			// 「删了」都收不到（2026-12-05 现场：入侵华尔街）
			if ps := takeEmbyPanDeleted(itemPath, true); len(ps) > 0 {
				notifiable, panPaths = true, ps
				label = "" // Folder 分不出电影 / 剧集，交给 Tmdb 详情补
			}
		}
		switch {
		case !notifiable:
			log.Printf("[Emby Webhook] ○ 目录条目的删除（%s，%s），不推通知", itemType, itemName)
		case len(panPaths) > 0:
			// 用户在 115 上删的，增量同步跟着清了 STRM：这是真删除，要推（写明是网盘那边删的）
			title, content = panDeleteNotice(label, embyDeleteContent(payload, itemName, event), itemPath, panPaths)
			log.Printf("[Emby Webhook] %s %s", title, itemName)
		case embySelfDeleted(itemPath) || (embyIsDirItemType(itemType) && embySelfDeletedRelated(itemPath)):
			log.Printf("[Emby Webhook] 本站自产的删除事件（%s），跳过通知", itemName)
		default:
			title = embyDeleteTitle(label)
			content = embyDeleteContent(payload, itemName, event)
			log.Printf("[Emby Webhook] %s %s", title, content)
		}
		// 卡片素材（TG 用）：片名/Tmdb 从条目名标签取，类型/剧情/横版图在 flush 时按 Tmdb 补
		var card *deleteCard
		if title != "" {
			if card = deleteCardOf(itemName, itemType, itemPath, payload); card != nil && len(panPaths) > 0 {
				card.Note = panDeleteNoteText
			}
		}
        if card!=nil{card.LocalDeletePath=h.mapFromEmbyPath(itemPath);card.LocalDeleteDir=embyIsDirItemType(itemType)||itemType=="Movie";if itemType=="Movie"&&strings.HasSuffix(strings.ToLower(card.LocalDeletePath),".strm"){card.LocalDeletePath=filepath.Dir(card.LocalDeletePath)}}
		if card != nil && card.Root != "" {
			card.Root = h.mapFromEmbyPath(card.Root)
		}
		forgetSentPaths(h.mapFromEmbyPath(itemPath))
		if card != nil {
			mediaNotif.mu.Lock()
			prefix := "tv:" + strings.ToLower(strings.TrimSpace(card.Title))
			if card.Kind == "剧集" {
				for k := range mediaNotif.sent {
					if k == prefix || strings.HasPrefix(k, prefix+"|") {
						delete(mediaNotif.sent, k)
					}
				}
			} else {
				delete(mediaNotif.sent, (mediaNotifEntry{Title: card.Title, Year: card.Year, Kind: card.Kind}).mergeKey())
				delete(mediaNotif.sent, (mediaNotifEntry{Title: card.Title, Kind: card.Kind}).looseKey())
			}
			mediaNotif.mu.Unlock()
		}
		// 同一文件可能由原生Webhook（数字ID）与插件（GUID）各报一次。
		// 路径比条目ID跨通道稳定；文件路径不按TMDB合并，保留不同版本独立删除。
		key := embyDeleteNoticeKey(itemPath, getNested([]string{"Item"}, []string{"Id"}))
		trackEmbyDeleteCard(key, title, content, card, func() deepDelOutcome {
			out := h.deepDelOnEmbyDelete(payload, deepEvent)
			if !h.loadDeepDelCfg().notify() {
				return deepDelOutcome{} // 用户关了深删通知：消息里不带深删结果
			}
			return out
		})
		c.JSON(http.StatusOK, gin.H{"message": "ok"})
		return
	}
	if (category == "play" || category == "pause") && !h.embyPlayNotifyOn() {
		vlog("[Emby Webhook] ○ 播放事件 %s（%s），播放通知没开，不推", event, itemName)
		c.JSON(http.StatusOK, gin.H{"message": "ok（播放通知未开启）"})
		return
	}
	content := itemName
	if content == "" {
		content = event
	}
	if userName != "" && category != "deleted" {
		content = userName + "：" + content
	}
	log.Printf("[Emby Webhook] %s %s", title, content)
	go NotifyMessage(kindEmby, title, content)
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

// ---- 拒收日志节流 ----
//
// webhook 端点不需要登录，拒收日志不节流的话，谁都能拿错 token 刷请求把实时日志页淹掉。
// 同一类原因每分钟最多打一行，压下去的次数并进下一行里。
var webhookReject = struct {
	sync.Mutex
	last       map[string]time.Time
	suppressed map[string]int
}{last: map[string]time.Time{}, suppressed: map[string]int{}}

const webhookRejectEvery = time.Minute

func webhookRejectLog(kind, format string, args ...any) {
	webhookReject.Lock()
	now := time.Now()
	if t, ok := webhookReject.last[kind]; ok && now.Sub(t) < webhookRejectEvery {
		webhookReject.suppressed[kind]++
		webhookReject.Unlock()
		return
	}
	n := webhookReject.suppressed[kind]
	webhookReject.last[kind] = now
	webhookReject.suppressed[kind] = 0
	webhookReject.Unlock()

	msg := fmt.Sprintf(format, args...)
	if n > 0 {
		msg += fmt.Sprintf("（此前一分钟内同类拒收另有 %d 次未记录）", n)
	}
	log.Print(msg)
}

// embyEventCategory webhook 事件 → 归类 + 通知标题（event 已转小写）。
//
// ⚠️ **Emby 的入库事件叫 `library.new`，不叫 `item.added`。**
// 此前这里判的是 `Contains(event, "add")`，`library.new` 一个字都对不上，
// 于是整条 Emby 入库通知从来没响过 —— 更坑的是 embyrefresh 那边一旦发现
// 配了 webhook 就会把自己那条「🎬 媒体入库」压掉（让位给带海报的富卡片），
// 结果是配了 webhook 反而彻底收不到入库消息。事件名对照 qmediasync
// `internal/controllers/emby.go`（`library.new` / `library.deleted`）。
//
// 判定取「最后一段动作词」而不是整串 Contains：Emby 事件形如 `playback.stop`、
// `playback.unpause`，整串里都带着 "play"，按 Contains 的顺序去猜必然出错 ——
// `playback.unpause`（继续播放）此前就被判成了「暂停」。
// Jellyfin 的 NotificationType 没有点号（`ItemAdded` / `PlaybackStart`），
// 整串就是动作词，同一套判定也能吃下。
func embyEventCategory(event string) (category, title string) {
	action := event
	if i := strings.LastIndex(event, "."); i >= 0 {
		action = event[i+1:]
	}
	has := func(sub string) bool { return strings.Contains(action, sub) }
	switch {
	case has("test"):
		return "test", ""
	case has("delete"), has("remove"):
		return "deleted", "🗑️ Emby 删除"
	// `library.new` 是 Emby 的入库事件；`device.new` 同样以 new 结尾，
	// 但那是「发现新设备」，不能当入库报
	case has("new") && !strings.HasPrefix(event, "device."), has("add"):
		return "added", "🎬 Emby 入库"
	// markplayed/markunplayed 是「标记已看」，带着 play 但不是播放事件
	case has("mark"), has("progress"):
		return "", ""
	case has("stop"):
		return "pause", "⏸️ Emby 暂停/停止"
	case has("unpause"), has("resume"):
		return "play", "▶️ Emby 播放"
	case has("pause"):
		return "pause", "⏸️ Emby 暂停/停止"
	case has("play"), has("start"):
		return "play", "▶️ Emby 播放"
	}
	return "", ""
}

// isEmbyContainerType 这个 Emby 条目类型是不是「装东西的容器」而不是媒体本身。
//
// 分类目录（大陆TV / 动漫电影）、合集盒（BoxSet）、相册、播放列表、类型页、
// 工作室页、人物页都会出现在 webhook 里，但它们都不是一部片。此前只判了
// Episode/Series/Season 走剧集口径、其余一律当电影，于是分类目录变成一部
// 叫「大陆TV」的电影被推送出去（2026-12-05 现场）
func isEmbyContainerType(t string) bool {
	switch t {
	case "Folder", "CollectionFolder", "BoxSet", "PhotoAlbum", "Photo",
		"Playlist", "Genre", "Studio", "Person", "MusicAlbum", "MusicArtist", "Book":
		return true
	}
	return false
}

// noteContainerSkip 容器条目跳过的节流日志：同一 (Type,Name) 每 10 分钟最多一行。
//
// 入库风暴里容器条目事件几十条，全打会把日志页淹掉；但完全静默（vlog 默认不打）
// 又让「为什么《大陆TV》还在发卡」这种问题查不到现场（2026-12-06：两波聚合里
// 大陆TV/港台TV 又出现，而日志里连它们的 Type 值都找不到）。10 分钟一行足够
// 回答「那波事件里容器条目带的是什么 Type」——下次复现直接以日志为准，不猜
var containerSkipLog = struct {
	sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

func noteContainerSkip(itemType, name, embyPath string) {
	key := itemType + "|" + name
	containerSkipLog.Lock()
	if t, ok := containerSkipLog.last[key]; ok && time.Since(t) < 10*time.Minute {
		containerSkipLog.last[key] = time.Now() // 续期：风暴期间一直保持最近一行
		containerSkipLog.Unlock()
		return
	}
	containerSkipLog.last[key] = time.Now()
	containerSkipLog.Unlock()
	log.Printf("[Emby Webhook] ○ 容器条目跳过入库通知（10 分钟节流）：Type=%q Name=%q Path=%s（若这个「片名」仍在发卡，把上面的 Type 加进 isEmbyContainerType）",
		itemType, name, embyPath)
}

// queueEmbyAddedNotif Emby 入库事件 → 聚合队列（Emby 封面优先 + 播放链接）
func (h *Handler) queueEmbyAddedNotif(payload map[string]interface{}) {
	item, _ := payload["Item"].(map[string]interface{})
    if item["Type"]=="Season"{return}
	str := func(m map[string]interface{}, keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	// webhook 可能裁掉 Type；先用条目 ID 回查权威类型，再选择电影/剧集 TMDB 端点。
	if str(item, "Type") == "" && str(item, "Id") != "" {
		if cfg, ok := loadEmbyRefreshCfg(); ok {
			var page struct {
				Items []map[string]any `json:"Items"`
			}
			if err := embyGetJSONAny(cfg.ServerURL, cfg.APIKey, "/Items", url.Values{"Ids": {str(item, "Id")}, "Fields": {"ProviderIds,Genres,People,Overview,ProductionYear"}}, &page); err == nil && len(page.Items) > 0 {
				copyItem := make(map[string]interface{}, len(item)+len(page.Items[0]))
				for k, v := range page.Items[0] {
					copyItem[k] = v
				}
				for k, v := range item {
					if v == nil {
						continue
					}
					if s, ok := v.(string); ok && s == "" {
						continue
					}
					copyItem[k] = v
				}
				item = copyItem
			}
		}
	}
	// deferredPath 这条事件的本地路径（事件没带 Path 或被回声分支拦下时为空）。
	// 在下面的 itemPath 块里赋值、到建卡处挂到 entry.Paths —— 分两步是因为
	// defer 闭包声明的位置在 entry 声明之前，闭包引用不到它
	deferredPath := ""
	// 重新整理会先删掉错误标题目录，再让 Emby 扫入正确目录。Emby 可能在几分钟后
	// 才把旧扫描任务的 library.new 送回来；旧路径此时已经不存在，不能再算一部入库。
	if itemPath := str(item, "Path"); itemPath != "" {
		localPath := h.mapFromEmbyPath(itemPath)
		if managedMediaPathGone(h.orphanLocalRoot(), localPath) {
			log.Printf("[Emby Webhook] ○ 忽略已不存在路径的过期入库事件: %s", itemPath)
			return
		}
		// 网盘上改个名、挪个位置，增量同步跟着重建 STRM，Emby 扫完推回一条
		// library.new —— 片子还是原来那部，报「入库」是假消息。
		// 同窗口内这条路径下真有新增内容时不会命中（见 embyRenameEcho）
		if (embyRenameEcho(localPath) && sentPathEcho(localPath, str(item, "Type") == "Episode")) || strmMigrateEcho(localPath) {
			logTrace("[Emby Webhook] ○ 本站改名/移动的回声，跳过入库通知: %s", itemPath)
			return
		}
		// 演职人员中文化刚写过 NFO / Emby People，同样会让 Emby 重新识别条目并推
		// library.new —— 片子早在库里，重复推就是「相同影片又一次入库」（2026-12-05）
		if embyMetaEcho(localPath) && sentPathEcho(localPath, str(item, "Type") == "Episode") {
			// 这类「本来就该跳过」的判定每天成百上千条，混在日志里会把真正的
			// 入库/通知事件淹掉 —— 降到调试档（log-level=debug 才输出）
			logTrace("[Emby Webhook] ○ 本站刚写过该条目的元数据（NFO/演职人员），跳过入库回声: %s", itemPath)
			return
		}
		// 这部片的入库卡 7 天内已经发过了（Emby 重启扫库会对「最近添加」整批重推，
		// 间隔远超 mergeKey 的 10 分钟窗口，2026-12-06 现场：一波片被推三遍）。
		// 命中就拦；真新增（新片/新集）有新路径，台账里没有，自然放行
		if sentPathEcho(localPath, str(item, "Type") == "Episode") {
			logTrace("[Emby Webhook] ○ 该片目已发送过入库通知，跳过 Emby 重推: %s", itemPath)
			return
		}
		// 这条事件能走到建卡（没被上面任何分支拦下）就把路径记下来挂到 entry 上；
		// 真正记台账在 FlushMediaNotif 发卡时统一做（不能在这记——15 秒防抖
		// 窗口内同片几十条事件，先记会把后面合并集号的事件误拦）。
		// entry 在下方才声明，闭包捕捉不到，直接赋值给外层暂存变量即可
		//（后面的分支都是提前 return，走到建卡时 deferredPath 一定还是这条事件的）
		deferredPath = localPath
	}
	// 剧集条目用剧集名（单集标题没有辨识度）
	itemType := str(item, "Type")
	if itemType == "" {
		log.Printf("[Emby Webhook] ○ 入库条目类型暂不可查，跳过通知: id=%s name=%s", str(item, "Id"), str(item, "Name"))
		return
	}
	// 容器类条目不是「一部片」，不能推入库卡片。Emby 会给分类目录也推 library.new
	// （2026-12-05 现场：中文电视剧/大陆TV 这个分类目录被当成一部「电影」入库，
	// 卡片标题就叫「大陆TV」）。真正的影片/剧集各有自己的 Movie / Series 条目，
	// 跳过容器不会漏掉任何一条真入库。
	// 2026-12-06：04:40/04:52 两波聚合里《大陆TV（2023）》《港台TV（1992）》又出现了，
	// 而日志里没有对应「入库事件: 大陆TV」行、Emby 里这两个目录的真实 Type=Folder
	//（本应在列表内）。现状无法从日志确认事件到底带的是什么 Type 值 —— 跳过分支
	// 原来用 vlog（默认不打），复现时什么都看不到。升级成常打（同一类跳过 10 分钟
	// 节流一次，一季几十条事件不会刷屏），下次复现直接以日志为准，不猜
	if isEmbyContainerType(itemType) {
		noteContainerSkip(itemType, str(item, "Name"), str(item, "Path"))
		return
	}
    // Season是Emby的容器创建回声；剧集与单集负责聚合入库信息，避免“第1季”另发卡片。
    if itemType=="Season" {return}
	title := str(item, "SeriesName")
	// VICETK（2026-12-05）：Emby 的 webhook 插件常把 Episode 的 SeriesName 裁掉，
	// 于是标题退成单集名（「楚岚意外觉醒体内婴儿」），每集一张卡。缺字段时从
	// STRM 路径反推剧名/季号/集号（路径本地就有，零请求），见 notifseason.go
	var ep epInfo
	if itemType == "Episode" || itemType == "Season" || itemType == "Series" {
		ep = epInfo{
			Series: title,
			Season: atoiAny(item["ParentIndexNumber"]),
			Ep:     atoiAny(item["IndexNumber"]),
			Path:   str(item, "Path"),
		}
		if itemType == "Season" {
			// Emby 的 Season 条目没有 ParentIndexNumber，季号在 IndexNumber 上
			ep.Season, ep.Ep = atoiAny(item["IndexNumber"]), 0
		}
		if itemType == "Series" {
			ep.Season, ep.Ep = 0, 0
		}
		local := h.mapFromEmbyPath(str(item, "Path"))
		fromPath := parseEpFromStrmPath(local)
		if pn := parseFileName(baseNameOfPath(seriesRoot(local))); pn != nil && pn.Title != "" {
			fromPath.Series, fromPath.Year = pn.Title, pn.Year
		}
		if itemType == "Series" {
			fromPath.Season, fromPath.Ep = 0, 0
		}
		if ep.Series == "" {
			ep.Series = fromPath.Series
		}
		if ep.Season <= 0 {
			ep.Season = fromPath.Season
		}
		if ep.Ep <= 0 {
			ep.Ep = fromPath.Ep
		}
		if title == "" {
			title = ep.Series
		}
	}
	year := ""
	if title == "" {
		title = str(item, "Name")
	}
	if y, ok := item["ProductionYear"].(float64); ok && y > 0 {
		year = fmt.Sprintf("%d", int(y))
	}
	if title == "" {
		return
	}
	if year == "" {
		year = ep.Year
	}
	typeLabel := "电影"
	if itemType == "Episode" || itemType == "Series" || itemType == "Season" {
		typeLabel = "剧集"
	}
	entry := mediaNotifEntry{Title: title, Year: year, Kind: typeLabel, Source: "emby", Season: ep.Season, WholeSeries: itemType == "Series"}
	if typeLabel == "剧集" && deferredPath != "" {
		entry.WholeSeries = !seriesPreviouslyNotified(seriesRoot(deferredPath))
	}
	// 事件带本地路径且没被任何回声分支拦下：挂到卡上，发卡时进台账。
	// deferredPath 在最上面的 itemPath 块里赋值；这里只会走到「建卡」这条线
	if deferredPath != "" {
		entry.Paths = append(entry.Paths, normalizeSentPath(deferredPath)...)
	}
	if ep.Ep > 0 && ep.Season > 0 {
		entry.addEpisodes(ep.Ep)
	}
	// 这一季的卡片已经在队列里时，只补集号就走 —— 一季几十条事件，每条都去
	// 回查 Emby、下载封面、查 TMDB 背景图是纯浪费（现场日志：42 次卡片首图下载）
	// Paths 由上面的 defer 在 return 前统一挂（没被任何回声分支拦下才会到这里）
	if entry.Season > 0 && mediaNotifQueued(entry.mergeKey()) {
		QueueMediaNotif(entry)
		return
	}
	if r, ok := item["CommunityRating"].(float64); ok && r > 0 {
		entry.Rating = r
	}
	// VICETK: 剧情简介（TG 入库卡片剧情行）。
	// 单集事件自带的 Overview 是**这一集**的剧情，一张季卡用它会误导；
	// 季卡缺剧情时下面按 TMDB 的剧简介补（一次请求/季）
	if ov := str(item, "Overview"); ov != "" && itemType != "Episode" {
		entry.Overview = ov
	}
	// VICETK（2026-12-05）：TMDB 背景图（fanart）+ 主演 / 类型 —— TG 卡片用。
	// Emby webhook 载荷只有 ImageTags（ProviderIds / Genres / People 常为空），
	// 按条目 Id 回查一次 Emby 拿全；再按 Tmdb 查本站 TMDB 客户端要 backdrop_path，
	// 拼 w780（与整理侧同源同规格）。
	// ⚠ 必须同步取：此前写在 goroutine 里改 entry，而 QueueMediaNotif(entry) 是值拷贝，
	// 拷贝早就发生了 —— 卡片永远落回 PosterData（竖版海报），这就是「图片还是竖的」根因
	extraItem := item
	if seriesID := str(item, "SeriesId"); typeLabel == "剧集" && seriesID != "" {
		extraItem = map[string]interface{}{"Id": seriesID}
	}
	extra := embyItemExtras(extraItem)
	entry.Countries = extra.Countries
	if extra.Tmdb > 0 {
		// 一次详情同时拿 backdrop / 剧简介 / 评分：季卡只查一次，不再逐集重复
		if d := tmdbMediaOf(extra.Tmdb, typeLabel == "剧集"); d != nil {
			countries, genres := notificationMediaTypes(d)
			if len(countries) > 0 {
				entry.Countries = countries
			}
			entry.Genres = genres
			if d.BackdropPath != "" {
				entry.BackdropURL = tmdbImageBase() + "/t/p/w780" + d.BackdropPath
			}
			if entry.Overview == "" && d.Overview != "" {
				entry.Overview = d.Overview
			}
			if entry.Rating == 0 && d.VoteAverage > 0 {
				entry.Rating = d.VoteAverage
			}
			if len(entry.Actors) == 0 && len(d.Cast) > 0 {
				entry.Actors = append([]string(nil), d.Cast...)
			}
		}
	}
	if len(extra.Genres) > 0 {
		entry.Genres = extra.Genres
	}
	if len(extra.Actors) > 0 {
		entry.Actors = extra.Actors
	}
	if entry.Overview == "" && extra.Overview != "" && itemType != "Episode" {
		entry.Overview = extra.Overview
	}
	// 年份兜底（2026-12-06 用户反馈：入库卡片标题丢年份）。
	// Emby 的 library.new 载荷在 NFO 还没解析完时常常没有 ProductionYear，
	// 卡片就成了「国际机场1975」而不是「国际机场1975（1974）」。按三级兜底：
	// 载荷 → 回查 Emby → 媒体路径里的 (YYYY) / {tmdb=}
	if entry.Year == "" && extra.Year > 0 {
		entry.Year = fmt.Sprintf("%d", extra.Year)
	}
	if entry.Year == "" {
		if y := yearFromMediaPath(str(item, "Path")); y > 0 {
			entry.Year = fmt.Sprintf("%d", y)
		}
	}
	// VICETK: 集数区间（Episode 类型→S01E07 形态解析出 S01 与 E 范围）。
	// 季卡用累积的 Epis 渲染（seasonRange），这个文本只在认不出季号时兜底
	if e := str(item, "EpisodeNumberText"); e != "" && entry.Season == 0 {
		entry.Episodes = e
	}
	// 洗版替换的说明挂到这部片的卡片上，不再单独推一条
	entry.Notes = washNotesFor(entry.mergeKey())
	// Emby 封面与播放链接
	if base, apiKey, ok := h.embyServerInfo(); ok {
		if id := str(item, "Id"); id != "" {
			qs := ""
			if apiKey != "" {
				qs = "?" + embyAuthQuery(nil, apiKey).Encode()
			}
			// 整剧背景图也能在 TMDB 不可用时提供横版卡片。
			imageID := id
			if seriesID := str(item, "SeriesId"); typeLabel == "剧集" && seriesID != "" {
				imageID = seriesID
			}
			if entry.BackdropURL == "" {
				backdrop := base + "/Items/" + imageID + "/Images/Backdrop/0" + qs
				if data, err := fetchHTTPBytes(backdrop, 8*time.Second); err == nil && len(data) > 0 {
					entry.PosterData = data
				}
			}
			imgURL := base + "/Items/" + imageID + "/Images/Primary" + qs
			entry.PosterAlt = imgURL
			entry.Link = base + "/web/index.html#!/item?id=" + id
			if isJellyfinAt(base) {
				entry.Link = base + "/web/#/details?id=" + id
			}
			if len(entry.PosterData) == 0 {
				if data, err := fetchHTTPBytes(imgURL, 8*time.Second); err == nil && len(data) > 0 {
					entry.PosterData = data
				}
			}
		}
	}
	QueueMediaNotif(entry)
}

// yearFromMediaPath 从媒体路径里捞年份，给 Emby 载荷缺 ProductionYear 的卡片兜底。
//
// 本站的目录约定是 `…/片名(年份){tmdb=…}/文件.strm`，Emby 的 Path 指到 .strm 本身，
// 年份在上一级目录名里。往上找三层足够覆盖 `库/分类/片目录/` 与 `库/分类/系列/片目录/`。
// 解析不出返回 0（卡片保持「片名」不带年份，不编造）
func yearFromMediaPath(p string) int {
	p = strings.TrimSpace(filepathToSlash(p))
	if p == "" {
		return 0
	}
	dir := path.Dir(p)
	for i := 0; i < 3; i++ {
		base := path.Base(dir)
		if base == "" || base == "/" || base == "." {
			return 0
		}
		if pn := parseFileName(base); pn != nil && pn.Year != "" {
			if y, err := strconv.Atoi(pn.Year); err == nil && y >= 1888 && y <= 2100 {
				return y
			}
		}
		dir = path.Dir(dir)
	}
	return 0
}

// managedMediaPathGone 只判断本站媒体根内的路径。外部 Emby 媒体库不在本站文件系统上，
// Stat 不到不能据此吞事件；权限错误、挂载异常同样按“不确定”保留通知。
func managedMediaPathGone(root, localPath string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(localPath) == "" {
		return false
	}
	root = filepath.Clean(root)
	localPath = filepath.Clean(localPath)
	rel, err := filepath.Rel(root, localPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	_, err = os.Stat(localPath)
	return os.IsNotExist(err)
}

// TestEmbyConnection 测试 Emby 服务器连接
// POST /config/test-emby  body: {"server_url":"...", "api_key":"..."}
func (h *Handler) TestEmbyConnection(c *gin.Context) {
	var req struct {
		Kind      string `json:"kind"`
		ServerURL string `json:"server_url"`
		APIKey    string `json:"api_key"`
		Username  string `json:"fnos_username"`
		Password  string `json:"fnos_password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ServerURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写媒体服务器地址"})
		return
	}
	// 飞牛影视没有 API 密钥，用管理员账号登录私有接口测（fnos.go）
	if strings.EqualFold(req.Kind, msFnos) {
		if req.Password == settingMask {
			var saved fnosCfg
			_ = json.Unmarshal([]byte(settingValueCompat("emby")), &saved)
			req.Password = saved.Password
		}
		c.JSON(http.StatusOK, testFnosConnection(fnosCfg{Kind: msFnos, ServerURL: req.ServerURL, Username: strings.TrimSpace(req.Username), Password: req.Password}))
		return
	}

	// 页面加载时 GET /config/setting 把 api_key 脱敏成掩码，用户没改就点测试，
	// 发来的是掩码本身 —— 换成已保存的密钥，与保存时 unmaskSensitiveJSON 同口径
	if strings.TrimSpace(req.APIKey) == settingMask {
		saved, _ := loadEmbyRefreshCfg()
		req.APIKey = saved.APIKey
	}

	base := strings.TrimRight(req.ServerURL, "/")
	q := ""
	if req.APIKey != "" {
		q = "?" + embyAuthQuery(nil, req.APIKey).Encode()
	}

	// 获取服务器信息
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(base + "/System/Info" + q)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "无法连接: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 401 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "API 密钥无效或未填写"})
		return
	}
	if resp.StatusCode != 200 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": fmt.Sprintf("HTTP %d", resp.StatusCode)})
		return
	}
	var info struct {
		ServerName  string `json:"ServerName"`
		Version     string `json:"Version"`
		ProductName string `json:"ProductName"` // Jellyfin 是「Jellyfin Server」，类型据此认（mediaserver.go）
	}
	_ = json.Unmarshal(body, &info)
	kind := kindOfProduct(info.ProductName)
	// 认出来了就记下，后面按这个地址办事不用再问一次 /System/Info/Public
	if info.ProductName != "" {
		msDetectCache.Store(base, msDetected{kind: kind, at: time.Now(), ok: true})
	}

	// 获取媒体库数量
	libraryCount := 0
	if resp2, err := client.Get(base + "/Library/MediaFolders" + q); err == nil {
		defer resp2.Body.Close()
		var libs struct {
			Items []struct {
				ID string `json:"Id"`
			} `json:"Items"`
		}
		body2, _ := io.ReadAll(resp2.Body)
		if json.Unmarshal(body2, &libs) == nil {
			libraryCount = len(libs.Items)
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"server_name":   info.ServerName,
		"version":       info.Version,
		"library_count": libraryCount,
		"kind":          kind,
		"product":       mediaServerName(kind),
	})
}

// embyIsDirItemType 剧集 / 季这类按目录存在的条目（删除回声按路径包含关系认，见 embySelfDeletedRelated）
func embyIsDirItemType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "series", "season":
		return true
	}
	return false
}

// webhookPayload 解析 Webhook 请求体：直接 JSON；不行再试 multipart 里 name=data 的 JSON part。
// 返回 ok=false 时调用方按「不是 JSON」拒收。
func webhookPayload(body []byte) (map[string]interface{}, bool) {
	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err == nil {
		return payload, true
	}
	if inner, ok := multipartJSONPart(body); ok {
		var p map[string]interface{}
		if err := json.Unmarshal(inner, &p); err == nil {
			return p, true
		}
	}
	return nil, false
}

// multipartJSONPart 从 multipart/form-data 请求体里剥出 name=data 的 JSON part。
// Emby Webhooks 插件的 Multipart 模式把整个 JSON 塞在一个 part 里；Go 的
// multipart.Reader 要求按 boundary 逐 part 读，这里手拆更快也更宽容
// （boundary 行、headers 大小写、尾随 \\r\\n 都不挑）。
func multipartJSONPart(body []byte) ([]byte, bool) {
	i := bytes.Index(body, []byte("name=data"))
	if i < 0 {
		return nil, false
	}
	// part 的 JSON 从空行（\r\n\r\n）之后开始
	rest := body[i:]
	j := bytes.Index(rest, []byte("\r\n\r\n"))
	if j < 0 {
		return nil, false
	}
	rest = rest[j+4:]
	// 到下一个 boundary（--...）为止
	k := bytes.Index(rest, []byte("\r\n--"))
	if k < 0 {
		k = len(rest)
	}
	part := bytes.TrimSpace(rest[:k])
	if len(part) == 0 || part[0] != '{' {
		return nil, false
	}
	return part, true
}

// embyItemTmdbID 优先使用 ProviderIds，兼容不同 webhook 的键名和数字格式；
// 刚入库及删除事件常缺 ProviderIds，路径里的显式标签仍可恢复影片身份。
func embyItemTmdbID(item map[string]interface{}) int {
	ids, _ := item["ProviderIds"].(map[string]interface{})
	for key, value := range ids {
		if strings.EqualFold(key, "Tmdb") {
			if n := atoiAny(value); n > 0 {
				return n
			}
		}
	}
	for _, field := range []string{"Path", "Name"} {
		value, _ := item[field].(string)
		if id, _ := extractTmdbID(value); id > 0 {
			return id
		}
	}
	return 0
}

// embyItemExtra 入库卡片要、但 webhook 载荷里常缺的几项（Emby 只推 ImageTags）
type embyItemExtra struct {
	Countries []string
	Tmdb      int
	Year      int
	Genres    []string
	Actors    []string
	Overview  string
}

// embyItemExtras 补齐卡片的 Tmdb / 类型 / 主演 / 剧情：
//  1. 载荷里带的直接用（ProviderIds.Tmdb、Genres、People、Overview）
//  2. 缺任何一项就按条目 Id 回查一次 Emby（Fields 一次取全，省得逐项发请求）
//
// 拿不到 Tmdb 时返回 0（卡片退回 Emby 封面分支，不再发请求）
func embyItemExtras(item map[string]interface{}) embyItemExtra {
	out := embyItemExtra{
		Tmdb:      embyItemTmdbID(item),
		Year:      atoiAny(item["ProductionYear"]),
		Genres:    jsonStringList(item["Genres"]),
		Actors:    embyActorsOf(item),
		Countries: jsonStringList(item["ProductionLocations"]),
	}
	if ov, _ := item["Overview"].(string); ov != "" {
		out.Overview = ov
	}
	if out.Tmdb > 0 && out.Year > 0 && len(out.Genres) > 0 && len(out.Actors) > 0 && len(out.Countries) > 0 && out.Overview != "" {
		return out
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return out
	}
	itemID, _ := item["Id"].(string)
	if itemID == "" {
		return out
	}
	var page struct {
		Items []map[string]any `json:"Items"`
	}
	q := url.Values{
		"Ids":            {itemID},
		"Fields":         {"ProviderIds,Genres,People,Overview,ProductionYear,ProductionLocations"},
		"EnableUserData": {"false"},
	}
	if err := embyGetJSONAny(cfg.ServerURL, cfg.APIKey, "/Items", q, &page); err != nil || len(page.Items) == 0 {
		return out
	}
	full := page.Items[0]
	if len(out.Countries) == 0 {
		out.Countries = jsonStringList(full["ProductionLocations"])
	}
	if out.Tmdb == 0 {
		out.Tmdb = embyItemTmdbID(full)
	}
	if len(out.Genres) == 0 {
		out.Genres = jsonStringList(full["Genres"])
	}
	if len(out.Actors) == 0 {
		out.Actors = embyActorsOf(full)
	}
	if out.Year == 0 {
		out.Year = atoiAny(full["ProductionYear"])
	}
	if out.Overview == "" {
		if ov, _ := full["Overview"].(string); ov != "" {
			out.Overview = ov
		}
	}
	return out
}

// jsonStringList JSON 里的字符串数组（Emby 的 Genres）
func jsonStringList(v interface{}) []string {
	arr, _ := v.([]interface{})
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// embyActorsOf 条目里的演员（People 的 Actor / GuestStar，按出现顺序）
func embyActorsOf(item map[string]interface{}) []string {
	arr, _ := item["People"].([]interface{})
	out := make([]string, 0, 6)
	for _, x := range arr {
		p, _ := x.(map[string]interface{})
		if p == nil {
			continue
		}
		t, _ := p["Type"].(string)
		if t != "Actor" && t != "GuestStar" {
			continue
		}
		name, _ := p["Name"].(string)
		if strings.TrimSpace(name) == "" || containsStr(out, name) {
			continue
		}
		out = append(out, strings.TrimSpace(name))
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// tmdbBackdropOf TMDB 详情里的 backdrop_path（带缓存——getByTmdbID 走本站 TMDB
// 客户端与代理；失败返回空，卡片退回 Emby 封面分支）
func tmdbBackdropOf(tmdbID int, kindLabel string) string {
	m := tmdbMediaOf(tmdbID, kindLabel == "剧集")
	if m == nil {
		return ""
	}
	return m.BackdropPath
}

// tmdbMediaOf TMDB 详情（一次拿背景图 / 剧情 / 评分 / 主演）。
// getByTmdbID 自带缓存，同一部剧的多条事件不会重复打 TMDB
func tmdbMediaOf(tmdbID int, isTV bool) *TmdbMedia {
	if tmdbID <= 0 {
		return nil
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return nil
	}
	m, err := tc.getByTmdbID(tmdbID, isTV)
	if err != nil {
		return nil
	}
	return m
}
