package api

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSeasonContainerDoesNotQueueSeparateCard(t *testing.T){
 mediaNotif.mu.Lock();before:=len(mediaNotif.items);mediaNotif.mu.Unlock()
 (&Handler{}).queueEmbyAddedNotif(map[string]interface{}{"Item":map[string]interface{}{"Type":"Season","Name":"第 1 季","SeriesName":"踩过界","ProductionYear":float64(2017)}})
 mediaNotif.mu.Lock();after:=len(mediaNotif.items);mediaNotif.mu.Unlock();if after!=before{t.Fatal("季容器不应新增独立入库通知")}
}
func TestSeriesBatchHundredEpisodes(t *testing.T) {
	items := []mediaNotifEntry{{Title: "齐丑无艳", Year: "2018", Kind: "剧集", WholeSeries: true, Overview: "整剧剧情", Countries: []string{"中国"}, Genres: []string{"喜剧", "剧情"}}}
	for s := 1; s <= 2; s++ {
		for ep := 1; ep <= 50; ep++ {
			items = append(items, mediaNotifEntry{Title: "齐丑无艳", Kind: "剧集", Season: s, Eps: []int{ep}})
		}
	}
	out := collapseSeriesCards(items)
	if len(out) != 1 {
		t.Fatalf("100集应仅一张卡，实际%d", len(out))
	}
	caption := tgIngestCaptionHTML(out[0])
	for _, want := range []string{"齐丑无艳（2018）", "中国，剧集，喜剧、剧情", "S01-S02，S01E01-E50、S02E01-E50", "整剧剧情"} {
		if !strings.Contains(caption, want) {
			t.Fatalf("缺少%s: %s", want, caption)
		}
	}
	appended := collapseSeriesCards([]mediaNotifEntry{{Title: "齐丑无艳", Year: "2018", Kind: "剧集", Season: 3, Eps: seqInts(1, 12), Overview: "不重复剧情"}})
	caption = tgIngestCaptionHTML(appended[0])
	if !strings.Contains(caption, "齐丑无艳（2018），第三季") || !strings.Contains(caption, "S03，S03E01-E12") || strings.Contains(caption, "剧情</b>") {
		t.Fatal(caption)
	}
}

func TestSeriesMultiSeasonAppendOmitsOverview(t *testing.T) {
	items := []mediaNotifEntry{
		{Title: "某剧", Kind: "剧集", Season: 2, Eps: []int{1}, Overview: "不应重复的整剧剧情"},
		{Title: "某剧", Kind: "剧集", Season: 3, Eps: []int{1}},
	}
	out := collapseSeriesCards(items)
	if len(out) != 1 || strings.Contains(tgIngestCaptionHTML(out[0]), "不应重复的整剧剧情") {
		t.Fatalf("跨季追加仍重复剧情: %+v", out)
	}
}

func TestSeriesEpisodeEchoAllowsNewEpisodes(t *testing.T) {
	resetMediaNotifQueue(t)
	batch := collapseSeriesCards([]mediaNotifEntry{{Title: "某剧", Kind: "剧集", Season: 1, Eps: seqInts(1, 50)}, {Title: "某剧", Kind: "剧集", Season: 2, Eps: seqInts(1, 50)}})[0]
	mediaNotif.mu.Lock()
	mediaNotif.sent = map[string]time.Time{}
	for _, key := range batch.notificationEchoKeys() {
		mediaNotif.sent[key] = time.Now()
	}
	mediaNotif.mu.Unlock()
	QueueMediaNotif(mediaNotifEntry{Title: "某剧", Kind: "剧集", Source: "emby", Season: 2, Eps: []int{50}})
	if len(mediaNotifSnapshot()) != 0 {
		t.Fatal("迟到的已发集数重复入队")
	}
	QueueMediaNotif(mediaNotifEntry{Title: "某剧", Kind: "剧集", Source: "emby", Season: 2, Eps: []int{51}})
	if len(mediaNotifSnapshot()) != 1 {
		t.Fatal("同季新集被去重吞掉")
	}
}

func TestSeriesSentPathNewEpisodeAndReingest(t *testing.T) {
	newTestDB(t, "series_sent_paths.db")
	resetSentPathsForTests()
	t.Cleanup(resetSentPathsForTests)
	root := "/media/某剧{tmdb=123}"
	markSentPaths([]string{root, root + "/Season 1/S01E01.strm"})
	if !sentPathEcho(root+"/Season 1/S01E01.strm", true) {
		t.Fatal("旧集回声未拦截")
	}
	if sentPathEcho(root+"/Season 1/S01E02.strm", true) {
		t.Fatal("剧目录错误拦截新集")
	}
	forgetSentPaths(root)
	if embySentPathEcho(root + "/Season 1/S01E01.strm") {
		t.Fatal("删除后重入库仍被拦截")
	}
}

func TestSeriesDeleteAllowsNextBatch(t *testing.T) {
	captureEmbyDel(t)
	root := "/media/某剧{tmdb=123}"
	old := &embyDelNotice{sent: true, at: time.Now(), card: &deleteCard{Kind: "剧集", Root: root, Seasons: seriesEpisodes{1: {1}}}}
	embyDelMu.Lock()
	embyDelNotices["tv:"+embyDelKey(root)] = old
	embyDelMu.Unlock()
	card := &deleteCard{Kind: "剧集", Root: root, Seasons: seriesEpisodes{1: {2}}}
	trackEmbyDeleteCard("new-id", "删除", "", card, func() deepDelOutcome { return deepDelOutcome{} })
	embyDelMu.Lock()
	defer embyDelMu.Unlock()
	n := embyDelNotices["tv:"+embyDelKey(root)]
	if n == old {
		t.Fatal("同剧第二批新集删除被吞掉")
	}
	n.sent = true
	if n.timer != nil {
		n.timer.Stop()
	}
}

func TestSeriesDeleteSendsOneCard(t *testing.T) {
	captureEmbyDel(t)
	previousSend, previousGrace := embyDelCardSend, embySeriesDelGrace
	cards := make(chan deleteCard, 4)
	embySeriesDelGrace = 30 * time.Millisecond
	embyDelCardSend = func(c deleteCard, _, _ string) { cards <- c }
	t.Cleanup(func() { embyDelCardSend, embySeriesDelGrace = previousSend, previousGrace })
	root := "/media/齐丑无艳(2018){tmdb=205224}"
	for ep := 1; ep <= 100; ep++ {
		p := fmt.Sprintf("%s/Season 1/show.S01E%02d.strm", root, ep)
		for source := 0; source < 2; source++ {
			card := deleteCardOf("单集", "Episode", p, nil)
			trackEmbyDeleteCard(fmt.Sprintf("%d-%d", source, ep), "删除", "", card, func() deepDelOutcome { return deepDelOutcome{} })
		}
	}
	select {
	case c := <-cards:
		if c.Seasons.label() != "S01，S01E01-E100" {
			t.Fatal(c.Seasons.label())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未发出聚合卡片")
	}
	select {
	case <-cards:
		t.Fatal("同剧发出多张删除卡片")
	case <-time.After(100 * time.Millisecond):
	}
}

// Reproduce the real webhook order: Series is sent before its Episode echoes arrive.
func TestSeriesDeleteSentWholeSeriesSuppressesLateEpisodes(t *testing.T) {
	captureEmbyDel(t)
	previousSend, previousGrace := embyDelCardSend, embySeriesDelGrace
	cards := make(chan deleteCard, 4)
	completed := make(chan struct{}, 200)
	embySeriesDelGrace = 30 * time.Millisecond
	embyDelCardSend = func(c deleteCard, _, _ string) { cards <- c }
	t.Cleanup(func() { embyDelCardSend, embySeriesDelGrace = previousSend, previousGrace })
	root := "/media/齐丑无艳(2018){tmdb=205224}"
	trackEmbyDeleteCard("series-id", "删除", "", &deleteCard{Kind: "剧集", Root: root, WholeSeries: true}, func() deepDelOutcome { return deepDelOutcome{} })
	select {
	case c := <-cards:
		if !c.WholeSeries {
			t.Fatal("首张应为整剧删除卡")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("整剧卡未发送")
	}
	for ep := 1; ep <= 100; ep++ {
		for source := 0; source < 2; source++ {
			p := fmt.Sprintf("%s/Season 1/show.S01E%02d.strm", root, ep)
			trackEmbyDeleteCard(fmt.Sprintf("%d-%d", source, ep), "删除", "", deleteCardOf("单集", "Episode", p, nil), func() deepDelOutcome {
				completed <- struct{}{}
				return deepDelOutcome{}
			})
		}
	}
	for i := 0; i < 200; i++ {
		select {
		case <-completed:
		case <-time.After(2 * time.Second):
			t.Fatal("迟到事件的深删处理未执行")
		}
	}
	select {
	case <-cards:
		t.Fatal("整剧卡发送后，迟到单集又触发第二张删除卡")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestSeriesDeleteBatchDifferentSourceIDs(t *testing.T) {
	captureEmbyDel(t)
	root := "/media/ESrtm/中文电视剧/齐丑无艳(2018){tmdb=205224}"
	for ep := 1; ep <= 100; ep++ {
		p := fmt.Sprintf("%s/Season 1/show.S01E%02d.strm", root, ep)
		card := deleteCardOf("单集标题", "Episode", p, map[string]interface{}{"Item": map[string]interface{}{"IndexNumber": ep, "ParentIndexNumber": 1}})
		trackEmbyDeleteCard(fmt.Sprint(ep), "删除", "单集", card, func() deepDelOutcome { return deepDelOutcome{} })
		trackEmbyDeleteCard(fmt.Sprintf("link-%d", ep), "删除", "单集", card, func() deepDelOutcome { return deepDelOutcome{} })
	}
	embyDelMu.Lock()
	defer embyDelMu.Unlock()
	if len(embyDelNotices) != 1 {
		t.Fatalf("两路100集应合并一张，实际%d", len(embyDelNotices))
	}
	for _, n := range embyDelNotices {
		// Prevent real sends; goroutines completing after this point see sent=true.
		n.sent = true
		if n.timer != nil {
			n.timer.Stop()
		}
		if n.card.Title != "齐丑无艳" || n.card.Seasons.label() != "S01，S01E01-E100" {
			t.Fatalf("%+v", n.card)
		}
	}
}
