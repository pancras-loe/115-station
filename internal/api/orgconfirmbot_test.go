package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"115-station/internal/model"
)

// 同名待确认落库时把全部同名候选（含暂定那部与海报 / 简介 / 评分）存进 TwinCandidates，
// 记录列表 DTO 展开成 twin_list 给前端「重新指定」弹窗直接展示。
func TestHoldForConfirmStoresTwinCandidates(t *testing.T) {
	newTestDB(t, "confirm_twins.db")
	ensureRenameTpl()
	h := &Handler{DB: model.DB}
	media := &TmdbMedia{
		TmdbID: 60855, MediaType: "tv", Title: "传奇卧底", Year: "2014",
		PosterPath: "/p1.jpg", Overview: "卧底剧情", VoteAverage: 7.4,
		Twins: []tmdbTwin{
			{ID: 262280, MediaType: "tv", Title: "无名传奇", Year: "2026", Poster: "/p2.jpg", Overview: "无名剧情", Vote: 8.1},
			{ID: 109536, MediaType: "tv", Title: "传奇音乐人", Year: "2006", Poster: "/p3.jpg", Overview: "音乐剧情", Vote: 6.5},
		},
	}
	ctx := newConfirmCtx(false)
	reason := ctx.twinHold(media)
	if reason == "" {
		t.Fatal("应触发同名待确认")
	}
	ctx.holdForConfirm("Legends.S01.2160p/", "d1", "dir", media, parseFileName("Legends.S01"), "E01.mkv",
		[]orgRecordFile{{Fid: "f1", Name: "E01.mkv", Kind: "video"}}, reason)

	var rec model.OrganizeRecord
	if err := h.DB.First(&rec).Error; err != nil {
		t.Fatalf("查记录失败: %v", err)
	}
	twins := parseTwinCandidates(rec.TwinCandidates)
	if len(twins) != 3 {
		t.Fatalf("应存 3 部同名候选，实际 %d: %+v", len(twins), twins)
	}
	if twins[0].ID != 60855 || twins[1].ID != 262280 || twins[2].ID != 109536 {
		t.Fatalf("候选顺序或 ID 不对: %+v", twins)
	}
	if twins[1].Poster != "/p2.jpg" || twins[1].Overview != "无名剧情" || twins[1].MediaType != "tv" {
		t.Fatalf("候选详情字段缺失: %+v", twins[1])
	}
	dto := h.recordDTO(rec)
	if len(dto.TwinList) != 3 || dto.TwinList[1].Title != "无名传奇" {
		t.Fatalf("DTO 未展开 twin_list: %+v", dto.TwinList)
	}
}

// 通知文案与 TG 按钮覆盖 4 类记录：同名待确认、普通/AI 待确认、未识别待指定、未识别（已进冗余）。
func TestConfirmNoticeAndTGButtons(t *testing.T) {
	twinsJSON, _ := json.Marshal([]tmdbTwin{
		{ID: 60855, MediaType: "tv", Title: "传奇卧底", Year: "2014"},
		{ID: 262280, MediaType: "tv", Title: "无名传奇", Year: "2026"},
		{ID: 109536, MediaType: "tv", Title: "传奇音乐人", Year: "2006"},
	})
	twinRec := &model.OrganizeRecord{
		ID: 10, Source: "Legends.S01/", Status: orgStatusAwaiting,
		TmdbID: 60855, MediaType: "tv", Title: "传奇卧底", Year: "2014",
		HoldTwin: true, TwinCandidates: string(twinsJSON),
	}
	lines := strings.Join(confirmNoticeLines(twinRec), "\n")
	if !strings.Contains(lines, "同名待确认") || !strings.Contains(lines, "无名传奇") || !strings.Contains(lines, "传奇音乐人") {
		t.Fatalf("同名通知文案不完整:\n%s", lines)
	}
	btns := confirmTGButtons(twinRec)
	if len(btns) != 4 || btns[1][0].Data != "c:10:p:tv:262280" || btns[3][0].Data != "c:10:s" || btns[3][1].Data != "c:10:i" {
		t.Fatalf("同名 TG 按钮不对: %+v", btns)
	}

	aiRec := &model.OrganizeRecord{
		ID: 11, Source: "某片/", Status: orgStatusAwaiting,
		TmdbID: 555, MediaType: "movie", Title: "某片", Year: "2025",
		HoldAI: true, Message: "AI 识别 70 分，低于自动入库阈值",
	}
	aiBtns := confirmTGButtons(aiRec)
	if len(aiBtns) != 1 || len(aiBtns[0]) != 3 || aiBtns[0][0].Data != "c:11:ok" || aiBtns[0][1].Data != "c:11:s" || aiBtns[0][2].Data != "c:11:i" {
		t.Fatalf("AI 待确认按钮不对: %+v", aiBtns)
	}

	unrecAwait := &model.OrganizeRecord{ID: 12, Source: "神秘片.mkv", Status: orgStatusAwaiting, Message: "TMDB 未找到匹配条目"}
	uaBtns := confirmTGButtons(unrecAwait)
	if len(uaBtns) != 1 || len(uaBtns[0]) != 2 || uaBtns[0][0].Data != "c:12:s" || uaBtns[0][1].Data != "c:12:i" {
		t.Fatalf("未识别待指定按钮不对: %+v", uaBtns)
	}

	unrecDone := &model.OrganizeRecord{
		ID: 13, Source: "神秘片2.mkv", Status: "unrecognized",
		Files: marshalRecordFiles([]orgRecordFile{{Fid: "f2", Name: "神秘片2.mkv", Kind: "video"}}),
	}
	udBtns := confirmTGButtons(unrecDone)
	if len(udBtns) != 1 || len(udBtns[0]) != 1 || udBtns[0][0].Data != "c:13:s" {
		t.Fatalf("未识别重整按钮不对: %+v", udBtns)
	}
}

// TG 按钮回调（选同名候选 / 确认入库 / 忽略 / 进入搜索提示）与文字指令「确认」
func TestConfirmTGCallbackAndBotCommand(t *testing.T) {
	newTestDB(t, "confirm_bot_cmd.db")
	h := &Handler{DB: model.DB}
	twinsJSON, _ := json.Marshal([]tmdbTwin{
		{ID: 60855, MediaType: "tv", Title: "传奇卧底", Year: "2014"},
		{ID: 262280, MediaType: "tv", Title: "无名传奇", Year: "2026"},
	})
	recTwin := model.OrganizeRecord{
		Source: "Legends.S01/", SourceFid: "d1", SourceKind: "dir", Status: orgStatusAwaiting,
		TmdbID: 60855, MediaType: "tv", Title: "传奇卧底", Year: "2014",
		HoldTwin: true, TwinCandidates: string(twinsJSON),
	}
	recAI := model.OrganizeRecord{
		Source: "AI片/", SourceFid: "d2", SourceKind: "dir", Status: orgStatusAwaiting,
		TmdbID: 777, MediaType: "movie", Title: "AI片", Year: "2024", HoldAI: true,
	}
	recIgn := model.OrganizeRecord{
		Source: "忽略片.mkv", SourceFid: "f3", SourceKind: "file", Status: orgStatusAwaiting,
	}
	h.DB.Create(&recTwin)
	h.DB.Create(&recAI)
	h.DB.Create(&recIgn)

	// 1. TG 点选第 2 部同名候选 → 入队 confirm 且带 TmdbID=262280
	txt, edit := h.confirmTGCallback("tg:1", fmt.Sprintf("c:%d:p:tv:262280", recTwin.ID))
	if !edit || !strings.Contains(txt, "无名传奇 (2026)") || !strings.Contains(txt, "任务 #") {
		t.Fatalf("选同名候选回调结果不对: edit=%v txt=%s", edit, txt)
	}
	var job model.TaskJob
	if err := h.DB.Order("id DESC").First(&job).Error; err != nil {
		t.Fatalf("未生成队列任务: %v", err)
	}
	if job.Kind != "confirm" || job.Source != "tg" || decodeJobParams(&job).TmdbID != 262280 {
		t.Fatalf("任务参数不对: %+v params=%+v", job, decodeJobParams(&job))
	}

	// 2. TG 点「🔍 搜其他」→ 设置等待输入状态且不覆盖原消息
	txt, edit = h.confirmTGCallback("tg:1", fmt.Sprintf("c:%d:s", recAI.ID))
	if edit || !strings.Contains(txt, "请直接发送要搜索的片名") {
		t.Fatalf("搜索提示回调不对: edit=%v txt=%s", edit, txt)
	}
	if gotID, ok := confirmAskPeek("tg:1"); !ok || gotID != recAI.ID {
		t.Fatalf("应记录等待输入的记录 id=%d, got=%d ok=%v", recAI.ID, gotID, ok)
	}
	confirmAskDrop("tg:1")

	// 3. 文字指令「确认 <id> 是」确认 AI 待确认
	v, _ := h.confirmBotCommand("bot:u1", "u1", fmt.Sprintf("%d 是", recAI.ID), botIO{})
	if !strings.Contains(v.text(), "已提交确认入库") {
		t.Fatalf("文字确认失败: %s", v.text())
	}

	// 4. 文字指令「确认 <id> 忽略」忽略未识别待确认
	v, _ = h.confirmBotCommand("bot:u1", "u1", fmt.Sprintf("%d 忽略", recIgn.ID), botIO{})
	if !strings.Contains(v.text(), "已提交忽略") {
		t.Fatalf("文字忽略失败: %s", v.text())
	}

	// 5. 无参数列出待确认列表
	v, _ = h.confirmBotCommand("bot:u1", "u1", "", botIO{})
	if !strings.Contains(v.text(), fmt.Sprintf("#%d", recTwin.ID)) || !strings.Contains(v.text(), "同名待确认") {
		t.Fatalf("列表输出不对:\n%s", v.text())
	}
}

// 搜其他片名 / 指定 TMDB ID：支持待确认（入 confirm 队列）与未识别记录（入 redo 队列）
func TestConfirmBotSearchAndPick(t *testing.T) {
	newTestDB(t, "confirm_bot_search.db")
	h := &Handler{DB: model.DB}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/3") {
		case "/tv/262280":
			_, _ = w.Write([]byte(`{"id":262280,"name":"无名传奇","first_air_date":"2026-03-01","vote_average":8.2}`))
		case "/search/tv":
			_, _ = w.Write([]byte(`{"results":[{"id":262280,"name":"无名传奇","first_air_date":"2026-03-01","vote_average":8.2},{"id":60855,"name":"传奇卧底","first_air_date":"2014-08-13","vote_average":7.1}]}`))
		case "/search/movie":
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	h.DB.Create(&model.TmdbConfig{ApiKey: "test-key", ApiUrl: srv.URL})

	unrec := model.OrganizeRecord{
		Source: "Unknown.S01/", SourceFid: "d9", SourceKind: "dir", Status: "unrecognized",
		Files: marshalRecordFiles([]orgRecordFile{{Fid: "f9", Name: "E01.mkv", Kind: "video"}}),
	}
	h.DB.Create(&unrec)

	// 1. 直接指定 tv/262280：唯一命中直接入 redo 队列
	v := h.confirmBotSearch("bot:u2", unrec.ID, "tv/262280", "wecom", botIO{})
	if !strings.Contains(v.text(), "无名传奇 (2026)") || !strings.Contains(v.text(), "重新整理") {
		t.Fatalf("直接指定 TMDB ID 应立即提交重整: %s", v.text())
	}
	var job model.TaskJob
	h.DB.Order("id DESC").First(&job)
	if job.Kind != "redo" || decodeJobParams(&job).TmdbID != 262280 || job.Source != "wecom" {
		t.Fatalf("未识别记录应走 redo 任务: %+v params=%+v", job, decodeJobParams(&job))
	}

	// 2. 按片名搜索：挂入 botFlow，回复序号 2 选定《传奇卧底》
	v = h.confirmBotSearch("tg:99", unrec.ID, "Legends", "tg", botIO{})
	if !strings.Contains(v.text(), "无名传奇") || !strings.Contains(v.text(), "传奇卧底") || v.Token == "" {
		t.Fatalf("搜片名应返回候选列表: %s", v.text())
	}
	v2, ok := h.botAct("tg:99", "2", v.Token, botIO{})
	if !ok || !strings.Contains(v2.text(), "传奇卧底") || !strings.Contains(v2.text(), "任务 #") {
		t.Fatalf("选片回调应提交任务: ok=%v text=%s", ok, v2.text())
	}
}

// 待确认与带文件的未识别已走独立交互通知，普通汇总不再重复列它们
func TestOrgOutcomeNotifySkipsInteractiveConfirmRecords(t *testing.T) {
	now := time.Now()
	recs := []*model.OrganizeRecord{
		{ID: 1, Status: orgStatusAwaiting, SourceFid: "t1", Title: "传奇卧底", HoldTwin: true, Message: "同名"},
		{ID: 2, Status: orgStatusAwaiting, SourceFid: "a1", Title: "某片", HoldAI: true, Message: "AI"},
		{ID: 3, Status: orgStatusAwaiting, SourceFid: "m1", Title: "人工", Message: "等待人工确认"},
		{ID: 4, Status: "unrecognized", SourceFid: "u1", Source: "未知.mkv",
			Files: marshalRecordFiles([]orgRecordFile{{Fid: "u1", Name: "未知.mkv", Kind: "video"}})},
	}
	if got := orgOutcomeNotifyText(recs, now); got != "" {
		t.Fatalf("走交互通知的记录不该出现在普通汇总里: %s", got)
	}
}
