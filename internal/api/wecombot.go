package api

// ==================== 企业微信机器人（双向互动） ====================
//
// 回调地址：http://<公网IP>:6086/wecom/callback
//   GET  = 企业微信后台的 URL 验证（解密 echostr 回显）
//   POST = 用户发给应用的消息（AES 加密 XML）→ 指令路由 → 异步回复
// 指令：下载 <链接> / 状态 / 搜索 <片名> / 整理 / 同步 / 帮助

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// wecomCallbackCfg 从消息配置读取的回调三要素
type wecomCallbackCfg struct {
	Token   string
	AESKey  string
	CorpID  string
	Enabled bool
}

func loadWecomCallback() (*wecomCallbackCfg, error) {
	cfg, err := loadMessageConfig()
	if err != nil {
		return nil, err
	}
	cb := &wecomCallbackCfg{
		Token:   cfg.Wecom.Token,
		AESKey:  cfg.Wecom.EncodingAESKey,
		CorpID:  cfg.Wecom.CorpID,
		Enabled: cfg.Wecom.isEnabled(),
	}
	if cb.Token == "" || cb.AESKey == "" {
		return nil, fmt.Errorf("未配置 Token / EncodingAESKey（消息配置卡）")
	}
	return cb, nil
}

// WecomCallback GET=URL验证 POST=消息接收
func (h *Handler) WecomCallback(c *gin.Context) {
	cb, err := loadWecomCallback()
	if err != nil {
		c.String(http.StatusServiceUnavailable, "callback not configured")
		return
	}
	key, err := newWecomAESKey(cb.AESKey)
	if err != nil {
		c.String(http.StatusInternalServerError, "aes key invalid")
		return
	}

	if c.Request.Method == http.MethodGet {
		// URL 验证：验签后解密 echostr，回显明文
		msgSig := c.Query("msg_signature")
		timestamp, nonce, echostr := c.Query("timestamp"), c.Query("nonce"), c.Query("echostr")
		if wecomSign(cb.Token, timestamp, nonce, echostr) != msgSig {
			c.String(http.StatusForbidden, "sign mismatch")
			return
		}
		plain, derr := key.wecomDecrypt(echostr)
		if derr != nil {
			c.String(http.StatusBadRequest, "decrypt fail: %v", derr)
			return
		}
		c.String(http.StatusOK, string(plain))
		return
	}

	// POST：收消息
	body, _ := io.ReadAll(c.Request.Body)
	var env struct {
		XMLName    xml.Name `xml:"xml"`
		ToUserName string   `xml:"ToUserName"`
		Encrypt    string   `xml:"Encrypt"`
	}
	if xml.Unmarshal(body, &env) != nil || env.Encrypt == "" {
		c.String(http.StatusOK, "success") // 格式异常也回 success，防企业微信重试轰炸
		return
	}
	msgSig := c.Query("msg_signature")
	timestamp, nonce := c.Query("timestamp"), c.Query("nonce")
	if wecomSign(cb.Token, timestamp, nonce, env.Encrypt) != msgSig {
		// 用户反馈「发指令没反应」时，消息没进来和回复没发出去要分得清：收消息这一侧此前一行日志都没有
		log.Printf("[企微] ✗ 收到消息但签名不对，已丢弃：检查消息配置里的 Token 是否与企微后台「接收消息」一致")
		c.String(http.StatusForbidden, "sign mismatch")
		return
	}
	plainXML, derr := key.wecomDecrypt(env.Encrypt)
	if derr != nil {
		log.Printf("[企微] ✗ 收到消息但解密失败，已丢弃：检查 EncodingAESKey 与企业 ID（%v）", derr)
		c.String(http.StatusOK, "success")
		return
	}
	var msg struct {
		XMLName    xml.Name `xml:"xml"`
		ToUserName string   `xml:"ToUserName"` // 企业 corpid
		FromUser   string   `xml:"FromUserName"`
		MsgType    string   `xml:"MsgType"`
		Content    string   `xml:"Content"`
		Event      string   `xml:"Event"`
		EventKey   string   `xml:"EventKey"`
		CreateTime int64    `xml:"CreateTime"`
	}
	if xml.Unmarshal(plainXML, &msg) != nil {
		c.String(http.StatusOK, "success")
		return
	}

	// 5 秒内必须应答：指令异步执行 + 异步回复
	switch {
	case msg.MsgType == "text":
		log.Printf("[企微] ← %s：%s", msg.FromUser, truncateStr(strings.TrimSpace(msg.Content), 60))
		go h.wecomHandleCommand(msg.FromUser, strings.TrimSpace(msg.Content))
	case msg.MsgType == "event" && msg.Event == "click":
		// 聊天底栏菜单按钮（wecomMenuCreate 创建）→ key 即指令文本
		go h.wecomHandleCommand(msg.FromUser, strings.TrimSpace(msg.EventKey))
	}
	c.String(http.StatusOK, "success")
}

// wecomMenuCreate 创建应用聊天底栏菜单（企业微信自建应用的「自定义菜单」；
// 不创建则聊天框底部只有输入框，没有任何快捷按钮）。幂等：重复调用覆盖旧菜单。
// 菜单项：自动整理 / 增量同步 —— click 事件的 key 走既有指令路由。
func wecomMenuCreate(cfg WecomConfig) error {
	if !cfg.isEnabled() || cfg.CorpID == "" || cfg.Secret == "" || cfg.AgentID == "" {
		return fmt.Errorf("企业微信配置不完整（CorpID/Secret/AgentID）")
	}
	// 企业微信菜单为两级结构：一级最多 3 个，每个一级最多 5 个二级；
	// 二级不能再套子菜单（平台硬限制）。二级 click 按钮与一级一样
	// 通过 key 走指令路由，无需额外处理。
	type btn struct {
		Type      string `json:"type,omitempty"`
		Name      string `json:"name"`
		Key       string `json:"key,omitempty"`
		SubButton []btn  `json:"sub_button,omitempty"`
	}
	menu := map[string]interface{}{
		"button": []btn{
			{Name: "常用操作", SubButton: []btn{
				{Type: "click", Name: "立即整理", Key: "整理"},
				{Type: "click", Name: "增量同步", Key: "同步"},
				{Type: "click", Name: "任务状态", Key: "状态"},
			}},
			{Name: "插件功能", SubButton: []btn{
				{Type: "click", Name: "使用帮助", Key: "帮助"},
				{Type: "click", Name: "检查更新", Key: "检查更新"},
			}},
		},
	}
	payload, _ := json.Marshal(menu)

	token, err := wecomAccessToken(cfg)
	if err != nil {
		return err
	}
	createURL := fmt.Sprintf("%s/cgi-bin/menu/create?access_token=%s&agentid=%s",
		cfg.apiBase(), token, cfg.AgentID)
	req, err := http.NewRequest("POST", createURL, strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var r struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if json.Unmarshal(body, &r) != nil {
		return fmt.Errorf("响应非 JSON: %s", truncateStr(string(body), 120))
	}
	if r.ErrCode != 0 {
		return fmt.Errorf("%d %s", r.ErrCode, r.ErrMsg)
	}
	return nil
}

// WecomMenuAutoEnsure 启动时自动生成聊天底栏菜单（默认就生成，无需手动操作；
// 未启用企微或配置不全时静默跳过，稍后保存消息配置时也会重新生成）
func WecomMenuAutoEnsure() {
	time.Sleep(15 * time.Second) // 等网络/数据库就绪
	cfg, err := loadMessageConfig()
	if err != nil || !cfg.Wecom.isEnabled() || cfg.Wecom.CorpID == "" || cfg.Wecom.AgentID == "" {
		return
	}
	if err := wecomMenuCreate(cfg.Wecom); err != nil {
		log.Printf("[企微菜单] ○ 启动自动生成失败（保存消息配置时会重试）: %v", err)
	} else {
		log.Printf("[企微菜单] ✓ 底栏菜单已生成（自动整理 / 增量同步）")
	}
}

// wecomHandleCommand 指令路由（异步执行，结果用应用消息推回）
func (h *Handler) wecomHandleCommand(user, text string) {
	h.handleBotCommand(user, text, func(lines ...string) {
		// 企微只有纯文本：资源列表那两行的重点标记（botBold）在这里去掉
		NotifyMessage(kindBot, "", botPlain.Replace(strings.Join(lines, "\n")))
	})
}

// handleBotCommand 注入回复出口，避免私聊指令结果广播到其他通知渠道。
func (h *Handler) handleBotCommand(user, text string, reply func(...string)) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	lower := strings.ToLower(text)
	switch {
	case strings.HasPrefix(text, "下载"):
		h.botHandleDownload(user, strings.TrimPrefix(text, "下载"), reply)
		return
	case strings.HasPrefix(lower, "dl "):
		h.botHandleDownload(user, text[3:], reply)
		return
	case strings.HasPrefix(lower, "strm") && len(text) > 4 && strings.TrimSpace(text[4:5]) == "":
		h.botHandleShareAction(strings.TrimSpace(text[4:]), "strm", reply)
		return
	case strings.HasPrefix(lower, "/strm") && len(text) > 5 && strings.TrimSpace(text[5:6]) == "":
		h.botHandleShareAction(strings.TrimSpace(text[5:]), "strm", reply)
		return
	case strings.HasPrefix(lower, "生成strm") && len(strings.TrimSpace(text[len("生成strm"):])) > 0:
		h.botHandleShareAction(strings.TrimSpace(text[len("生成strm"):]), "strm", reply)
		return
	case strings.HasPrefix(text, "转存") && len(strings.TrimSpace(strings.TrimPrefix(text, "转存"))) > 0:
		h.botHandleShareAction(strings.TrimSpace(strings.TrimPrefix(text, "转存")), "transfer", reply)
		return
	}
	if links := botDownloadLinks(text); len(links) > 0 {
		h.botDownload(user, links, reply)
		return
	}
	// 刚发过 115 分享链接、按「每次问」等着回「转存」或「STRM」（sharestrmapi.go）
	if h.shareBotPick(user, lower, reply) {
		return
	}
	// 刚点过 / 发过「确认 <编号> 搜」，等待用户输入片名或 TMDB ID（orgconfirmbot.go）
	if recID, ok := confirmAskPeek("bot:" + user); ok {
		if lower == "取消" || lower == "cancel" || lower == "q" {
			confirmAskDrop("bot:" + user)
			reply("已取消搜索指定。")
			return
		}
		confirmAskDrop("bot:" + user)
		wecomShow(h.confirmBotSearch("bot:"+user, recID, text, "wecom", wecomFlowIO(reply)), reply)
		return
	}
	// 找资源会话里的操作（序号 / 0 择优 / n p 翻页 / b r k q）。没有会话时照常当指令处理
	if act, ok := botFlowAct(text); ok {
		if v, ok := h.botAct("bot:"+user, act, "", wecomFlowIO(reply)); ok {
			wecomShow(v, reply)
			return
		}
	}
	switch {
	case lower == "帮助" || lower == "help" || lower == "?":
		reply(
			"可用指令：",
			"直接发链接 — 同一条消息可发多条 115 分享、磁力或 ed2k，建议每行一条，提取码跟在对应链接后。磁力 / ed2k / HTTP 提交离线，115 分享按设置转存或生成 STRM（询问时回「转存」或「STRM」）；也可直接发「strm <链接>」或「转存 <链接>」跳过询问",
			"状态 — 任务状态 + 转存目录 + 离线任务",
			"搜索 <片名> — 找资源：观影 / 盘搜 / TG 频道 / 不太灵 / RE0 一起搜，TMDB 选片后回序号转存或离线（可连续挑多条；RE0 要花积分的会先问，回 y 确认、c 取消）",
			"观影 <片名> / 网盘 <片名> — 只搜观影 / 只搜网盘",
			"  资源列表里：0 自动择优，n / p 翻页，b 重新选片，r 重搜，q 退出",
			"整理 / 同步 — 手动触发整理、增量同步",
			"多份 — 同一集有几份文件、改名会重名时选择保留哪份（多份 <编号> <选择>）",
			"洗版 — 手动转存的不如库里的、停下来问的：洗版 <编号> 是（强制洗版）/ 否（不洗版）",
			"待确认 / 确认 — 整理待确认与未识别：确认 <编号> 是（入库）/ 1（选同名候选）/ 搜 片名 / tv/编号 / 忽略",
			"订阅 <片名> — 订阅：定时找缺的集，转存后自动入库（找资源的列表里回复 s 订阅这部）",
			"我的订阅 — 看进度；选一个后 a 立即搜索，e 改范围（全剧 / 第2季 / 追新），z 暂停 / 恢复，x 取消订阅",
			"PT签到 — 立即给 PT 站签到一轮，跑完回复汇总",
			"检查更新 — 看有没有新版本；有的话回「更新」下载新程序并重启（有任务在跑会先问一句）",
		)

	case lower == "状态" || lower == "status":
		running, name, since, progress := TaskStatus()
		lines := []string{}
		if running {
			lines = append(lines, fmt.Sprintf("▶ 任务运行中：%s（已 %s）", name, time.Since(since).Truncate(time.Second)))
			if progress != "" {
				lines = append(lines, "  进度："+progress)
			}
		} else {
			lines = append(lines, "○ 当前无任务运行")
		}
		if dirs := h.watchStagingDirs(); len(dirs) > 0 {
			// 115 目录查询加超时保护：网盘响应慢时不能拖住整个状态回复。每个库的转存文件夹各数一遍（orgconfigv2.go）
			type listRes struct {
				count int
				ok    bool
			}
			ch := make(chan listRes, 1)
			go func() {
				n := 0
				for _, d := range dirs {
					entries, _, lerr := d.ops.listEntries(d.cid, 0)
					if lerr != nil {
						ch <- listRes{}
						return
					}
					n += len(entries)
				}
				ch <- listRes{n, true}
			}()
			select {
			case r := <-ch:
				if r.ok {
					lines = append(lines, fmt.Sprintf("转存目录待处理：%d 个条目", r.count))
				}
			case <-time.After(5 * time.Second):
				lines = append(lines, "转存目录待处理：查询超时（115 响应慢）")
			}
		}
		if n := len(queuedJobs(h.DB)); n > 0 {
			lines = append(lines, fmt.Sprintf("任务队列：%d 个排队中", n))
		}
		if runs := recentFinishedJobs(5); len(runs) > 0 {
			lines = append(lines, "最近任务：")
			for _, r := range runs {
				mark := "✓"
				switch r.Status {
				case jobSuccess:
				case jobPartial:
					mark = "⚠"
				default:
					mark = "✗"
				}
				when, took := r.CreatedAt.Format("01-02 15:04:05"), ""
				if r.StartedAt != nil && r.FinishedAt != nil {
					took = r.FinishedAt.Sub(*r.StartedAt).Truncate(time.Second).String()
				}
				lines = append(lines, fmt.Sprintf("  %s %s %s（%s）", mark, r.Title, when, took))
			}
		}
		reply(lines...)

	case strings.HasPrefix(text, "搜索"), strings.HasPrefix(text, "找资源"), strings.HasPrefix(lower, "so "),
		strings.HasPrefix(text, "网盘"), strings.HasPrefix(lower, "wp "),
		strings.HasPrefix(text, "观影"), strings.HasPrefix(lower, "gy "):
		source, kw := wecomFindArgs(text)
		if kw == "" {
			reply("用法：搜索 <片名>（观影 <片名> / 网盘 <片名> 只搜一个来源），例如：搜索 蜘蛛侠")
			return
		}
		wecomShow(h.botFind("bot:"+user, source, kw, wecomFlowIO(reply)), reply)

	case lower == "我的订阅" || lower == "订阅列表" || lower == "subs":
		wecomShow(h.botSubsList("bot:"+user), reply)

	case strings.HasPrefix(text, "订阅"), strings.HasPrefix(lower, "sub "):
		kw := strings.TrimSpace(strings.TrimPrefix(text, "订阅"))
		if strings.HasPrefix(lower, "sub ") {
			kw = strings.TrimSpace(text[4:])
		}
		if kw == "" {
			reply("用法：订阅 <片名>，例如：订阅 三体；片名后加「全剧」「第2季」直接定范围；发「我的订阅」查看已有的订阅")
			return
		}
		wecomShow(h.botSubFind("bot:"+user, kw, wecomFlowIO(reply)), reply)

	case strings.HasPrefix(text, "洗版"):
		reply(h.washBotCommand(user, strings.TrimSpace(strings.TrimPrefix(text, "洗版")))...)

	case lower == "待确认" || lower == "confirm" || strings.HasPrefix(text, "确认") && lower != "确认更新":
		args := ""
		if strings.HasPrefix(text, "确认") {
			args = strings.TrimSpace(strings.TrimPrefix(text, "确认"))
		}
		v, _ := h.confirmBotCommand("bot:"+user, user, args, wecomFlowIO(reply))
		wecomShow(v, reply)

	case strings.HasPrefix(text, "多份"):
		reply(h.dupBotCommand(user, strings.TrimSpace(strings.TrimPrefix(text, "多份")))...)

	case lower == "pt签到" || lower == "ptsignin":
		h.botPtSignin(reply)

	case lower == "检查更新" || lower == "update":
		lines, target := botUpdateCheck()
		if target != "" {
			lines = append(lines, "", "回复「更新」升级到 "+target)
		}
		reply(lines...)

	case lower == "更新":
		lines, target := botUpdateCheck()
		if target == "" {
			reply(lines...)
			return
		}
		lines, ask := h.botUpdateRequest(target, "企微机器人", reply)
		if ask {
			lines = append(lines, "回复「确认更新」开始，不更新就不用理。")
		}
		reply(lines...)

	case lower == "确认更新":
		reply(botUpdateGo("", "企微机器人", reply)...)

	case lower == "alist" || lower == "清空115":
		reply("该插件功能开发中，敬请期待。")

	case lower == "整理":
		// 进任务队列：此前在这里抢锁、等不到就回一句「未开始」，用户只能过会儿再发一遍
		h.wecomEnqueue(jobSpec{Kind: "organize", Title: "机器人指令-整理", DedupeKey: "organize",
			Source: "wecom", Priority: jobPriorityManual}, "整理", reply)

	case lower == "同步":
		p := h.incrParamsFromConfig()
		h.wecomEnqueue(jobSpec{Kind: "incr", Title: "机器人指令-增量同步", DedupeKey: "incr",
			Source: "wecom", Priority: jobPriorityManual, Params: jobParams{Sync: &syncJobParams{
				Cid: p.Cid, LocalPath: p.LocalPath, VideoExt: p.VideoExt, ImageExt: p.ImageExt, DataExt: p.DataExt,
			}}}, "增量同步", reply)

	default:
		reply("未识别的指令。发送「帮助」查看可用指令。")
	}
}

var (
	// 115 官方复制文案会在 URL 前带「链接：」，消息通道也可能把它包成 Markdown 链接，
	// 所以不能再假定第一个空白字段就是 URL。
	reBot115ShareURL = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/[a-z0-9_-]+(?:\?[^#\s<>"'\[\](){}，。；;！!]+)?(?:#[a-z0-9]+)?`)
	reBotShareCode   = regexp.MustCompile(`(?i)(?:提取码|访问码|密码|口令)\s*[:：]?\s*([a-z0-9]{3,12})`)
)

// splitShareLink 从消息中拆出分享链接与提取码。
// 支持官方整段分享文案、Markdown 链接、URL 内嵌提取码以及链接后单独提取码。
func splitShareLink(msg string) (shareURL, code string) {
	loc := reBot115ShareURL.FindStringIndex(msg)
	if loc == nil {
		return "", ""
	}
	shareURL = msg[loc[0]:loc[1]]
	if m := reSharePass.FindStringSubmatch(shareURL); m != nil {
		return shareURL, m[1]
	}
	if m := reBotShareCode.FindStringSubmatch(msg); m != nil {
		return shareURL, m[1]
	}
	// 兼容「链接 ab12」这种没有标签的旧写法，只查 URL 后方，避免把文案里的其他单词当作提取码。
	for _, field := range strings.Fields(msg[loc[1]:]) {
		f := strings.TrimPrefix(strings.TrimPrefix(field, "提取码"), "密码")
		f = strings.Trim(f, "：:，, ")
		if len(f) >= 3 && len(f) <= 12 && isShareCode(f) {
			return shareURL, f
		}
	}
	return shareURL, ""
}

func isShareCode(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return len(s) > 0
}

// wecomFindArgs 找资源指令拆成来源与片名：搜索 / 找资源 / so 搜全部，观影 / gy 只搜观影，网盘 / wp 只搜盘搜
func wecomFindArgs(text string) (source, keyword string) {
	lower := strings.ToLower(text)
	for _, p := range []struct{ prefix, source string }{
		{"搜索", ""}, {"找资源", ""}, {"so ", ""}, {"观影", "gy"}, {"gy ", "gy"}, {"网盘", "pansou"}, {"wp ", "pansou"},
	} {
		if strings.HasPrefix(lower, p.prefix) {
			return p.source, strings.TrimSpace(text[len(p.prefix):])
		}
	}
	return "", strings.TrimSpace(text)
}

// wecomFlowIO 企微没法编辑已发的消息：搜索进度只报第一句，不然一次聚合搜索能刷五六条
func wecomFlowIO(reply func(...string)) botIO {
	var once sync.Once
	return botIO{say: reply, progress: func(s string) { once.Do(func() { reply("⏳ " + s) }) }}
}

// wecomShow 企微只有纯文本（选片页另发海报图文）：Refresh 这种「原地更新」直接略过
func wecomShow(v botView, reply func(...string)) {
	if len(v.Lines) == 0 || v.Refresh {
		return
	}
	if len(v.Cards) > 0 && NotifyMessageNews(v.Cards) {
		// 图文里已经有序号和片名，文字只留标题与操作提示
		reply(v.Lines[0], v.Hint)
		return
	}
	lines := v.Lines
	if v.Hint != "" {
		lines = append(lines, v.Hint)
	}
	reply(lines...)
}

// submitOfflineLink 提交离线下载（磁力/ed2k/HTTP 走 web lixian 接口）。
// source 是提交来源（机器人 / 观影…），整理记录上显示「经谁提交」。只有用户贴链接走这里，所以按手动提交打分享标记
func (h *Handler) submitOfflineLink(rawURL, source string) error {
	// 与网页同一个出口：目标按默认转存库（V2）/ 转存目录，别的账号的库用那个账号提交（xfertarget.go）
	if status, msg := h.offlineSubmitManual(rawURL, "", source, false); status != http.StatusOK {
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// wecomEnqueue 机器人指令入任务队列：先回「已加入队列第 N 位」，跑完再回结果
func (h *Handler) wecomEnqueue(spec jobSpec, what string, reply func(lines ...string)) {
	job, err := enqueueJob(h.DB, spec)
	if err != nil {
		reply("✗ " + what + "未能加入任务队列: " + err.Error())
		return
	}
	onJobDone(job.ID, func(j model.TaskJob) {
		switch j.Status {
		case jobSuccess:
			reply("✓ " + what + "完成：" + orDash(j.Message))
		case jobPartial:
			reply("⚠ " + what + "部分失败：" + orDash(j.Message))
		case jobCanceled:
			reply("○ " + what + "已取消：" + orDash(j.Message))
		default:
			reply("✗ " + what + "失败：" + orDash(j.Message))
		}
	})
	pos, _ := queuePosition(queuedJobs(h.DB), job.ID)
	if pos > 1 {
		reply(fmt.Sprintf("已加入任务队列（第 %d 位），完成后通知。", pos))
	} else {
		reply("已加入任务队列，完成后通知。")
	}
}
