package api

// /api/emby/events 事件通道消费端的行为约束（link_events.go）。
//
// 守的是契约 §4 的硬性条款：
//   - 鉴权只认 X-Link-Token 头（mediaInfo 的 query 形态是另一个 handler 的事，别混）
//   - 未知/高级事件永远 200 + {"ok":true,"handled":"ignored"}（4xx = 插件重试风暴）
//   - 播放 5 类 → EmbyPlayEvent 落库；item.rate → EmbyMeta.CommunityRating 增量
//   - 插件重试补发同一条 → 唯一键幂等吞掉

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// eventsTestEnv 事件通道测试环境
type eventsTestEnv struct {
	h    *Handler
	cfg  *config.Config
	root string
}

func setupEventsEnv(t *testing.T) *eventsTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	newTestDB(t, "linkevents.db")
	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	notifyConfigSource = cfg
	t.Cleanup(func() { notifyConfigSource = nil })
	env := &eventsTestEnv{h: &Handler{DB: model.DB, Config: cfg}, cfg: cfg, root: t.TempDir()}
	if err := cfg.SaveSetting("vicetk.link_token", `tok123`); err != nil {
		t.Fatal(err)
	}
	return env
}

// post 发一条事件，返回状态码与解析后的响应体
func (e *eventsTestEnv) post(t *testing.T, token, payload string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/emby/events", strings.NewReader(payload))
	if token != "" {
		req.Header.Set("X-Link-Token", token)
	}
	c.Request = req
	e.h.EmbyEvents(c)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// playbackPayload 造一条播放事件（dt = 距 epoch 的秒偏移，控制 occurredAt 唯一性）
func playbackPayload(event, itemGUID string, internalID int64, dt int) string {
	return fmt.Sprintf(`{"event":%q,"occurredAt":"2026-12-06T06:%02d:00Z","item":{"id":%q,"internalId":%d,"type":"Episode","name":"第 1 集","path":"/mnt/share1/ESrtm/x.strm","seriesId":"ser","seasonNumber":1,"episodeNumber":1,"runTimeTicks":1000},"user":{"id":"u1","name":"vic"},"session":{"deviceName":"TV","clientName":"Emby Theater","playMethod":"DirectPlay"},"data":{"positionTicks":500,"playedToCompletion":false}}`,
		event, dt, itemGUID, internalID)
}

// ---------- 鉴权：只认 X-Link-Token 头 ----------

func TestEventsTokenHeaderOnly(t *testing.T) {
	env := setupEventsEnv(t)
	payload := playbackPayload("playback.start", "aabb", 1, 1)

	// 头正确 → 200
	if code, out := env.post(t, "tok123", payload); code != http.StatusOK || out["handled"] != "playback.start" {
		t.Fatalf("带头应 200 且 handled=playback.start: %d %v", code, out)
	}
	// 错头 → 401
	if code, _ := env.post(t, "wrong", payload); code != http.StatusUnauthorized {
		t.Fatalf("错头应 401，实际 %d", code)
	}
	// 不带头 → 401（这就是 t01 强调的点：不能走 mediaInfo 的 query 形态兜底）
	if code, _ := env.post(t, "", payload); code != http.StatusUnauthorized {
		t.Fatalf("不带头应 401，实际 %d", code)
	}
	// query 形态不带头 → 仍 401（防止有人把 mediaInfo 的 query 校验照抄过来）
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/emby/events?token=tok123", strings.NewReader(payload))
	env.h.EmbyEvents(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("query token 不应被认（契约只认头），实际 %d", w.Code)
	}
}

// ---------- 播放事件落库 ----------

func TestEventsPlaybackStored(t *testing.T) {
	env := setupEventsEnv(t)
	if _, out := env.post(t, "tok123", playbackPayload("playback.start", "aaa1", 101, 1)); out["handled"] != "playback.start" {
		t.Fatalf("handled 应为 playback.start: %v", out)
	}
	if _, out := env.post(t, "tok123", playbackPayload("playback.stop", "aaa1", 101, 2)); out["handled"] != "playback.stop" {
		t.Fatalf("stop 应被消费: %v", out)
	}

	var rows []model.EmbyPlayEvent
	model.DB.Order("occurred_at").Find(&rows)
	if len(rows) != 2 {
		t.Fatalf("应落 2 行，实际 %d", len(rows))
	}
	if rows[0].Event != "playback.start" || rows[0].ItemGUID != "aaa1" ||
		rows[0].ItemID != "101" || rows[0].ItemName != "第 1 集" ||
		rows[0].UserName != "vic" || rows[0].DeviceName != "TV" {
		t.Fatalf("首行字段不对: %+v", rows[0])
	}
	if rows[0].PositionTicks == nil || *rows[0].PositionTicks != 500 {
		t.Fatalf("positionTicks 应为 500: %+v", rows[0].PositionTicks)
	}
	if rows[1].Event != "playback.stop" || rows[1].PlayedToCompletion == nil || *rows[1].PlayedToCompletion {
		t.Fatalf("stop 行应为 playedToCompletion=false: %+v", rows[1])
	}
}

// 插件重试补发同一条（同 item + event + occurredAt）→ 唯一键幂等，不产生第二行
func TestEventsReplayIdempotent(t *testing.T) {
	env := setupEventsEnv(t)
	payload := playbackPayload("playback.halfway", "bbb1", 201, 5)
	env.post(t, "tok123", payload)
	env.post(t, "tok123", payload)

	var n int64
	model.DB.Model(&model.EmbyPlayEvent{}).Where("item_guid = ?", "bbb1").Count(&n)
	if n != 1 {
		t.Fatalf("重放应幂等（1 行），实际 %d 行", n)
	}
}

// ---------- item.rate：EmbyMeta 增量 ----------

func TestEventsRateUpdatesEmbyMeta(t *testing.T) {
	env := setupEventsEnv(t)
	if err := model.DB.Create(&model.EmbyMeta{
		ItemID: "hexmovie", Type: "movie", Name: "老片", CommunityRating: 6.0,
		SyncedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	payload := `{"event":"item.rate","occurredAt":"2026-12-06T06:05:00Z","item":{"id":"hexmovie","internalId":300,"type":"Movie","name":"老片"},"user":{"id":"u1","name":"vic"},"data":{"rating":8.5}}`
	if _, out := env.post(t, "tok123", payload); out["handled"] != "item.rate" {
		t.Fatalf("handled 应为 item.rate: %v", out)
	}
	var meta model.EmbyMeta
	model.DB.Where("item_id = ?", "hexmovie").First(&meta)
	if meta.CommunityRating != 8.5 {
		t.Fatalf("评分应更新为 8.5，实际 %v", meta.CommunityRating)
	}

	// 无 EmbyMeta 行的条目（单集）→ 静默跳过，仍 200 + handled=item.rate
	payload2 := `{"event":"item.rate","occurredAt":"2026-12-06T06:06:00Z","item":{"id":"hexep","internalId":301,"type":"Episode","name":"某集"},"data":{"rating":9}}`
	if _, out := env.post(t, "tok123", payload2); out["handled"] != "item.rate" {
		t.Fatalf("单集评分也应 200 消费: %v", out)
	}
	var n int64
	model.DB.Model(&model.EmbyMeta{}).Count(&n)
	if n != 1 {
		t.Fatalf("不应为单集新建 EmbyMeta 行，实际 %d", n)
	}
}

// ---------- 未知事件 / 高级事件：永远 200 + ignored ----------

func TestEventsUnknownAndAdvancedIgnored(t *testing.T) {
	env := setupEventsEnv(t)
	cases := []string{
		`{"event":"future.thing","occurredAt":"2026-12-06T06:07:00Z"}`,             // 未知事件（契约 B7 原例）
		`{"event":"metadata.update","item":{"id":"h1","type":"Movie","name":"x"}}`, // 6-9 类（插件高级开关打开后会来）
		`{"event":"image.update","item":{"id":"h1","type":"Movie","name":"x"}}`,    //
		`{"event":"user.policyupdated"}`,                                           //
		`{"event":"collection.items.removed"}`,                                     //
		`{"occurredAt":"2026-12-06T06:08:00Z"}`,                                    // 缺 event
		`not-json-at-all`,                                                          // 非 JSON
	}
	for i, payload := range cases {
		code, out := env.post(t, "tok123", payload)
		if code != http.StatusOK || out["ok"] != true || out["handled"] != "ignored" {
			t.Fatalf("用例 %d 应 200+ignored，实际 %d %v", i, code, out)
		}
	}
	// ignored 事件不落任何播放行
	var n int64
	model.DB.Model(&model.EmbyPlayEvent{}).Count(&n)
	if n != 0 {
		t.Fatalf("ignored 事件不应落库，实际 %d 行", n)
	}
}

// 请求体读不动 / 超大截断也回 200（不触发插件重试）
func TestEventsOversizeBodyStillOK(t *testing.T) {
	env := setupEventsEnv(t)
	big := `{"event":"playback.start","item":{"name":"` + strings.Repeat("长", 80<<10) + `"}}`
	code, out := env.post(t, "tok123", big)
	if code != http.StatusOK || out["handled"] != "ignored" {
		t.Fatalf("超大请求应 200+ignored，实际 %d %v", code, out)
	}
}

// occurredAt 解析：合法 ISO 8601 原样落库；非法回退当前时间（不产生零值行）
func TestEventsOccurredAtParsing(t *testing.T) {
	env := setupEventsEnv(t)
	env.post(t, "tok123", playbackPayload("playback.start", "ccc1", 401, 30))
	env.post(t, "tok123", `{"event":"playback.start","occurredAt":"not-a-time","item":{"id":"ccc2","internalId":402}}`)

	var rows []model.EmbyPlayEvent
	model.DB.Order("item_id").Find(&rows)
	if len(rows) != 2 {
		t.Fatalf("应 2 行，实际 %d", len(rows))
	}
	if rows[0].OccurredAt.UTC().Format(time.RFC3339)[:16] != "2026-12-06T06:30" {
		t.Fatalf("合法时间应原样解析: %v", rows[0].OccurredAt)
	}
	if rows[1].OccurredAt.IsZero() || time.Since(rows[1].OccurredAt) > time.Minute {
		t.Fatalf("非法时间应回退当前时刻: %v", rows[1].OccurredAt)
	}
}
