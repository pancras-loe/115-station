package api

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"

	"115-station/internal/model"
)

// 拒收日志：同类一分钟一行，压下的次数并进下一行；不同类互不影响
func TestWebhookRejectLogThrottle(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	defer func() {
		webhookReject.Lock()
		webhookReject.last = map[string]time.Time{}
		webhookReject.suppressed = map[string]int{}
		webhookReject.Unlock()
	}()

	for i := 0; i < 5; i++ {
		webhookRejectLog("token", "拒收 token")
	}
	webhookRejectLog("json", "拒收 json")
	if got := strings.Count(buf.String(), "拒收 token"); got != 1 {
		t.Fatalf("同类一分钟内应只打一行，实际 %d 行:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), "拒收 json") {
		t.Fatalf("不同类的拒收不应被压掉:\n%s", buf.String())
	}

	// 窗口过去后再打一行，带上被压下的 4 次
	webhookReject.Lock()
	webhookReject.last["token"] = time.Now().Add(-webhookRejectEvery)
	webhookReject.Unlock()
	buf.Reset()
	webhookRejectLog("token", "拒收 token")
	if !strings.Contains(buf.String(), "另有 4 次未记录") {
		t.Fatalf("应报出被压下的次数:\n%s", buf.String())
	}
}

func TestYearFromMediaPath(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"/mnt/share1/ESrtm/电影/恐怖-惊悚/国际机场(系列)/国际机场(1970){tmdb=10671}/国际机场(1970) - 1080P.strm", 1970},
		{"/mnt/share1/ESrtm/电影/科幻-奇幻/黑夜传说 (2003) {tmdb=277}/黑夜传说 (2003) · 1080p.strm", 2003},
		{"/mnt/share1/ESrtm/中文电视剧/大陆TV/异人之下(2023){tmdb=225941}/Season 1/异人之下.S01E01.strm", 2023},
		{"/mnt/share1/ESrtm/电影/恐怖-惊悚/国际机场(系列)/国际机场1975(1974){tmdb=27932}/x.strm", 1974},
		// 没有年份：返回 0，不编造
		{"/mnt/share1/ESrtm/电影/恐怖-惊悚/某片/某片 - 1080P.strm", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := yearFromMediaPath(c.in); got != c.want {
			t.Errorf("yearFromMediaPath(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestQueueEmbyAddedNotifFillsYearFromPath(t *testing.T) {
	newTestDB(t, "emby_notify_year.db")
	resetMediaNotifQueue(t)
	h := &Handler{DB: model.DB}
	// 载荷没有 ProductionYear（NFO 未解析完那条），路径里有 (1970)
	h.queueEmbyAddedNotif(map[string]interface{}{
		"Event": "library.new",
		"Item": map[string]interface{}{
			"Name": "国际机场", "Type": "Movie", "Id": "2848",
			"Path": "/mnt/share1/ESrtm/电影/恐怖-惊悚/国际机场(系列)/国际机场(1970){tmdb=10671}/国际机场(1970) - 1080P.strm",
		},
	})
	got := mediaNotifSnapshot()
	if len(got) != 1 {
		t.Fatalf("期望 1 条待发卡片，实际 %d", len(got))
	}
	if got[0].Year != "1970" {
		t.Fatalf("卡片年份应回填 1970（取自路径），实际 %q", got[0].Year)
	}
	if head := got[0].headline(); head != "国际机场（1970）" {
		t.Fatalf("卡片标题应带年份，实际 %q", head)
	}
}
