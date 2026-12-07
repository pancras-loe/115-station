package api

// ==================== Link 2.0 T03：事件通道接收端（Go 侧消费端） ====================
//
// POST /api/emby/events —— Link 插件（EmbyEventRelay）出站的行为事件落点。
// 这是 VICETK 的**第二个 Emby 事件消费点**，与 /api/emby/webhook（通知链）并存：
//
//	/api/emby/webhook（emby_notify.go）  ：Emby 原生 webhook 插件 → 企微/TG 通知卡片
//	/api/emby/events（本文件）           ：Link 插件 EmbyEventRelay → 状态同步落库
//
// 两个端点两个语义互不覆盖（设计 §7.5 分工）；台账同步流 /api/link/events
// 落在 link-service（:5257），也不在本站。
//
// ------------------------------- 鉴权（别照抄 mediaInfo） -------------------------------
//
// **只认 X-Link-Token 头**（契约 §4；t01 的 LinkClient.PostEventAsync 已按头发送）。
// mediaInfo 走 ?token= query 是那个 handler 对老约定的特殊行为——两种形态各归各，
// 这里照抄 query 会把插件出站全部 401。令牌是 link-service 双令牌里的 push_token
// （state.json），VICETK 侧读 setting vicetk.link_token（vicetkprobe.go 同源）。
//
// ------------------------------- 响应契约 -------------------------------
//
// 永远 200 + {"ok":true,"handled":"<事件名|ignored>"}；未知事件不 4xx
// （防插件重试风暴，契约 §4）。鉴权失败除外（401）。
//
// ------------------------------- 消费语义（P2 现状） -------------------------------
//
//	 playback.start / playback.pause / playback.halfway / playback.stop
//	     → model.EmbyPlayEvent 落库（观看历史/继续观看的数据底座）
//	 item.rate
//	     → model.EmbyMeta.CommunityRating 增量更新（电影/剧集条目才有 EmbyMeta 行）
//	 user.policyupdated / collection.items.removed / metadata.update / image.update
//	     → 6–9 类高级事件，插件默认关（EnableEventRelayAdvanced=false）；
//	       开关打开后会到达，现阶段 VICETK 没有消费逻辑（干预标记是 T05），
//	       按 handled:"ignored" + logTrace 优雅忽略——不许报错刷日志
//	 其余未知事件
//	     → handled:"ignored" + logTrace

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"115-station/internal/model"
)

// eventsBodyLimit 单条事件请求体上限。DTO 定长字段 + 少量列表，64KB 远超实际需要
const eventsBodyLimit = 64 << 10

// linkEvent DTO：POST /api/emby/events 请求体（契约 §4，字段名与插件 EventDto.cs
// 逐字一致——camelCase。任何改名都是契约破坏，改前先和 t01 对齐两侧）
type linkEvent struct {
	Event      string          `json:"event"`
	OccurredAt string          `json:"occurredAt"` // ISO 8601 UTC
	Item       linkEventItem   `json:"item"`
	User       linkEventUser   `json:"user"`
	Session    linkEventSess   `json:"session"`
	Data       linkEventData   `json:"data"`
	Raw        json.RawMessage `json:"-"` // 原始体（落库留痕用，不进响应）
}

type linkEventItem struct {
	ID            string `json:"id"`         // Guid N 格式 32 位十六进制小写
	InternalID    int64  `json:"internalId"` // 插件内部 long id（台账键）
	Type          string `json:"type"`       // Movie / Episode / Series / Season
	Name          string `json:"name"`
	Path          string `json:"path"` // Emby 视角路径（/mnt/share1/...）
	SeriesID      string `json:"seriesId"`
	SeasonNumber  *int   `json:"seasonNumber"`
	EpisodeNumber *int   `json:"episodeNumber"`
	RunTimeTicks  *int64 `json:"runTimeTicks"`
}

type linkEventUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type linkEventSess struct {
	DeviceName string `json:"deviceName"`
	ClientName string `json:"clientName"`
	PlayMethod string `json:"playMethod"`
}

type linkEventData struct {
	PositionTicks      *int64   `json:"positionTicks"`
	PlayedToCompletion *bool    `json:"playedToCompletion"`
	Rating             *float64 `json:"rating"`
	UpdateReason       string   `json:"updateReason"`
	ImageTypes         []string `json:"imageTypes"`
	Origin             string   `json:"origin"` // 出站只有 User / System
	RemovedItemIDs     []string `json:"removedItemIds"`
}

// linkEventToken 校验出站令牌：**只认 X-Link-Token 头**（契约 §4，见文件头注释）。
// 返回 why 非空 = 拒绝；configured = 本站配没配令牌（提示口径不同）
func linkEventToken(c *gin.Context) (why string, configured bool) {
	want := strings.TrimSpace(settingValueCompat("vicetk.link_token"))
	if want == "" {
		return "本站还没配置 Link 令牌（setting vicetk.link_token，抄 link-service state.json 的 push_token）", false
	}
	if got := strings.TrimSpace(c.GetHeader("X-Link-Token")); got == want {
		return "", true
	}
	if c.GetHeader("X-Link-Token") == "" {
		return "请求未带 X-Link-Token 头", true
	}
	return "X-Link-Token 与本站配置不一致", true
}

// EmbyEvents POST /api/emby/events（T03 Go 侧消费端）
func (h *Handler) EmbyEvents(c *gin.Context) {
	if why, configured := linkEventToken(c); why != "" {
		// 拒收走 webhook 同款节流：token 错了不该能刷满日志页
		kind := "events-token"
		if !configured {
			kind = "events-notoken"
		}
		webhookRejectLog(kind, "[Link 事件] ✗ 拒绝请求：%s", why)
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "token 无效"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, eventsBodyLimit))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": true, "handled": "ignored"})
		return
	}
	var ev linkEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		// 解析失败也按契约回 200 + ignored：插件侧会把它当已送达，不再重试。
		// 一条坏消息不值得触发重试风暴（重试只会得到同样的解析失败）
		logTrace("[Link 事件] ○ 请求体解析失败，按 ignored 处理: %v", err)
		c.JSON(http.StatusOK, gin.H{"ok": true, "handled": "ignored"})
		return
	}
	ev.Raw = json.RawMessage(body)

	handled := h.dispatchLinkEvent(ev)
	if handled == "ignored" {
		logTrace("[Link 事件] ○ %s 按 ignored 处理（无消费逻辑或高级事件未启用消费）", firstNonEmpty(ev.Event, "<空事件名>"))
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "handled": handled})
}

// dispatchLinkEvent 9 类分发。返回写进响应的 handled 值。
func (h *Handler) dispatchLinkEvent(ev linkEvent) string {
	switch ev.Event {
	case "playback.start", "playback.pause", "playback.halfway", "playback.stop":
		h.storePlayEvent(ev)
		return ev.Event
	case "item.rate":
		h.applyRateEvent(ev)
		return ev.Event
	case "user.policyupdated", "collection.items.removed", "metadata.update", "image.update":
		// 6–9 类：插件侧默认关；开关打开后会到达，VICETK 消费逻辑在 T05/P4。
		// 现阶段优雅忽略（logTrace 由调用方打），不许报错
		return "ignored"
	default:
		return "ignored"
	}
}

// occurredAtOf 事件时刻：解析失败回退当前时间（宁要近似也不要零值行）
func occurredAtOf(ev linkEvent) time.Time {
	if s := strings.TrimSpace(ev.OccurredAt); s != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				return t
			}
		}
	}
	return time.Now()
}

// storePlayEvent 播放类事件 → EmbyPlayEvent（观看历史/继续观看的数据底座）。
//
// 插件侧已做 halfway 去重与限流，这里只管落库：一行 = 一次事件，不做聚合
// （聚合是查询侧的事）。落库失败只打日志——事件通道是尽力而为的旁路，
// 不能因为它把 webhook 请求拖成 5xx（那会触发插件重试队列）
func (h *Handler) storePlayEvent(ev linkEvent) {
	if model.DB == nil {
		return
	}
	row := model.EmbyPlayEvent{
		Event:              ev.Event,
		ItemID:             strconv.FormatInt(ev.Item.InternalID, 10),
		ItemGUID:           ev.Item.ID,
		ItemType:           ev.Item.Type,
		ItemName:           truncateStr(ev.Item.Name, 500),
		ItemPath:           truncateStr(ev.Item.Path, 1000),
		SeriesID:           ev.Item.SeriesID,
		SeasonNumber:       ev.Item.SeasonNumber,
		EpisodeNumber:      ev.Item.EpisodeNumber,
		RunTimeTicks:       ev.Item.RunTimeTicks,
		UserName:           truncateStr(ev.User.Name, 200),
		DeviceName:         truncateStr(ev.Session.DeviceName, 200),
		ClientName:         truncateStr(ev.Session.ClientName, 200),
		PlayMethod:         truncateStr(ev.Session.PlayMethod, 40),
		PositionTicks:      ev.Data.PositionTicks,
		PlayedToCompletion: ev.Data.PlayedToCompletion,
		Rating:             ev.Data.Rating,
		OccurredAt:         occurredAtOf(ev),
	}
	if err := model.DB.Create(&row).Error; err != nil {
		// 唯一键 (item_guid,event,occurred_at) 冲突 = 插件重试补发同一条：幂等吞掉
		logTrace("[Link 事件] ○ 播放事件重复/落库失败（幂等处理）%s %s: %v", ev.Event, ev.Item.Name, err)
	}
}

// applyRateEvent item.rate → EmbyMeta.CommunityRating 增量。
//
// EmbyMeta 只覆盖 Movie / Series（vicetkembymeta.go 同步范围），单集/季的评分
// 没有对应行——静默跳过（不算错误）。行不存在（EmbyMeta 还没同步过这部片）
// 同样跳过：本端点只做增量，不负责建行（那是「同步媒体数据」的活）
func (h *Handler) applyRateEvent(ev linkEvent) {
	if model.DB == nil || ev.Data.Rating == nil || ev.Item.ID == "" {
		return
	}
	res := model.DB.Model(&model.EmbyMeta{}).
		Where("item_id = ?", ev.Item.ID).
		Update("community_rating", *ev.Data.Rating)
	if res.Error != nil {
		log.Printf("[Link 事件] ✗ 评分落库失败 %s: %v", ev.Item.Name, res.Error)
		return
	}
	if res.RowsAffected == 0 {
		logTrace("[Link 事件] ○ item.rate 无对应 EmbyMeta 行（%s %s），跳过", ev.Item.Type, ev.Item.Name)
	}
}
