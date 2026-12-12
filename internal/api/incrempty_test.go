package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"115-station/internal/model"
)

// ==================== 「目录事件到了、内容还没落地」的等待 ====================
//
// 现场事故（2026-12-05）：在网盘「中文电视剧/大陆TV」下复制整部《异人之下》，
// 增量只回「回退遍历 1 个目录：[深] …异人之下(2023){tmdb=225941}」
// 「扫到视频 0 个｜列目录 1 次，耗时 1s」，然后事件标 applied、游标推进。
// 40 集全集丢失，之后每一轮增量都说「无事可做」。
//
// 根因是 115 的目录类事件早于内容落地：copy_folder 事件在目标目录刚建出来、
// 复制还在排队时就进事件流了。这里盯的就是「空目录不能被当成处理完了」。

func TestEmptyDirSuspicious(t *testing.T) {
	cases := []struct {
		name                  string
		deep                  bool
		videos, assets, pages int
		want                  bool
	}{
		{"深遍历空目录（只列了它自己）", true, 0, 0, 1, true},
		{"深遍历扫到视频", true, 3, 0, 1, false},
		{"深遍历只扫到附属（字幕/图片）", true, 0, 2, 1, false},
		{"深遍历有子目录（pages>1）", true, 0, 0, 4, false},
		{"浅遍历为空不算（父目录可能本来只有字幕）", false, 0, 0, 1, false},
		{"桩不记账（pages=0）不触发", true, 0, 0, 0, false},
	}
	for _, c := range cases {
		if got := emptyDirSuspicious(c.deep, c.videos, c.assets, c.pages); got != c.want {
			t.Fatalf("%s：实得 %v，期望 %v", c.name, got, c.want)
		}
	}
}

// 深遍历扫到空目录：本轮**不消费**，事件留给下一轮。
// 不消费是唯一的正确选择——115 不会为「内容后来才落地」再发一次事件
func TestIncrEmptyDeepDirWaitsForContent(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incrempty_wait.db")
	d.rel["dir-9"] = "剧集/新剧"
	d.walkPages = 1 // 只列了目标目录自己 = 空目录
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evNewFolder, FileID: "dir-9", Cid: "d1", FileName: "新剧", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.DirsWaiting != 1 {
		t.Fatalf("空目录应记 DirsWaiting，实得 %d", sum.DirsWaiting)
	}
	if sum.Consumed {
		t.Fatal("空目录不该消费事件：消费掉就再也没人补这批内容了")
	}
	if !strings.Contains(sum.NotConsumed, "还没同步到位") {
		t.Fatalf("未消费原因要说得清，实得 %q", sum.NotConsumed)
	}
	if _, ok := d.saved["incr-cursor"]; ok {
		t.Fatal("未消费时游标不能推进")
	}
	var ev model.SyncEvent
	if err := model.DB.Where("event_id = ?", "e-1").First(&ev).Error; err != nil {
		t.Fatal(err)
	}
	if ev.Status != "pending" {
		t.Fatalf("事件应保持 pending 等下轮重来，实得 %q", ev.Status)
	}
	// 起点必须落库，否则重启一次就重新等 15 分钟，永远等不到头
	if raw := d.saved[incrEmptySinceKey]; !strings.Contains(raw, "dir-9") {
		t.Fatalf("等待起点没记下来，实得 %q", raw)
	}
}

// 等满窗口还是空：认命、按空目录处理，事件照样消费掉。
// 没有这条上限，一个真的空目录会把整批事件永久钉在每 30 秒一次的重放里
func TestIncrEmptyDeepDirGivesUpAfterWindow(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incrempty_giveup.db")
	d.rel["dir-9"] = "剧集/新剧"
	d.walkPages = 1
	// 距离第一次扫到空目录已经过去 20 分钟（窗口是 15 分钟）
	d.settings[incrEmptySinceKey] = fmt.Sprintf(`{"dir-9":%d}`, time.Now().Add(-20*time.Minute).Unix())
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evNewFolder, FileID: "dir-9", Cid: "d1", FileName: "新剧", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.DirsWaiting != 0 {
		t.Fatalf("超过等待窗口不该继续等，实得 waiting=%d", sum.DirsWaiting)
	}
	if !sum.Consumed {
		t.Fatalf("超过等待窗口应消费掉，实得未消费：%q", sum.NotConsumed)
	}
	assertEventApplied(t, "e-1")
	if _, ok := d.saved["incr-cursor"]; !ok {
		t.Fatal("已消费时游标必须推进")
	}
	// 认命之后要把起点清掉，否则下次这个目录再空，一上来就判超时
	if raw := strings.TrimSpace(d.saved[incrEmptySinceKey]); strings.Contains(raw, "dir-9") {
		t.Fatalf("认命后应清掉等待起点，实得 %q", raw)
	}
}

// 内容终于落地：正常落盘、正常消费，并把等待状态清干净
func TestIncrEmptyDeepDirClearsWaitWhenContentArrives(t *testing.T) {
	h, d, p := newIncrTestEnv(t, "incrempty_landed.db")
	d.rel["dir-9"] = "剧集/新剧"
	d.walkPages = 1
	d.walkFiles["dir-9"] = []remoteFile{{Fid: "f-1", Name: "新剧.S01E01.mkv", PickCode: "pc-1"}}
	d.settings[incrEmptySinceKey] = fmt.Sprintf(`{"dir-9":%d}`, time.Now().Add(-2*time.Minute).Unix())
	d.pages = [][]lifeEvent{{
		{ID: "e-1", Type: evNewFolder, FileID: "dir-9", Cid: "d1", FileName: "新剧", FileCat: "0", Time: "100"},
	}}

	sum, err := h.executeIncrementalSyncWith(d, p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.DirsWaiting != 0 {
		t.Fatalf("扫到内容就不该再等，实得 waiting=%d", sum.DirsWaiting)
	}
	if !sum.Consumed {
		t.Fatalf("扫到内容应正常消费，实得未消费：%q", sum.NotConsumed)
	}
	if raw := strings.TrimSpace(d.saved[incrEmptySinceKey]); strings.Contains(raw, "dir-9") {
		t.Fatalf("内容已落地，等待状态要清掉，实得 %q", raw)
	}
}

// 等待表按 cid 记：另一个目录落盘了，不能顺手把还在等的那个也清掉
func TestClearEmptyWaitOnlyTouchesItsOwnDir(t *testing.T) {
	d := newStubDeps()
	d.settings[incrEmptySinceKey] = fmt.Sprintf(`{"dir-a":%d,"dir-b":%d}`,
		time.Now().Unix(), time.Now().Unix())

	clearEmptyWait(d, "dir-a")

	raw := d.saved[incrEmptySinceKey]
	if strings.Contains(raw, "dir-a") {
		t.Fatalf("dir-a 应被清掉，实得 %q", raw)
	}
	if !strings.Contains(raw, "dir-b") {
		t.Fatalf("dir-b 还在等，不能被一起清掉，实得 %q", raw)
	}
}
