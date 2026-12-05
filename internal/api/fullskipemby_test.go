package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"115-station/internal/model"
)

// 「同步建库」（skip_emby）的语义：只在本地建目录 + 写 STRM，绝不碰 Emby。
// 这一组测的是参数从 HTTP → 队列 → 执行参数、以及收尾分支的选择，不跑真的 115 遍历
// （那要假 115 接口 + 真落盘，跟 TestFullSelectionQueueAndExecution 一样重，且那条已知失败）

func TestEmbyNotifyMode(t *testing.T) {
	cases := []struct {
		skip, enabled bool
		want          string
	}{
		// skip_emby 优先于开关：setting 里 refresh_emby 开着也不能刷
		{skip: true, enabled: true, want: embyNotifySkipManual},
		{skip: true, enabled: false, want: embyNotifySkipManual},
		// 不带 skip_emby 的老入口（cron、全量同步页）行为不变
		{skip: false, enabled: true, want: embyNotifyOn},
		{skip: false, enabled: false, want: embyNotifyOff},
	}
	for _, c := range cases {
		if got := embyNotifyMode(c.skip, c.enabled); got != c.want {
			t.Errorf("skip=%v enabled=%v → %s，应为 %s", c.skip, c.enabled, got, c.want)
		}
	}
}

// 队列参数 → 执行参数不能把 skip_emby 吃掉（中间这一层最容易漏字段）
func TestFullParamsFromJobKeepsSkipEmby(t *testing.T) {
	job := &model.TaskJob{Params: `{"sync":{"cid":"1","mode":"fast","skip_emby":true,"acct_only":false}}`}
	p := decodeJobParams(job).Sync
	if p == nil {
		t.Fatal("参数没解出来")
	}
	fp := fullParamsFromJob(p)
	if !fp.SkipEmby || fp.Cid != "1" || fp.Mode != "fast" {
		t.Fatalf("执行参数：%+v", fp)
	}
	// 缺省（老任务、cron）是 false，保持原样
	old := decodeJobParams(&model.TaskJob{Params: `{"sync":{"cid":"1"}}`}).Sync
	if fullParamsFromJob(old).SkipEmby {
		t.Fatal("不带 skip_emby 的老任务不该被当成手动建库")
	}
}

// 接口层：前端点「同步建库」带的 skip_emby 要真的进队（后面的执行分支由上面的用例覆盖）
func TestRunFullSyncQueuesSkipEmby(t *testing.T) {
	h, router, cfg := mediaLibsSetup(t)
	router.POST("/sync/full", h.RunFullSync)
	if err := cfg.SaveSetting("full", `{"refresh_emby":true}`); err != nil {
		t.Fatal(err)
	}
	if err := h.saveMediaLibs([]model.Library{{ID: 1, Name: "电影", Cid: "10", Local: "电影"}}); err != nil {
		t.Fatal(err)
	}
	root := filepath.ToSlash(t.TempDir()) // JSON 里反斜杠要转义，统一用 /
	code, reply := libHTTPDo(t, router, http.MethodPost, "/sync/full",
		`{"library_ids":[1],"mode":"fast","local_path":"`+root+`","skip_emby":true}`)
	if code != http.StatusAccepted {
		t.Fatalf("入队：%d %v", code, reply)
	}
	var job model.TaskJob
	if err := model.DB.Where("kind = ?", "full").Order("id desc").First(&job).Error; err != nil {
		t.Fatalf("读不到入队的任务：%v", err)
	}
	p := decodeJobParams(&job).Sync
	if p == nil || !p.SkipEmby {
		t.Fatalf("队列里的参数没带上 skip_emby：%s", job.Params)
	}
}
