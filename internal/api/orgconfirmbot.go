package api

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
)

// ==================== 整理待确认 / 未识别：通知与机器人交互 ====================
//
// 除同集多份（orgdupbot.go）与洗版待确认（orgwashask.go）外，其余需要人工拍板的整理结果
// —— 同名待确认（HoldTwin）、AI 识别待确认（HoldAI）、普通待确认（awaiting）、未识别（unrecognized）——
// 同样支持在 TG 私聊直接点按钮，或在企微 / TG 私聊回复指令确认、选片、按片名或 TMDB ID 重搜。
//   - TG 按钮数据：
//       c:<id>:ok                  按暂定识别结果确认入库
//       c:<id>:p:<movie|tv>:<tid>  选定指定 TMDB 条目（同名候选）
//       c:<id>:s                   进入「发送片名或 TMDB ID 搜索」提示
//       c:<id>:i                   忽略（移到冗余）
//     认数据库里的记录，不靠内存会话，隔几个小时再点也有效。
//   - 搜索指定：输入片名或 TMDB ID / 链接后复用 searchTmdbManual（与网页 /tmdb/search 同一套解析排序）；
//     ID 唯一命中时直接提交，多个结果时挂入 botFlow（mode=confirm）分页点选。

const (
	botModeConfirm   = "confirm"
	confirmNoticeCap = 8 // 单轮整理最多单独推几条交互通知，超出改发一条汇总免得刷屏
	confirmTwinTGMax = 6 // TG 通知里最多放几个同名候选按钮
)

// confirmBotAsk 用户点了「搜其他 / 指定 ID」后等待其下一条文字输入（10 分钟过期）
type confirmAskEntry struct {
	recID uint
	at    time.Time
}

var confirmBotAsks = struct {
	sync.Mutex
	m map[string]confirmAskEntry
}{m: map[string]confirmAskEntry{}}

func confirmAskSet(key string, recID uint) {
	confirmBotAsks.Lock()
	defer confirmBotAsks.Unlock()
	for k, v := range confirmBotAsks.m {
		if time.Since(v.at) > botFlowTTL {
			delete(confirmBotAsks.m, k)
		}
	}
	confirmBotAsks.m[key] = confirmAskEntry{recID: recID, at: time.Now()}
}

func confirmAskPeek(key string) (uint, bool) {
	confirmBotAsks.Lock()
	defer confirmBotAsks.Unlock()
	v, ok := confirmBotAsks.m[key]
	if !ok {
		return 0, false
	}
	if time.Since(v.at) > botFlowTTL {
		delete(confirmBotAsks.m, key)
		return 0, false
	}
	return v.recID, true
}

func confirmAskDrop(key string) {
	confirmBotAsks.Lock()
	delete(confirmBotAsks.m, key)
	confirmBotAsks.Unlock()
}

// isConfirmBotRecord 哪些记录走「待确认 / 未识别」机器人交互
func isConfirmBotRecord(r *model.OrganizeRecord) bool {
	if r == nil || r.ID == 0 {
		return false
	}
	if r.Status == orgStatusAwaiting {
		return !r.HoldDup && !r.HoldWash
	}
	return r.Status == "unrecognized" && len(unmarshalRecordFiles(r.Files)) > 0
}

// confirmKindLabel 记录在列表 / 标题里的简短分类
func confirmKindLabel(r *model.OrganizeRecord) string {
	switch {
	case r.Status == "unrecognized":
		return "未识别"
	case r.HoldTwin:
		return "同名待确认"
	case r.HoldAI:
		return "AI 识别待确认"
	case r.TmdbID == 0:
		return "未识别待指定"
	default:
		return "整理待确认"
	}
}

// ---- 提交入队 ----

// submitConfirmBot 确认入库 / 改指定 / 未识别重新整理，网页与机器人共用同一套入队逻辑。
// pick 为 nil 或 TmdbID <= 0 表示按记录当前的暂定识别结果确认入库。
func (h *Handler) submitConfirmBot(rec *model.OrganizeRecord, pick *pickReq, source string) (model.TaskJob, string, error) {
	if rec.Status == orgStatusAwaiting {
		if rec.HoldDup {
			return model.TaskJob{}, "", errors.New("这一条是同集多份待选，请用「多份」处理")
		}
		if rec.HoldWash {
			return model.TaskJob{}, "", errors.New("这一条是洗版待确认，请用「洗版」处理")
		}
		var req pickReq
		if pick != nil && pick.TmdbID > 0 {
			if pick.MediaType != "movie" && pick.MediaType != "tv" {
				return model.TaskJob{}, "", errors.New("媒体类型只能是 movie 或 tv")
			}
			req = *pick
		} else if rec.TmdbID <= 0 {
			return model.TaskJob{}, "", errors.New("这一条没有识别出来，请先搜索并指定 TMDB 条目")
		}
		job, err := h.enqueueConfirm(rec, req)
		if err != nil {
			return model.TaskJob{}, "", err
		}
		if source != "" && source != "web" {
			h.DB.Model(&model.TaskJob{}).Where("id = ?", job.ID).Update("source", source)
		}
		target := strings.TrimSpace(rec.Title + " " + rec.Year)
		if req.TmdbID > 0 {
			target = pickLabel(req)
		}
		log.Printf("[整理] ▶ 机器人确认入库 #%d《%s》→ %s（%s）", rec.ID, shortTitle(rec.Source), target, firstNonEmpty(source, "bot"))
		return job, "确认入库", nil
	}
	if rec.Status == "unrecognized" {
		if pick == nil || pick.TmdbID <= 0 || (pick.MediaType != "movie" && pick.MediaType != "tv") {
			return model.TaskJob{}, "", errors.New("未识别记录需要指定 TMDB 条目后才能重新整理")
		}
		if err := redoPrecheck(rec); err != nil {
			return model.TaskJob{}, "", err
		}
		job, err := h.enqueueRedo(rec, *pick)
		if err != nil {
			return model.TaskJob{}, "", err
		}
		if source != "" && source != "web" {
			h.DB.Model(&model.TaskJob{}).Where("id = ?", job.ID).Update("source", source)
		}
		log.Printf("[整理] ▶ 机器人重新整理 #%d《%s》→ %s（%s）", rec.ID, shortTitle(rec.Source), pickLabel(*pick), firstNonEmpty(source, "bot"))
		return job, "重新整理", nil
	}
	return model.TaskJob{}, "", errors.New("这条记录已经处理过了")
}

// submitIgnoreBot 忽略一条待确认记录（移到冗余）
func (h *Handler) submitIgnoreBot(rec *model.OrganizeRecord, source string) (model.TaskJob, error) {
	if rec.Status != orgStatusAwaiting || rec.HoldDup || rec.HoldWash {
		return model.TaskJob{}, errors.New("这条记录当前不能忽略（可能已处理）")
	}
	src := firstNonEmpty(source, "bot")
	job, err := enqueueJob(h.DB, jobSpec{
		Kind:      "ignore",
		Title:     fmt.Sprintf("忽略《%s》", shortTitle(rec.Source)),
		DedupeKey: fmt.Sprintf("record:%d", rec.ID),
		Source:    src,
		Priority:  jobPriorityManual,
		Params:    jobParams{RecordIDs: []uint{rec.ID}},
	})
	if err == nil {
		log.Printf("[整理] ▶ 机器人忽略 #%d《%s》（%s）", rec.ID, shortTitle(rec.Source), src)
	}
	return job, err
}

func loadConfirmForBot(h *Handler, id uint) (*model.OrganizeRecord, error) {
	var rec model.OrganizeRecord
	if h.DB.First(&rec, id).Error != nil {
		return nil, errors.New("记录不存在")
	}
	if !isConfirmBotRecord(&rec) {
		if rec.Status == orgStatusAwaiting && rec.HoldDup {
			return nil, errors.New("这一条是同集多份待选，请用「多份」处理")
		}
		if rec.Status == orgStatusAwaiting && rec.HoldWash {
			return nil, errors.New("这一条是洗版待确认，请用「洗版」处理")
		}
		return nil, errors.New("这一条已经处理过了")
	}
	return &rec, nil
}

// ---- 通知文案与按钮 ----

func confirmNoticeLines(rec *model.OrganizeRecord) []string {
	head := "⏸ " + confirmKindLabel(rec)
	if rec.Status == "unrecognized" || rec.TmdbID == 0 {
		head = "❓ " + confirmKindLabel(rec)
	}
	if rec.Title != "" {
		t := rec.Title
		if rec.Year != "" {
			t += " (" + rec.Year + ")"
		}
		head += " · " + t
	} else {
		head += " · " + truncateStr(strings.TrimSuffix(rec.Source, "/"), 50)
	}
	lines := []string{
		head,
		fmt.Sprintf("记录 #%d · 原条目：%s", rec.ID, truncateStr(rec.Source, 100)),
	}
	if twins := parseTwinCandidates(rec.TwinCandidates); rec.HoldTwin && len(twins) > 0 {
		lines = append(lines, fmt.Sprintf("TMDB 上同名的有 %d 部，名字里没有能区分的年份，请选择是哪一部：", len(twins)))
		for i, t := range twins {
			mark := ""
			if i == 0 && t.ID == rec.TmdbID {
				mark = "（暂定）"
			}
			lines = append(lines, fmt.Sprintf("  %d. %s%s", i+1, t.label(), mark))
		}
		return lines
	}
	if rec.TmdbID > 0 {
		name := rec.Title
		if rec.Year != "" {
			name += " (" + rec.Year + ")"
		}
		kind := botTypeName(rec.MediaType)
		if kind != "" {
			kind = " [" + kind + "]"
		}
		lines = append(lines, fmt.Sprintf("识别结果：《%s》%s tmdb=%d", name, kind, rec.TmdbID))
		if rec.TargetDir != "" {
			lines = append(lines, "将入库到："+rec.TargetDir)
		}
		if rec.Message != "" && rec.Message != "识别完成，等待人工确认后入库" {
			lines = append(lines, "说明："+rec.Message)
		}
		return lines
	}
	if rec.Message != "" {
		lines = append(lines, "原因："+rec.Message)
	}
	return lines
}

func confirmTGButtons(rec *model.OrganizeRecord) [][]tgButton {
	var rows [][]tgButton
	if twins := parseTwinCandidates(rec.TwinCandidates); rec.HoldTwin && len(twins) > 0 {
		for i, t := range twins {
			if i >= confirmTwinTGMax {
				break
			}
			mt := t.MediaType
			if mt == "" {
				mt = firstNonEmpty(rec.MediaType, "tv")
			}
			label := fmt.Sprintf("%d. %s", i+1, t.Title)
			if t.Year != "" {
				label += " (" + t.Year + ")"
			}
			rows = append(rows, []tgButton{{
				Text: label,
				Data: fmt.Sprintf("c:%d:p:%s:%d", rec.ID, mt, t.ID),
			}})
		}
		rows = append(rows, []tgButton{
			{Text: "🔍 搜其他 / 指定 ID", Data: fmt.Sprintf("c:%d:s", rec.ID)},
			{Text: "忽略", Data: fmt.Sprintf("c:%d:i", rec.ID)},
		})
		return rows
	}
	if rec.Status == orgStatusAwaiting {
		if rec.TmdbID > 0 {
			rows = append(rows, []tgButton{
				{Text: "✅ 确认入库", Data: fmt.Sprintf("c:%d:ok", rec.ID)},
				{Text: "🔍 改指定", Data: fmt.Sprintf("c:%d:s", rec.ID)},
				{Text: "忽略", Data: fmt.Sprintf("c:%d:i", rec.ID)},
			})
		} else {
			rows = append(rows, []tgButton{
				{Text: "🔍 搜索 / 指定 TMDB", Data: fmt.Sprintf("c:%d:s", rec.ID)},
				{Text: "忽略", Data: fmt.Sprintf("c:%d:i", rec.ID)},
			})
		}
		return rows
	}
	// unrecognized（已在冗余目录，可搜 TMDB 重新整理捞回）
	return [][]tgButton{{
		{Text: "🔍 搜索 / 指定 TMDB 重整", Data: fmt.Sprintf("c:%d:s", rec.ID)},
	}}
}

func confirmCommandHelp(rec *model.OrganizeRecord) []string {
	ex := fmt.Sprintf("确认 %d", rec.ID)
	lines := []string{""}
	if twins := parseTwinCandidates(rec.TwinCandidates); rec.HoldTwin && len(twins) > 0 {
		lines = append(lines, fmt.Sprintf("回复「%s 1」~「%s %d」选择对应片目；", ex, ex, len(twins)))
		lines = append(lines, fmt.Sprintf("或回复「%s 搜 片名」/「%s tv/编号」指定其他条目，「%s 忽略」移到冗余。", ex, ex, ex))
		return lines
	}
	if rec.Status == orgStatusAwaiting {
		if rec.TmdbID > 0 {
			lines = append(lines, fmt.Sprintf("回复「%s 是」确认入库，「%s 搜 片名」或「%s tv/编号」改指定，「%s 忽略」移到冗余。", ex, ex, ex, ex))
		} else {
			lines = append(lines, fmt.Sprintf("回复「%s 搜 片名」或「%s tv/编号」指定条目入库，「%s 忽略」移到冗余。", ex, ex, ex))
		}
		return lines
	}
	lines = append(lines, fmt.Sprintf("回复「%s 搜 片名」或「%s tv/编号」指定条目重新整理。", ex, ex))
	return lines
}

// notifyConfirmBatch 一轮整理结束后，把需要人工确认 / 未识别的记录逐条推交互通知（按 orgOutcomeSeen 去重）。
func notifyConfirmBatch(recs []*model.OrganizeRecord, now time.Time) {
	var picked []*model.OrganizeRecord
	orgOutcomeSeen.Lock()
	for k, t := range orgOutcomeSeen.at {
		if now.Sub(t) > orgOutcomeQuiet {
			delete(orgOutcomeSeen.at, k)
		}
	}
	for _, r := range recs {
		if !isConfirmBotRecord(r) {
			continue
		}
		key := r.SourceFid + "|" + r.Status + "|" + r.Message
		if r.SourceFid != "" {
			if _, ok := orgOutcomeSeen.at[key]; ok {
				continue
			}
			orgOutcomeSeen.at[key] = now
		}
		picked = append(picked, r)
	}
	orgOutcomeSeen.Unlock()
	if len(picked) == 0 {
		return
	}
	limit := len(picked)
	if limit > confirmNoticeCap {
		limit = confirmNoticeCap
	}
	for _, r := range picked[:limit] {
		go notifyConfirmHold(r)
	}
	if len(picked) > confirmNoticeCap {
		rest := len(picked) - confirmNoticeCap
		go NotifyMessage(kindOrganize, "📋 整理待确认",
			fmt.Sprintf("本轮另有 %d 条待确认 / 未识别条目未逐条推送，发送「待确认」或到网页「任务中心 → 整理记录」处理。", rest))
	}
}

// notifyConfirmHold 单条待确认 / 未识别通知：TG 私聊带按钮，企微写回复指令，飞书 / QQ 指向网页。
func notifyConfirmHold(rec *model.OrganizeRecord) {
	if !isConfirmBotRecord(rec) {
		return
	}
	cfg, err := loadMessageConfig()
	if err != nil {
		return
	}
	body := confirmNoticeLines(rec)
	web := "到网页「任务中心 → 整理记录」处理。"
	if cfg.TG.isEnabled() && cfg.TG.Token != "" && cfg.TG.ChatID != "" {
		go func(tg TGConfig) {
			if id, err := strconv.ParseInt(strings.TrimSpace(tg.ChatID), 10, 64); err == nil && id > 0 {
				if err := tgDupSend(tg, id, strings.Join(body, "\n"), confirmTGButtons(rec)); err != nil {
					log.Printf("[通知] ✗ TG 待确认通知失败: %v", err)
				}
				return
			}
			_ = sendTelegramPlain(tg, strings.Join(append(append([]string(nil), body...), "", web), "\n"))
		}(cfg.TG)
	}
	if cfg.Wecom.isEnabled() && cfg.Wecom.CorpID != "" && cfg.Wecom.Secret != "" {
		go sendWecom(cfg.Wecom, strings.Join(append(append([]string(nil), body...), confirmCommandHelp(rec)...), "\n"))
	}
	sendExtraChannels(cfg, notifyMsg{
		Kind:    kindOrganize,
		Title:   body[0],
		Content: strings.Join(append(append([]string(nil), body[1:]...), "", web), "\n"),
	})
}

// ---- TG 按钮回调 ----

// confirmTGCallback 处理 TG 按钮「c:<id>:<action>」。
// edit=true 时原地编辑按钮所在的消息；edit=false 时另发一条提示（点「搜其他」保留原候选消息不覆盖）。
func (h *Handler) confirmTGCallback(flowKey, data string) (text string, edit bool) {
	parts := strings.Split(data, ":")
	if len(parts) < 3 {
		return "按钮已失效。", true
	}
	id64, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil {
		return "按钮已失效。", true
	}
	rec, err := loadConfirmForBot(h, uint(id64))
	if err != nil {
		return fmt.Sprintf("记录 #%d：%v。", id64, err), true
	}
	act := parts[2]
	lines := confirmNoticeLines(rec)
	switch act {
	case "ok":
		job, verb, err := h.submitConfirmBot(rec, nil, "tg")
		if err != nil {
			return strings.Join(append(lines, "", "✗ "+err.Error()), "\n"), true
		}
		return strings.Join(append(lines, "", fmt.Sprintf("✓ 已提交%s（任务 #%d），整理完另有通知。", verb, job.ID)), "\n"), true

	case "p":
		if len(parts) != 5 {
			return "按钮已失效。", true
		}
		mt := parts[3]
		tid, err := strconv.Atoi(parts[4])
		if err != nil || tid <= 0 || (mt != "movie" && mt != "tv") {
			return "按钮已失效。", true
		}
		label := fmt.Sprintf("%s/%d", mt, tid)
		for _, t := range parseTwinCandidates(rec.TwinCandidates) {
			if t.ID == tid {
				label = t.Title
				if t.Year != "" {
					label += " (" + t.Year + ")"
				}
				break
			}
		}
		job, verb, err := h.submitConfirmBot(rec, &pickReq{TmdbID: tid, MediaType: mt, Label: label}, "tg")
		if err != nil {
			return strings.Join(append(lines, "", "✗ "+err.Error()), "\n"), true
		}
		return strings.Join(append(lines, "", fmt.Sprintf("✓ 已选择《%s》，已加入任务队列%s（任务 #%d），整理完另有通知。", label, verb, job.ID)), "\n"), true

	case "i":
		job, err := h.submitIgnoreBot(rec, "tg")
		if err != nil {
			return strings.Join(append(lines, "", "✗ "+err.Error()), "\n"), true
		}
		return strings.Join(append(lines, "", fmt.Sprintf("✓ 已提交忽略（任务 #%d），将移到冗余目录。", job.ID)), "\n"), true

	case "s":
		confirmAskSet(flowKey, rec.ID)
		return fmt.Sprintf("🔍 记录 #%d（%s）：请直接发送要搜索的片名，或 TMDB ID / 链接（如 tv/262280、262280）；发送「取消」退出。",
			rec.ID, truncateStr(rec.Source, 60)), false
	}
	return "按钮已失效。", true
}

// ---- 搜索指定（共用 botFlow） ----

// confirmBotSearch 按片名或 TMDB ID 搜 TMDB，用于指定记录 recID 的条目。
// 若输入本身是明确的 TMDB ID 且仅命中 1 部，直接提交入队；否则挂入 botFlow 供用户点选。
func (h *Handler) confirmBotSearch(flowKey string, recID uint, query, source string, io botIO) botView {
	query = strings.TrimSpace(query)
	if query == "" {
		return botNote("请输入片名，或 TMDB ID / 链接（如 tv/262280）。")
	}
	rec, err := loadConfirmForBot(h, recID)
	if err != nil {
		return botNote(fmt.Sprintf("记录 #%d：%v。", recID, err))
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return botNote("TMDB 未配置：" + err.Error())
	}
	io.report("正在查询 TMDB「" + query + "」…")
	cands, hint, err := searchTmdbManual(tc, query)
	if err != nil {
		return botNote("TMDB 搜索失败：" + err.Error())
	}
	if len(cands) == 0 {
		msg := "TMDB 没找到「" + query + "」"
		if hint != "" {
			msg = hint
		}
		return botNote(msg + "，换个片名或直接发 TMDB ID 试试。")
	}
	plan := planTmdbSearch(query, loadReplaceRules())
	// 明确填了 TMDB ID / 链接且只命中 1 部：直接提交，不必再多点一次
	if plan.id != "" && len(cands) == 1 {
		c := cands[0]
		label := c.Title
		if c.Year != "" {
			label += " (" + c.Year + ")"
		}
		job, verb, err := h.submitConfirmBot(rec, &pickReq{TmdbID: c.ID, MediaType: c.MediaType, Label: label}, source)
		if err != nil {
			return botNote("✗ " + err.Error())
		}
		return botNote(fmt.Sprintf("✓ 记录 #%d 已指定《%s》[%s tmdb=%d]，已加入任务队列%s（任务 #%d），整理完另有通知。",
			rec.ID, label, botTypeName(c.MediaType), c.ID, verb, job.ID))
	}

	hits := make([]wecomTmdbHit, 0, min(len(cands), botMaxMedia))
	for _, c := range cands {
		hits = append(hits, wecomTmdbHit{
			ID: c.ID, Type: c.MediaType, Title: c.Title, Year: c.Year, Vote: c.Vote, Poster: c.Poster,
		})
		if len(hits) >= botMaxMedia {
			break
		}
	}
	f := &botFlow{
		token:        botNewToken(),
		keyword:      query,
		stage:        "media",
		mode:         botModeConfirm,
		confirmRecID: rec.ID,
		movies:       hits,
		at:           time.Now(),
	}
	botFlowPut(flowKey, f)
	return f.render()
}

// botConfirmPick 用户在 botFlow（mode=confirm）里选中了一部 TMDB 条目
func (h *Handler) botConfirmPick(key string, f *botFlow, m wecomTmdbHit) botView {
	botFlowDrop(key, f)
	rec, err := loadConfirmForBot(h, f.confirmRecID)
	if err != nil {
		return botNote(fmt.Sprintf("记录 #%d：%v。", f.confirmRecID, err))
	}
	label := m.Title
	if m.Year != "" {
		label += " (" + m.Year + ")"
	}
	source := "wecom"
	if strings.HasPrefix(key, "tg:") {
		source = "tg"
	}
	job, verb, err := h.submitConfirmBot(rec, &pickReq{TmdbID: m.ID, MediaType: m.Type, Label: label}, source)
	if err != nil {
		return botNote("✗ " + err.Error())
	}
	return botNote(fmt.Sprintf("✓ 记录 #%d 已指定《%s》[%s tmdb=%d]，已加入任务队列%s（任务 #%d），整理完另有通知。",
		rec.ID, label, botTypeName(m.Type), m.ID, verb, job.ID))
}

// ---- 文字指令：/confirm / 确认 / 待确认 ----

// confirmBotCommand 处理文字指令。返回的 buttons 仅在 TG 查看单条详情时非空。
func (h *Handler) confirmBotCommand(flowKey, user, args string, io botIO) (botView, [][]tgButton) {
	source := dupBotSource(user)
	fields := strings.Fields(args)
	if len(fields) == 0 {
		var recs []model.OrganizeRecord
		h.DB.Where("(status = ? AND hold_dup = ? AND hold_wash = ?) OR status = ?",
			orgStatusAwaiting, false, false, "unrecognized").
			Order("CASE WHEN status = 'awaiting' THEN 0 ELSE 1 END, id DESC").
			Limit(15).Find(&recs)
		var lines []string
		for i := range recs {
			if !isConfirmBotRecord(&recs[i]) {
				continue
			}
			r := &recs[i]
			name := truncateStr(strings.TrimSuffix(r.Source, "/"), 42)
			if r.Title != "" {
				name = r.Title
				if r.Year != "" {
					name += " (" + r.Year + ")"
				}
			}
			lines = append(lines, fmt.Sprintf("#%d [%s] %s", r.ID, confirmKindLabel(r), name))
			if len(lines) >= 10 {
				break
			}
		}
		if len(lines) == 0 {
			return botNote("没有待确认或未识别的记录。"), nil
		}
		lines = append([]string{"待确认 / 未识别记录："}, lines...)
		lines = append(lines, "",
			"回复「确认 <编号>」看详情；",
			"「确认 <编号> 是」确认入库，「确认 <编号> 1」选第 1 个同名候选，",
			"「确认 <编号> 搜 片名」或「确认 <编号> tv/编号」指定条目，「确认 <编号> 忽略」移到冗余。")
		return botNote(lines...), nil
	}

	id64, err := strconv.ParseUint(strings.TrimPrefix(fields[0], "#"), 10, 32)
	if err != nil {
		return botNote("用法：确认 <记录编号> [是 | 序号 | 搜 片名 | TMDB ID | 忽略]。发「待确认」列出等待处理的记录。"), nil
	}
	rec, err := loadConfirmForBot(h, uint(id64))
	if err != nil {
		return botNote(fmt.Sprintf("记录 #%d：%v。", id64, err)), nil
	}
	if len(fields) == 1 {
		lines := confirmNoticeLines(rec)
		if source == "tg" {
			return botNote(lines...), confirmTGButtons(rec)
		}
		return botNote(append(lines, confirmCommandHelp(rec)...)...), nil
	}

	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(args), fields[0]))
	arg1 := strings.ToLower(fields[1])
	switch arg1 {
	case "是", "确认", "入库", "ok", "y", "yes":
		job, verb, err := h.submitConfirmBot(rec, nil, source)
		if err != nil {
			return botNote("✗ " + err.Error()), nil
		}
		return botNote(fmt.Sprintf("✓ 记录 #%d 已提交%s（任务 #%d），整理完另有通知。", rec.ID, verb, job.ID)), nil

	case "忽略", "不要", "跳过", "ignore":
		job, err := h.submitIgnoreBot(rec, source)
		if err != nil {
			return botNote("✗ " + err.Error()), nil
		}
		return botNote(fmt.Sprintf("✓ 记录 #%d 已提交忽略（任务 #%d），将移到冗余目录。", rec.ID, job.ID)), nil

	case "搜", "搜索", "search", "s":
		q := strings.TrimSpace(strings.TrimPrefix(rest, fields[1]))
		if q == "" {
			confirmAskSet(flowKey, rec.ID)
			return botNote(fmt.Sprintf("🔍 记录 #%d：请直接发送要搜索的片名或 TMDB ID（发送「取消」退出）。", rec.ID)), nil
		}
		return h.confirmBotSearch(flowKey, rec.ID, q, source, io), nil
	}

	// 同名待确认：单数字且在同名候选范围内 → 直接选该候选
	if len(fields) == 2 && rec.HoldTwin {
		if twins := parseTwinCandidates(rec.TwinCandidates); len(twins) > 0 {
			if n, err := strconv.Atoi(fields[1]); err == nil && n >= 1 && n <= len(twins) {
				t := twins[n-1]
				mt := firstNonEmpty(t.MediaType, rec.MediaType, "tv")
				label := t.Title
				if t.Year != "" {
					label += " (" + t.Year + ")"
				}
				job, verb, err := h.submitConfirmBot(rec, &pickReq{TmdbID: t.ID, MediaType: mt, Label: label}, source)
				if err != nil {
					return botNote("✗ " + err.Error()), nil
				}
				return botNote(fmt.Sprintf("✓ 记录 #%d 已选择《%s》，已加入任务队列%s（任务 #%d），整理完另有通知。", rec.ID, label, verb, job.ID)), nil
			}
		}
	}

	// 其余参数直接当 TMDB ID / 链接 / 片名搜索
	return h.confirmBotSearch(flowKey, rec.ID, rest, source, io), nil
}
