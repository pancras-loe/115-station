package api

// ==================== 115 分享链接转存 ====================
//
// 流程（协议以 p115client 为准，字段与方法都踩过坑，改前先对一遍）：
//  1. 解析分享链接取 share_code
//  2. GET  webapi.115.com/share/snap    拿文件列表与分享标题（翻页收全）
//     —— 旧的 POST /share/info 恒返「开小差」、POST /share/snap 回 405，都已作废
//  3. POST webapi.115.com/share/receive 一次性转存（file_id 逗号分隔）
//     —— 这个是 POST，和上一步的 GET 不一样；用 GET 打会回
//        {"state":false,"error":"405 METHOD NOT ALLOWED","errNo":980005}
//
// 转存落到「转存目录」后由整理流水线接管（整理自带 STRM 落盘与刮削）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// ShareReceive 转存分享链接到接收文件夹
// POST /share/receive  body: {"url":"https://115.com/s/xxx", "code":"提取码", "target_cid":"可选，默认接收文件夹"}

// ==================== 分享接口镜像轮换 ====================
//
// 分享三接口（info/snap/sharepost）此前直连 webapi.115.com，被风控
// （"服务器开小差了"）时整个分享转存失败。与文件列表接口同款思路：
// 主域名被拒时轮换镜像域名重试（web.api / 115cdn / 115vod）。

var shareAPIOrigins = []string{
	"https://webapi.115.com",
	"http://web.api.115.com",
	"https://115cdn.com/webapi",
	"https://115vod.com/webapi",
}

// getShareAPI 分享接口 GET：请求失败或命中 115 风控响应（开小差/频繁）
// 时切换下一镜像，全部镜像用尽后返回最后一次结果
func getShareAPI(path string, query url.Values, cookie string, timeout time.Duration) ([]byte, error) {
	var lastBody []byte
	var lastErr error
	for _, origin := range shareAPIOrigins {
		body, err := httpGet115Full(origin+path, query, cookie, ua115Unified(), timeout, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if is115BusyResp(body) {
			lastBody = body
			log.Printf("[上传] ○ %s 命中风控（%s），切换镜像重试", path, share115ErrText(body))
			continue
		}
		return body, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return lastBody, nil
}

// postShareAPI 分享接口 POST 表单：镜像轮换与风控识别同 getShareAPI。
//
// /share/receive 只认 POST —— 用 GET 打会被回
// {"state":false,"error":"405 METHOD NOT ALLOWED","errNo":980005}，
// 且这个错误跟链接失效、提取码错完全长得不一样，排查时别往那边想。
// 协议以 p115client 的 share_receive 为准（POST + form）。
//
// 轮换是安全的：只有命中 is115BusyResp（开小差/稍后再试/频繁）才换下一个镜像，
// 那类响应代表请求被拒、没有真的执行，不会重复转存
func postShareAPI(path string, form url.Values, cookie, referer string, timeout time.Duration) ([]byte, error) {
	var lastBody []byte
	var lastErr error
	for _, origin := range shareAPIOrigins {
		body, err := httpPostForm115Ref(origin+path, form, cookie, referer, timeout)
		if err != nil {
			lastErr = err
			continue
		}
		if is115BusyResp(body) {
			lastBody = body
			log.Printf("[上传] ○ %s 命中风控（%s），切换镜像重试", path, share115ErrText(body))
			continue
		}
		return body, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return lastBody, nil
}

// shareReferer 分享页 Referer（115driver 的 BuildShareReferer 同款）
func shareReferer(shareCode, receiveCode string) string {
	return fmt.Sprintf("https://115cdn.com/s/%s?password=%s&", shareCode, receiveCode)
}

// errno115Busy 「操作过于频繁，请稍后再试。」：转存提交太密时 115 回这个（2026-10-14 现场）
const errno115Busy = 190044

// share115Fail 解出 115 失败响应里的错误文案与错误码（state=true 时 failed=false）。
// 115 常把中文转义成 \uXXXX，原文里直接找「频繁」找不到，必须先按 JSON 解码；
// 错误码字段 errno / errNo 两种写法都见过，值可能是数字也可能是字符串
func share115Fail(body []byte) (msg string, errno int, failed bool) {
	var r struct {
		State bool   `json:"state"`
		Error string `json:"error"`
		Msg   string `json:"msg"`
		Errno any    `json:"errno"`
		ErrNo any    `json:"errNo"`
	}
	if json.Unmarshal(body, &r) != nil {
		return truncateStr(string(body), 120), 0, true
	}
	if r.State {
		return "", 0, false
	}
	for _, v := range []any{r.Errno, r.ErrNo} {
		switch n := v.(type) {
		case float64:
			errno = int(n)
		case string:
			errno, _ = strconv.Atoi(n)
		}
		if errno != 0 {
			break
		}
	}
	return strings.TrimSpace(firstNonEmpty(r.Error, r.Msg)), errno, true
}

// is115BusyResp 识别 115 风控响应（state=false 且带"开小差/稍后再试/频繁"文案，或 190044）
func is115BusyResp(body []byte) bool {
	msg, errno, failed := share115Fail(body)
	if !failed {
		return false
	}
	return errno == errno115Busy ||
		strings.Contains(msg, "开小差") ||
		strings.Contains(msg, "稍后再试") ||
		strings.Contains(msg, "频繁")
}

// share115ErrText 给用户看的失败原因：115 的中文原话，没有原话才退回错误码
func share115ErrText(body []byte) string {
	msg, errno, _ := share115Fail(body)
	switch {
	case msg != "":
		return msg
	case errno != 0:
		return fmt.Sprintf("115 错误码 %d", errno)
	}
	return truncateStr(string(body), 120)
}

func (h *Handler) ShareReceive(c *gin.Context) {
	var req struct {
		URL      string `json:"url"`
		Code     string `json:"code"`
		Target   string `json:"target_cid"`
		Organize bool   `json:"organize"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.URL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写分享链接"})
		return
	}
	// 提取码允许为空：无密码分享可直接转存（与机器人通道一致），
	// 码错误时 115 会返回明确报错
	msg, success, fail, err := h.shareReceiveManual(req.URL, req.Code, req.Target, "web", req.Organize)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	if success == 0 && fail == 0 {
		c.JSON(http.StatusOK, gin.H{"message": "分享为空", "count": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": msg, "count": success, "failed": fail,
		"note": "转存成功，增量同步已自动触发（约 30 秒后完成 STRM 生成）"})
}

// shareReceiveCore 转存核心（HTTP 接口与企微机器人共用）：
// 解析分享码 → shareList 列根目录 → shareReceive 转存全部顶层条目；organize=true 时转存后触发整理+增量。
// source 是提交来源（web / 机器人 / 影巢…），只用于链接台账留痕
func (h *Handler) shareReceiveCore(shareURL, code, target, source string, organize bool) (msg string, success, fail int, err error) {
	return h.shareReceiveOpt(shareURL, code, target, source, organize, false)
}

// shareReceiveManual 用户自己贴的链接（链接转存页、机器人里贴链接）：转存成功后按开关打上「整理完分享到 RE0 / 癫影」的标记。
// 从资源站选的不走这里：发回原站没意义，把一个站付费解锁的链接搬到另一个站多半违反站规（shareout.go）
func (h *Handler) shareReceiveManual(shareURL, code, target, source string, organize bool) (msg string, success, fail int, err error) {
	return h.shareReceiveOpt(shareURL, code, target, source, organize, true)
}

func (h *Handler) shareReceiveOpt(shareURL, code, target, source string, organize, manual bool) (msg string, success, fail int, err error) {
	msg, success, fail, _, err = h.shareReceiveLinked(shareURL, code, target, source, organize, manual)
	return
}

// shareReceiveLinked 同 shareReceiveOpt，另返回登记的来源链接 id（提交时绑定 TMDB 用）
func (h *Handler) shareReceiveLinked(shareURL, code, target, source string, organize, manual bool) (msg string, success, fail int, linkID uint, err error) {
	shareCode := extractShareCode(shareURL)
	if shareCode == "" {
		return "", 0, 0, 0, fmt.Errorf("无法从链接解析分享码")
	}
	// 提取码允许为空：无提取码分享直接转存（影巢解锁的资源可能不带访问码）
	// 目标目录：参数优先，否则取分享同步配置的接收文件夹
	if target == "" {
		var err error
		if target, err = h.defaultXferTarget(); err != nil {
			return "", 0, 0, 0, err
		}
	}
	if target == "" {
		return "", 0, 0, 0, fmt.Errorf("未配置接收文件夹（分享同步卡）")
	}
	// 别的账号的库：目标是 a{账号}:{cid}，用那个账号的 Cookie 转存（xfertarget.go）
	acct, target := splitXferTarget(target)
	cookie, err := h.cookieOf(acct)
	if err != nil {
		return "", 0, 0, 0, err
	}
	req := struct {
		Organize bool
	}{organize}

	log.Printf("[上传] ▶ 分享转存开始: %s（提取码 %q）", truncateStr(shareURL, 70), code)

	// 1. 文件列表 + 分享信息（GET /share/snap，只看根这一层：转存顶层条目即整份分享）
	allItems, shareTitle, err := shareList(shareCode, code, "0", cookie)
	if err != nil {
		return "", 0, 0, 0, err
	}
	if len(allItems) == 0 {
		return "分享为空", 0, 0, 0, nil
	}
	log.Printf("[上传] ▣ 分享「%s」共 %d 项，开始转存...", shareTitle, len(allItems))

	// 2. 一次性转存到目标目录
	ids := make([]string, 0, len(allItems))
	for _, f := range allItems {
		ids = append(ids, f.ID)
	}
	if err := shareReceive(shareCode, code, ids, target, cookie); err != nil {
		return "", 0, 0, 0, err
	}
	success, fail = len(allItems), 0
	msg = fmt.Sprintf("「%s」转存完成: 成功 %d（共 %d 项）", shareTitle, success, len(allItems))
	log.Printf("[上传] %s", msg)

	// 来源链接：分享转存不产生 115 离线任务，产物就是 snap 列表里的顶层条目，
	// 转存后 115 保留原名 —— 整理时按名字认领，不用再问 115 一次
	names := make([]string, 0, len(allItems))
	for _, it := range allItems {
		if it.Name != "" {
			names = append(names, it.Name)
		}
	}
	linkID = dlLinkRecord(h, shareURL, "share", shareTitle, source, names)
	if manual {
		h.shareOutMark(linkID, code)
	}

	// 转存成功且开启自动整理 → 触发「整理+增量」
	if success > 0 && req.Organize {
		go h.triggerOrganizeAndSync()
	}
	return msg, success, fail, linkID, nil
}

// re115Share 115 分享链接（含 115cdn / anxia 新域名）；分享码可能带 - _
var re115Share = regexp.MustCompile(`(?:115\.com|115cdn\.com|anxia\.com)/s/([a-zA-Z0-9_-]+)`)

// reSharePass 分享链接内嵌提取码：?password=xxxx 或 #xxxx
var reSharePass = regexp.MustCompile(`(?:[?&]password=|#)([A-Za-z0-9]+)`)

// extractShareCode 从分享链接提取 share_code
func extractShareCode(raw string) string {
	if m := re115Share.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	return strings.TrimSpace(raw)
}

// is115ShareLink 判断链接是否为 115 分享（可自动转存的域）
func is115ShareLink(raw string) bool {
	return re115Share.MatchString(raw)
}

// ==================== 分享列目录与转存（转存核心与订阅共用） ====================

// shareEntry 分享里的一个条目
type shareEntry struct {
	ID    string // 转存时 file_id 传它：文件是 fid，目录是 cid
	Name  string
	Dir   string // 在分享里所在的目录路径（根为空），不含自己
	IsDir bool
	Size  int64
	Sha1  string
}

// path 在分享里的完整路径
func (e shareEntry) path() string {
	if e.Dir == "" {
		return e.Name
	}
	return e.Dir + "/" + e.Name
}

// shareEntryOf 解析 snap 列表里的一条。字段口径以 p115client tool/attr.py 的 normalize_attr 为准：
// fc=0 是目录（id 在 cid、父目录在 pid），文件 id 在 fid、父目录在 cid；没有 fc 时看有没有 sha / fid。
// 名字字段 115 在 n / fn / file_name / name 之间换过，都收；数字字段可能是数字也可能是字符串
func shareEntryOf(m map[string]any) shareEntry {
	str := func(k string) string {
		switch v := m[k].(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		case float64:
			return strconv.FormatInt(int64(v), 10)
		case bool:
			if v {
				return "1"
			}
			return "0"
		}
		return ""
	}
	e := shareEntry{
		Name: firstNonEmpty(str("n"), str("fn"), str("file_name"), str("name")),
		Sha1: firstNonEmpty(str("sha"), str("sha1")),
	}
	e.Size, _ = strconv.ParseInt(firstNonEmpty(str("s"), str("fs")), 10, 64)
	fid, cid := str("fid"), str("cid")
	switch {
	case str("fc") != "":
		e.IsDir = str("fc") == "0"
	case e.Sha1 != "":
		e.IsDir = false
	default:
		e.IsDir = fid == "" && cid != ""
	}
	if e.IsDir {
		e.ID = firstNonEmpty(cid, fid)
	} else {
		e.ID = firstNonEmpty(fid, cid)
	}
	return e
}

// shareList 列分享里某个目录的直接子项（翻页收全），顺带返回分享标题。
// 经 getShareAPI → httpGet115Full，走全局节流
func shareList(shareCode, receiveCode, cid, cookie string) ([]shareEntry, string, error) {
	var out []shareEntry
	title := ""
	for offset := 0; ; offset += 1150 {
		body, err := getShareAPI("/share/snap", url.Values{
			"share_code":   {shareCode},
			"receive_code": {receiveCode},
			"cid":          {cid},
			"offset":       {fmt.Sprint(offset)},
			"limit":        {"1150"},
			"asc":          {"1"},
			"fc_mix":       {"0"},
		}, cookie, 15*time.Second)
		if err != nil {
			return nil, "", fmt.Errorf("获取分享文件列表失败: %s", err.Error())
		}
		list, t, err := parseShareSnap(body)
		if err != nil {
			log.Printf("[上传] ✗ 文件列表获取失败: %s", truncateStr(string(body), 120))
			return nil, "", err
		}
		if title == "" {
			title = t
		}
		for _, m := range list {
			if e := shareEntryOf(m); e.ID != "" {
				out = append(out, e)
			}
		}
		if len(list) < 1150 {
			break // 最后一页
		}
	}
	return out, title, nil
}

// errShareGone 分享已取消 / 已过期 / 被屏蔽：永久失效，订阅不再重试这条
var errShareGone = errors.New("分享已失效")

// shareGoneErr 带上 115 给的状态与原因，errors.Is(err, errShareGone) 认它
type shareGoneErr struct {
	state  string // shareinfo.share_state 原值
	reason string // shareinfo.forbid_reason
}

func (e *shareGoneErr) Error() string {
	what := "分享已失效（状态 " + e.state + "）"
	switch e.state {
	case "4":
		what = "分享已取消"
	case "7":
		what = "分享已过期"
	}
	if e.reason != "" && !strings.Contains(what, e.reason) {
		what += "（115：" + e.reason + "）"
	}
	return "读取分享内容失败：" + what
}

func (e *shareGoneErr) Is(target error) bool { return target == errShareGone }

// parseShareSnap 解析 /share/snap 的一页：条目、分享标题，或失败原因。
// 失效的分享 115 照样回 state=true、文件也照样列得出来（2026-10-31 实测：已过期 share_state=7、
// forbid_reason「链接已过期」，已取消 share_state=4），只看 state 会一路走到 share/receive 才失败、
// 订阅还会反复重试。所以 shareinfo.share_state 有值且不是 1 就按失效报；没有这个字段的按正常
func parseShareSnap(body []byte) ([]map[string]any, string, error) {
	var snap struct {
		State bool   `json:"state"`
		Error string `json:"error"`
		Data  struct {
			List      []map[string]any `json:"list"`
			ShareInfo struct {
				ShareTitle   string `json:"share_title"`
				ShareState   any    `json:"share_state"`
				ForbidReason string `json:"forbid_reason"`
			} `json:"shareinfo"`
		} `json:"data"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if dec.Decode(&snap) != nil || !snap.State {
		if is115BusyResp(body) {
			return nil, "", fmt.Errorf("读取分享内容失败：115 提示「%s」，请过一会儿再试: %w", share115ErrText(body), errShareBusy)
		}
		return nil, "", fmt.Errorf("读取分享内容失败（链接失效或提取码错误）：%s", share115ErrText(body))
	}
	si := snap.Data.ShareInfo
	if st := strings.TrimSpace(fmt.Sprint(si.ShareState)); si.ShareState != nil && st != "" && st != "1" {
		return nil, "", &shareGoneErr{state: st, reason: strings.TrimSpace(si.ForbidReason)}
	}
	return snap.Data.List, si.ShareTitle, nil
}

// shareWalkMaxDepth 订阅列分享最多往下几层：剧名/Season 1/字幕/xx.ass 已经是三层
const shareWalkMaxDepth = 4

// errShareBusy 列分享时 115 回了风控（开小差 / 稍后再试 / 频繁）：整个列取停下，不接着列剩下的目录
var errShareBusy = errors.New("115 风控")

// errShareWalkStopped 列到一半用户点了停止
var errShareWalkStopped = errors.New("已停止")

// shareWalkOpts 列分享的范围与回调。MaxDirs / MaxDepth 为 0 = 不限（分享 STRM 要列全，订阅只看前面几层）
type shareWalkOpts struct {
	MaxDirs  int
	MaxDepth int
	// Stop 每列一个目录前问一次，真 = 停下返回 errShareWalkStopped
	Stop func() bool
	// Progress 每列完一个目录报一次：已列目录数、还排着的目录数、已见文件数
	Progress func(dirs, queued, files int)
}

// shareWalk 广度优先列整个分享，最多进 maxDirs 个目录、shareWalkMaxDepth 层（每个目录至少一次节流后的请求）。
// truncated = 还有目录没列（超了目录数或层数）：挑集时据此说明「没看全」
func shareWalk(shareCode, receiveCode, cookie string, maxDirs int) (entries []shareEntry, title string, truncated bool, err error) {
	return shareWalkOpt(shareCode, receiveCode, cookie, shareWalkOpts{MaxDirs: maxDirs, MaxDepth: shareWalkMaxDepth})
}

// shareWalkOpt 按 opt 列分享（分享 STRM 用：不限目录数与层数、可停、报进度）
func shareWalkOpt(shareCode, receiveCode, cookie string, opt shareWalkOpts) (entries []shareEntry, title string, truncated bool, err error) {
	return shareWalkCtl(func(cid string) ([]shareEntry, string, error) {
		return shareList(shareCode, receiveCode, cid, cookie)
	}, opt)
}

// shareWalkWith 可注入列目录函数的 shareWalk（测试用假分享树）
func shareWalkWith(list func(cid string) ([]shareEntry, string, error), maxDirs int) (entries []shareEntry, title string, truncated bool, err error) {
	return shareWalkCtl(list, shareWalkOpts{MaxDirs: maxDirs, MaxDepth: shareWalkMaxDepth})
}

// shareWalkCtl 广度优先列分享的本体。
// 碰到风控（errShareBusy）整个停下返回错误：剩下几百个目录接着打只会让风控更久，
// 也不能当「没看全」继续——分享 STRM 拿半份清单会把没列到的那些当成分享里没了
func shareWalkCtl(list func(cid string) ([]shareEntry, string, error), opt shareWalkOpts) (entries []shareEntry, title string, truncated bool, err error) {
	type node struct {
		cid, dir string
		depth    int
	}
	queue := []node{{cid: "0"}}
	listed, files := 0, 0
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if opt.MaxDirs > 0 && listed >= opt.MaxDirs {
			truncated = true
			break
		}
		if listed > 0 && opt.Stop != nil && opt.Stop() {
			return entries, title, true, errShareWalkStopped
		}
		items, t, err := list(n.cid)
		if err != nil {
			if listed == 0 || errors.Is(err, errShareBusy) {
				return nil, "", false, err
			}
			// 根列出来了、子目录失败：已有的照样能挑，算没看全
			log.Printf("[订阅] ○ 分享子目录「%s」列不出来: %v", n.dir, err)
			truncated = true
			continue
		}
		listed++
		if title == "" {
			title = t
		}
		for _, it := range items {
			it.Dir = n.dir
			entries = append(entries, it)
			if !it.IsDir {
				files++
				continue
			}
			if opt.MaxDepth > 0 && n.depth+1 >= opt.MaxDepth {
				truncated = true
				continue
			}
			queue = append(queue, node{cid: it.ID, dir: it.path(), depth: n.depth + 1})
		}
		if opt.Progress != nil {
			opt.Progress(listed, len(queue), files)
		}
	}
	return entries, title, truncated, nil
}

// shareReceiveBatch 一次 /share/receive 最多带多少个 file_id（上限未实测，保守分批）
const shareReceiveBatch = 500

// shareReceive 把分享里的若干条目（文件或目录，任意层级）转存到 target。
// POST webapi.115.com/share/receive，file_id 逗号分隔；列表端点是 GET、转存端点是 POST，
// 用 GET 打 receive 会拿到 "405 METHOD NOT ALLOWED"（errNo 980005）
func shareReceive(shareCode, receiveCode string, ids []string, target, cookie string) error {
	for i := 0; i < len(ids); i += shareReceiveBatch {
		end := min(i+shareReceiveBatch, len(ids))
		form := url.Values{
			"share_code":   {shareCode},
			"receive_code": {receiveCode},
			"file_id":      {strings.Join(ids[i:end], ",")},
			"cid":          {target},
		}
		var body []byte
		for attempt := 0; ; attempt++ {
			var err error
			body, err = postShareAPI("/share/receive", form, cookie, shareReferer(shareCode, receiveCode), 30*time.Second)
			if err != nil {
				return fmt.Errorf("转存提交失败: %s", err.Error())
			}
			// 连着提交几个分享时 115 回 190044「操作过于频繁」。postShareAPI 已按写间隔换镜像试过一轮，
			// 还是这样就是账号级的限频，换域名没用，只能歇一会儿整轮再来一次
			if attempt >= shareReceiveBusyRetries || !is115BusyResp(body) {
				break
			}
			log.Printf("[上传] ○ 转存被 115 限频（%s），%v 后重试", share115ErrText(body), shareReceiveBusyWait)
			time.Sleep(shareReceiveBusyWait)
		}
		if _, _, failed := share115Fail(body); failed {
			log.Printf("[上传] ✗ 转存被拒: %s", truncateStr(string(body), 120))
			if is115BusyResp(body) {
				return fmt.Errorf("115 拒绝转存：%s（已自动重试仍不行，多半是短时间内提交了好几个分享，过一两分钟再提交这个链接）", share115ErrText(body))
			}
			return fmt.Errorf("115 拒绝转存：%s", share115ErrText(body))
		}
	}
	return nil
}

// 转存限频时整轮重试的次数与间隔（变量：测试里改短）
var (
	shareReceiveBusyRetries = 1
	shareReceiveBusyWait    = 10 * time.Second
)

// shareReceivePicked 只转存分享里挑中的条目（订阅按集挑选用），并登记来源链接。
// names 是整理认领用的名字：订阅转进包装目录，传包装目录名；返回 DownloadLink.ID 供结算
func (h *Handler) shareReceivePicked(shareURL, code string, ids []string, target, title, source string, names []string) (uint, error) {
	shareCode := extractShareCode(shareURL)
	if shareCode == "" {
		return 0, fmt.Errorf("无法从链接解析分享码")
	}
	if len(ids) == 0 {
		return 0, fmt.Errorf("没有要转存的文件")
	}
	if target == "" {
		return 0, fmt.Errorf("没有转存目标目录")
	}
	cookie, err := h.get115Cookie()
	if err != nil {
		return 0, err
	}
	if err := shareReceive(shareCode, code, ids, target, cookie); err != nil {
		return 0, err
	}
	log.Printf("[上传] ✓ 分享「%s」转存 %d 个挑中的文件", title, len(ids))
	return dlLinkRecord(h, shareURL, "share", title, source, names), nil
}
