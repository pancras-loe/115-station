package api

// AI 增强识别：TMDB 识别不出来时，让大模型从文件名里把标题/年份抠出来再搜一次。
//
// 对接的是 OpenAI 协议标准（POST {base}/v1/chat/completions，Bearer 鉴权，
// 取 choices[0].message.content），DeepSeek / 硅基流动 / Ollama / vLLM
// 这类兼容实现都能直接用。
//
// 这里的两个出口——界面上的「测试连接」与整理链路里的实际调用——必须走同一个
// aiChat：此前它们各自拼 URL（一个补 /v1/chat/completions、一个只补
// /chat/completions），结果是测试连接显示成功、真正识别时 404。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// aiSettingKey 配置存放的 Setting 键。名字是历史的（这张卡早年叫「GPT 识别」），
// 改键名只会让已填好的 API 密钥凭空消失，所以留着。
const aiSettingKey = "org-gpt"

// aiRecognizeCfg AI 增强识别配置
type aiRecognizeCfg struct {
	URL   string // 用户填的地址：可能是 base、带 /v1、或者整条 /v1/chat/completions
	Key   string // 可空——本地 Ollama / vLLM 通常不校验
	Model string

	// Provider VICETK：服务商预设（siliconflow / deepseek / openai_compat / 空=自定义）
	Provider string

	// ConfirmMode AI 判定出来的结果要不要等人工确认（见 aiHoldReason）：
	// off = 直接入库；auto = 分数低于 MinScore 才等确认；force = 一律等确认
	ConfirmMode string
	MinScore    int
}

// AI 判定结果的确认策略
const (
	aiConfirmOff   = "off"
	aiConfirmAuto  = "auto"
	aiConfirmForce = "force"

	aiDefaultMinScore = 80
)

var aiCfgCache struct {
	sync.Mutex
	val *aiRecognizeCfg
	at  time.Time
}

// loadAIRecognizeCfg 读配置（5 分钟缓存；没配全返回 nil = 关掉这层兜底）
func loadAIRecognizeCfg() *aiRecognizeCfg {
	aiCfgCache.Lock()
	defer aiCfgCache.Unlock()
	if aiCfgCache.val != nil && time.Since(aiCfgCache.at) < 5*time.Minute {
		return aiCfgCache.val
	}
	var cfg struct {
		Enabled     bool   `json:"enabled"`
		URL         string `json:"url"`
		Key         string `json:"key"`
		Model       string `json:"model"`
		Provider    string `json:"provider"` // VICETK: siliconflow / deepseek / openai_compat / 空
		ConfirmMode string `json:"confirm_mode"`
		MinScore    *int   `json:"min_score"` // 指针：区分「没填」（用默认 80）和「填了 0」
	}
	aiCfgCache.val = nil
	aiCfgCache.at = time.Now()
	v := settingValueCompat(aiSettingKey)
	if v == "" || json.Unmarshal([]byte(v), &cfg) != nil {
		return nil
	}
	// 开关关着就是关着——填好的地址/密钥留在配置里不动，随时能开回来
	if !cfg.Enabled {
		return nil
	}
	cfg.URL, cfg.Model = strings.TrimSpace(cfg.URL), strings.TrimSpace(cfg.Model)
	// 模型名不猜默认值：填了地址没填模型，猜一个只会换来一串 404，
	// 不如当成没配置，日志和界面都干净。
	if cfg.URL == "" || cfg.Model == "" {
		return nil
	}
	out := &aiRecognizeCfg{URL: cfg.URL, Key: strings.TrimSpace(cfg.Key), Model: cfg.Model,
		Provider: strings.TrimSpace(cfg.Provider),
		ConfirmMode: cfg.ConfirmMode, MinScore: aiDefaultMinScore}
	switch out.ConfirmMode {
	case aiConfirmOff, aiConfirmAuto, aiConfirmForce:
	default:
		out.ConfirmMode = aiConfirmAuto // 没选过就按分数：比「全都直接入库」稳，又不至于每条都要人点
	}
	if cfg.MinScore != nil {
		out.MinScore = min(max(*cfg.MinScore, 0), 100)
	}
	aiCfgCache.val = out
	return aiCfgCache.val
}

// savedAIKey 已保存的 API 密钥（不看开关、不走缓存，只给连通性测试回填掩码用）
func savedAIKey() string {
	var cfg struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal([]byte(settingValueCompat(aiSettingKey)), &cfg)
	return cfg.Key
}

// invalidateAICfgCache 配置保存后调用，免得 5 分钟 TTL 内改了还不生效
func invalidateAICfgCache() {
	aiCfgCache.Lock()
	aiCfgCache.val = nil
	aiCfgCache.Unlock()
	// VICETK：AI 配置变了，清掉之前「AI 未配置」记下的空翻译缓存退避。
	// 否则刚配好 AI，之前失败的角色名还得等 24h 退避过期才重译（见 roletranslate.go）。
	if model.DB != nil {
		model.DB.Where("zh_role = ''").Delete(&model.VicetkRoleMeta{})
	}
}

// aiVersionSegRe 路径末段是不是版本号（v1 / v1beta / v4 …）
var aiVersionSegRe = regexp.MustCompile(`(?i)^v\d+[a-z0-9.\-]*$`)

// aiChatEndpoint 把用户填的地址补成 chat/completions 端点。
//
// 规则和 OpenAI SDK 的 base_url 一致：**只追加 /chat/completions，不替用户猜 /v1**。
// /v1 是各家自己文档里给的 base_url 的一部分，不是协议要求的前缀——DeepSeek 官方给的
// base_url 就是 https://api.deepseek.com（接口在 /chat/completions），OpenAI 给的才是
// https://api.openai.com/v1。替用户插一段只会把前者请求到别的路径上去。
//
//	https://api.deepseek.com                    → https://api.deepseek.com/chat/completions
//	https://api.openai.com/v1                   → https://api.openai.com/v1/chat/completions
//	http://127.0.0.1:11434/v1/chat/completions  → 原样
//	api.deepseek.com                            → https://api.deepseek.com/chat/completions
//
// 地址非法返回空串。
func aiChatEndpoint(raw string) string {
	u := aiParseBase(raw)
	if u == nil {
		return ""
	}
	// 已经是完整端点（含 Azure 那种带 ?api-version= 的）就不动
	if !strings.HasSuffix(u.Path, "/chat/completions") {
		u.Path += "/chat/completions"
	}
	return u.String()
}

// aiChatEndpointV1 带 /v1 的备选端点。用户把 OpenAI 这类服务商的 base_url 少写了 /v1 时，
// aiChatEndpoint 那条会 404，拿这条再试一次。地址里已经有版本段、或已经是完整端点时
// 返回空串（没有第二条可试）。
func aiChatEndpointV1(raw string) string {
	u := aiParseBase(raw)
	if u == nil || strings.HasSuffix(u.Path, "/chat/completions") {
		return ""
	}
	if u.Path != "" && aiVersionSegRe.MatchString(path.Base(u.Path)) {
		return ""
	}
	u.Path += "/v1/chat/completions"
	return u.String()
}

// aiParseBase 规范化用户填的地址：没写协议头按 https 补、去尾斜杠；非法返回 nil
func aiParseBase(raw string) *url.URL {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u
}

// aiChat 发一次 chat/completions，返回首条回复文本
func aiChat(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, error) {
	reply, _, err := aiChatResolve(cfg, messages, maxTokens, timeout)
	return reply, err
}

// aiChatResolve 同 aiChat，额外返回实际请求的端点（测试连接把它回显给用户）。
// maxTokens <= 0 表示不限制。走全局代理——模型接口和 TMDB 共用一份代理配置。
func aiChatResolve(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, string, error) {
	endpoint := aiChatEndpoint(cfg.URL)
	if endpoint == "" {
		return "", "", fmt.Errorf("API 地址无效：%s", cfg.URL)
	}
	client := &http.Client{Timeout: timeout}
	if pu := getProxyURL(); pu != "" {
		if p, err := parseProxyURL(pu); err == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
	reply, status, err := aiChatPost(client, endpoint, cfg, messages, maxTokens)
	// 404：多半是服务商把接口挂在 /v1 下、用户却只填了域名（OpenAI 官方就是这样）。
	// 换带 /v1 的那条再试一次，成功就把这条报回去，用户照着把地址补全即可。
	if status == http.StatusNotFound {
		if alt := aiChatEndpointV1(cfg.URL); alt != "" {
			if r, _, e := aiChatPost(client, alt, cfg, messages, maxTokens); e == nil {
				return r, alt, nil
			}
		}
	}
	return reply, endpoint, err
}

// aiChatPost 向指定端点发一次请求；第二个返回值是 HTTP 状态码（网络层失败为 0）
func aiChatPost(client *http.Client, endpoint string, cfg aiRecognizeCfg, messages []map[string]string, maxTokens int) (string, int, error) {
	// 第一次带上 temperature/max_tokens；被模型拒收时去掉这两项重试一次——
	// OpenAI o 系列这类推理模型只认 max_completion_tokens，temperature 也只能是默认值。
	var lastErr error
	var lastStatus int
	for attempt := 0; attempt < 2; attempt++ {
		payload := map[string]any{"model": cfg.Model, "messages": messages}
		if attempt == 0 {
			payload["temperature"] = 0
			if maxTokens > 0 {
				payload["max_tokens"] = maxTokens
			}
		}
		b, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(b))
		if err != nil {
			return "", 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		if cfg.Key != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.Key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, fmt.Errorf("连接失败：%v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		lastStatus = resp.StatusCode

		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d：%s", resp.StatusCode, truncateStr(strings.TrimSpace(string(body)), 200))
			if attempt == 0 && resp.StatusCode == http.StatusBadRequest && aiParamRejected(body) {
				continue
			}
			return "", lastStatus, lastErr
		}
		var r struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &r) != nil || len(r.Choices) == 0 {
			// 200 但不是 OpenAI 协议的形状：多半是地址填成了网关首页/文档页
			return "", lastStatus, fmt.Errorf("响应不是 OpenAI 协议格式：%s", truncateStr(strings.TrimSpace(string(body)), 200))
		}
		return r.Choices[0].Message.Content, lastStatus, nil
	}
	return "", lastStatus, lastErr
}

// aiParamRejected 400 的原因是不是 temperature/max_tokens 不被支持
func aiParamRejected(body []byte) bool {
	s := strings.ToLower(string(body))
	return strings.Contains(s, "max_tokens") || strings.Contains(s, "temperature")
}

// ==================== 文件名 → 片名 / 年份 / 类型 / 季集 ====================

// aiTitleGuess 大模型对一个文件的判断
type aiTitleGuess struct {
	Title         string `json:"title"`          // 中文片名（没有中文名就是原名）
	OriginalTitle string `json:"original_title"` // 原始语言片名或英文名
	Year          string `json:"year"`
	Type          string `json:"type"` // movie / tv，拿不准为空
	Season        int    `json:"season"`
	Episode       int    `json:"episode"`
	Confidence    int    `json:"confidence"` // 模型自评 0-100，没给为 0
}

var aiYearRe = regexp.MustCompile(`^(19|20)\d{2}$`)

// aiContext 给模型看的上下文：原始文件名、所在各级目录（由近及远）、解析器提取出的片名。
// 此前只给解析后的片名 —— 解析器截错的地方模型也看不到，目录名里的信息更是完全拿不到
func aiContext(p *ParsedName) string {
	var b strings.Builder
	src := p.Source
	if src == "" {
		src = p.Title
	}
	fmt.Fprintf(&b, "文件名：%s\n", src)
	if len(p.Context) > 0 {
		fmt.Fprintf(&b, "所在目录（由近及远）：%s\n", strings.Join(p.Context, " / "))
	}
	if p.Title != "" && p.Title != src {
		fmt.Fprintf(&b, "解析器提取的片名：%s\n", p.Title)
	}
	return b.String()
}

// aiGuessTitle 让模型判断这是哪部作品；拿不到可信结果返回 nil
func aiGuessTitle(cfg *aiRecognizeCfg, p *ParsedName) *aiTitleGuess {
	if cfg == nil || p == nil || (p.Source == "" && p.Title == "") {
		return nil
	}
	content, err := aiChat(*cfg, []map[string]string{
		{"role": "system", "content": `你是影视文件识别助手。根据文件名和所在目录判断这是哪部电影或剧集。` +
			`只输出一个 JSON 对象，不要其他内容：` +
			`{"title":"中文片名，没有中文名就写原名","original_title":"原始语言片名或英文名","year":"首映或首播年份，不确定就留空",` +
			`"type":"movie 或 tv","season":季号数字（电影或不确定填 0）,"episode":集号数字（不确定填 0）,"confidence":0 到 100 的把握程度}`},
		{"role": "user", "content": aiContext(p)},
	}, 400, 30*time.Second)
	if err != nil {
		log.Printf("[AI识别] ✗ %v", err)
		return nil
	}
	obj := aiJSONObject(content)
	if obj == "" {
		log.Printf("[AI识别] ○ 回复里没有 JSON：%s", truncateStr(strings.TrimSpace(content), 100))
		return nil
	}
	var out aiTitleGuess
	if json.Unmarshal([]byte(obj), &out) != nil {
		// 季集号有的模型写成字符串 "2"，整条解析失败不值得：退回只要片名年份
		var loose struct {
			Title         string `json:"title"`
			OriginalTitle string `json:"original_title"`
			Year          string `json:"year"`
			Type          string `json:"type"`
		}
		if json.Unmarshal([]byte(obj), &loose) != nil {
			return nil
		}
		out = aiTitleGuess{Title: loose.Title, OriginalTitle: loose.OriginalTitle, Year: loose.Year, Type: loose.Type}
	}
	out.Title = strings.TrimSpace(out.Title)
	out.OriginalTitle = strings.TrimSpace(out.OriginalTitle)
	out.Year = strings.TrimSpace(out.Year)
	if out.Title == "" {
		out.Title, out.OriginalTitle = out.OriginalTitle, ""
	}
	if out.Title == "" {
		return nil
	}
	// 年份直接喂给 TMDB 搜索，"未知"/"1990s" 这种只会把结果搜没
	if !aiYearRe.MatchString(out.Year) {
		out.Year = ""
	}
	out.Type = strings.ToLower(strings.TrimSpace(out.Type))
	if out.Type != "movie" && out.Type != "tv" {
		out.Type = ""
	}
	if out.Season < 0 || out.Season > 99 {
		out.Season = 0
	}
	if out.Episode < 0 || out.Episode > 9999 {
		out.Episode = 0
	}
	out.Confidence = min(max(out.Confidence, 0), 100)
	return &out
}

// ==================== 从 TMDB 候选里选 ====================

// aiCandidate 交给模型挑的一条 TMDB 候选
type aiCandidate struct {
	Kind string // movie / tv
	C    tmdbCand
}

// aiPickCandidate 让模型从候选里选出这个文件对应的那一条。
// 返回候选下标（-1 = 都不是）、模型自评把握度、一句理由。
//
// 比「让模型写片名再去搜」可靠：只能从 TMDB 真实存在的条目里选，编不出不存在的片子；
// 判断「这个文件是不是这部片」也比凭空想出 TMDB 上的准确写法容易
func aiPickCandidate(cfg *aiRecognizeCfg, p *ParsedName, cands []aiCandidate) (int, int, string) {
	if cfg == nil || len(cands) == 0 {
		return -1, 0, ""
	}
	var b strings.Builder
	b.WriteString(aiContext(p))
	b.WriteString("\nTMDB 候选：\n")
	for i, c := range cands {
		kind := "电影"
		if c.Kind == "tv" {
			kind = "剧集"
		}
		name := c.C.Title
		if c.C.Original != "" && c.C.Original != c.C.Title {
			name += " / " + c.C.Original
		}
		fmt.Fprintf(&b, "%d. [%s] %s (%s)", i+1, kind, name, orDash(c.C.year()))
		if ov := strings.TrimSpace(c.C.Overview); ov != "" {
			fmt.Fprintf(&b, " — %s", truncateStr(ov, 60))
		}
		b.WriteString("\n")
	}
	content, err := aiChat(*cfg, []map[string]string{
		{"role": "system", "content": `你是影视文件识别助手。下面给出一个文件和 TMDB 搜到的候选条目，判断文件对应哪一个。` +
			`只输出一个 JSON 对象，不要其他内容：{"pick":候选编号（都不是就填 0）,"confidence":0 到 100 的把握程度,"reason":"一句话理由"}。` +
			`拿不准就填 0，不要硬选。`},
		{"role": "user", "content": b.String()},
	}, 300, 30*time.Second)
	if err != nil {
		log.Printf("[AI识别] ✗ %v", err)
		return -1, 0, ""
	}
	obj := aiJSONObject(content)
	var out struct {
		Pick       int    `json:"pick"`
		Confidence int    `json:"confidence"`
		Reason     string `json:"reason"`
	}
	if obj == "" || json.Unmarshal([]byte(obj), &out) != nil {
		log.Printf("[AI识别] ○ 候选判断的回复看不懂：%s", truncateStr(strings.TrimSpace(content), 100))
		return -1, 0, ""
	}
	if out.Pick < 1 || out.Pick > len(cands) {
		return -1, 0, strings.TrimSpace(out.Reason)
	}
	return out.Pick - 1, min(max(out.Confidence, 0), 100), strings.TrimSpace(out.Reason)
}

// aiJSONObject 从回复里抠出 JSON 对象：推理模型的 <think> 段、Markdown 代码围栏、
// 以及 JSON 前后的客套话都要能剥掉。
func aiJSONObject(s string) string {
	if i := strings.LastIndex(s, "</think>"); i >= 0 {
		s = s[i+len("</think>"):]
	}
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if j := strings.Index(rest, "```"); j >= 0 {
			s = rest[:j]
		}
	}
	a, b := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if a < 0 || b <= a {
		return ""
	}
	return s[a : b+1]
}

// ==================== 连通性测试 ====================

// vicetkAiTestName / vicetkAiTestSentence 测试样本：刻意选翻译容易出错的
// 人名与句子——人名是爱尔兰语（音译极容易错），句子塞了多个约定俗成译名的专有名词。
// vicetkAiTestNameWant / vicetkAiTestSentenceWant 是标准译法，随测试结果一起返回，
// 前端拿来对照判断模型翻译对不对（人名精确比对，句子因合理变体多只作参照）。
const vicetkAiTestName = "Saoirse Ronan"
const vicetkAiTestNameWant = "西尔莎·罗南"
const vicetkAiTestSentence = "Leonardo DiCaprio starred in Titanic and Inception before finally winning an Oscar for The Revenant."
const vicetkAiTestSentenceWant = "莱昂纳多·迪卡普里奥曾主演《泰坦尼克号》和《盗梦空间》，最终凭借《荒野猎人》赢得奥斯卡奖。"

// TestAIConnection 测试 AI 增强识别的模型接口：用「翻译人名 + 翻译句子」当测试内容，
// 既能验连通性，又能直接看出模型的翻译质量。
// POST /config/test-ai  body: {"url":"...","key":"...","model":"..."}
func (h *Handler) TestAIConnection(c *gin.Context) {
	var req struct {
		URL   string `json:"url"`
		Key   string `json:"key"`
		Model string `json:"model"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.URL) == "" || strings.TrimSpace(req.Model) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写 API 地址和模型名称"})
		return
	}
	if aiChatEndpoint(req.URL) == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "API 地址无效：" + req.URL})
		return
	}
	// 页面加载时 GET /config/setting 把密钥脱敏成掩码，用户没改就点测试，
	// 发来的是掩码本身 —— 换成已保存的密钥（与 TestEmbyConnection 同口径）。
	// 不走 loadAIRecognizeCfg：开关关着时它返回 nil，可关着也要能测
	if strings.TrimSpace(req.Key) == settingMask {
		req.Key = savedAIKey()
	}
	cfg := aiRecognizeCfg{URL: req.URL, Key: strings.TrimSpace(req.Key), Model: strings.TrimSpace(req.Model)}
	log.Printf("  ➜ [AI测试] 收到连接测试：model=%s url=%s key=%s", cfg.Model, cfg.URL, vicetkKeyPreview(cfg.Key))

	start := time.Now()
	// 人名 + 句子两条翻译请求并行发：串行实测 11s+（慢模型），并行压到 ~6s
	type trResult struct {
		reply    string
		endpoint string
		err      error
	}
	nameCh, sentenceCh := make(chan trResult, 1), make(chan trResult, 1)
	go func() {
		r, ep, err := vicetkTestTranslate(cfg, "把下面这个影视演员名翻译成简体中文，只输出翻译结果，不要解释。", vicetkAiTestName)
		nameCh <- trResult{r, ep, err}
	}()
	go func() {
		r, ep, err := vicetkTestTranslate(cfg, "把下面这句英文影视简介翻译成简体中文，只输出翻译结果，不要解释。", vicetkAiTestSentence)
		sentenceCh <- trResult{r, ep, err}
	}()
	nameR, sentenceR := <-nameCh, <-sentenceCh
	latency := time.Since(start).Milliseconds()

	endpoint := nameR.endpoint
	if endpoint == "" {
		endpoint = sentenceR.endpoint
	}

	// 两条任一失败 → 报错（带上真实请求地址）。
	// 人名成功、句子单独失败（超时/拒翻）时不算整体失败：仍返回人名结果 + 句子标注失败，
	// 让前端至少展示一半结果，而不是整块空白。
	if nameR.err != nil {
		log.Printf("  ➜ [AI测试] ✗ 连接失败：%v", nameR.err)
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": nameR.err.Error(), "endpoint": nameR.endpoint, "latency_ms": latency})
		return
	}
	log.Printf("  ➜ [AI测试] ✓ 连接成功（%dms）：%s → %s", latency, vicetkAiTestName, strings.TrimSpace(nameR.reply))
	if sentenceR.err != nil {
		log.Printf("  ➜ [AI测试] ○ 句子翻译失败（人名已成功）：%v", sentenceR.err)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"latency_ms":      latency,
		"endpoint":        endpoint,
		"name":            vicetkAiTestName,
		"name_want":       vicetkAiTestNameWant,
		"name_result":     truncateStr(strings.TrimSpace(nameR.reply), 120),
		"sentence":        vicetkAiTestSentence,
		"sentence_want":   vicetkAiTestSentenceWant,
		"sentence_result": truncateStr(strings.TrimSpace(sentenceR.reply), 200),
	})
}

// vicetkKeyPreview 密钥预览（前 6 位 + 长度，不落日志明文）
func vicetkKeyPreview(k string) string {
	if k == "" {
		return "（空）"
	}
	if len(k) <= 6 {
		return "长度" + fmt.Sprint(len(k))
	}
	return k[:6] + "…(len " + fmt.Sprint(len(k)) + ")"
}

// vicetkTestTranslate 发一条翻译请求，返回译文 + 实际请求地址 + 错误
func vicetkTestTranslate(cfg aiRecognizeCfg, instruction, text string) (string, string, error) {
	messages := []map[string]string{
		{"role": "system", "content": "你是影视元数据翻译助手。"},
		{"role": "user", "content": instruction + "\n\n" + text},
	}
	reply, endpoint, err := aiChatResolve(cfg, messages, 256, 20*time.Second)
	if err != nil {
		return "", endpoint, err
	}
	return reply, endpoint, nil
}

// ---- VICETK：AI 服务商预设（2026-11-26）----

// aiProviderBases 服务商 → base_url（含 /v1）。openai_compat 走用户自填 URL。
var aiProviderBases = map[string]string{
	"siliconflow": "https://api.siliconflow.cn/v1",
	"deepseek":    "https://api.deepseek.com/v1",
}

// aiProviderBase 按服务商给 base_url（openai_compat / 空 = 用自填 url）
func aiProviderBase(provider, fallbackURL string) string {
	if b, ok := aiProviderBases[strings.TrimSpace(provider)]; ok {
		return b
	}
	return strings.TrimSpace(fallbackURL)
}

// aiModelsEndpoint base_url → /models 端点（OpenAI 协议，各家兼容）
func aiModelsEndpoint(base string) string {
	u := aiParseBase(base)
	if u == nil {
		return ""
	}
	if !strings.HasSuffix(u.Path, "/models") {
		u.Path += "/models"
	}
	return u.String()
}

// ListAIModels POST /config/ai/models：按服务商 + KEY 拉模型名列表（前端下拉选择）。
// 返回 { models: ["..."] }；openai_compat / 未选服务商时用自填 url。
func (h *Handler) ListAIModels(c *gin.Context) {
	var req struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
		URL      string `json:"url"`
	}
	_ = c.ShouldBindJSON(&req)
	if strings.TrimSpace(req.Key) == settingMask {
		req.Key = savedAIKey() // 密钥没改（还是掩码）时回填已存密钥
	}
	base := aiProviderBase(req.Provider, req.URL)
	endpoint := aiModelsEndpoint(base)
	if endpoint == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先选择服务商或填写 API 地址"})
		return
	}
	log.Printf("  ➜ [AI模型] 拉取模型列表：provider=%s endpoint=%s key=%s", req.Provider, endpoint, vicetkKeyPreview(req.Key))
	client := &http.Client{Timeout: 20 * time.Second}
	if pu := getProxyURL(); pu != "" {
		if p, err := parseProxyURL(pu); err == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
	r, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "构造请求失败：" + err.Error()})
		return
	}
	if strings.TrimSpace(req.Key) != "" {
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(req.Key))
	}
	resp, err := client.Do(r)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "拉取模型列表失败：" + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		log.Printf("  ➜ [AI模型] ✗ 拉取失败（HTTP %d）：%.160s", resp.StatusCode, body)
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("拉取模型列表失败（HTTP %d）：%.200s", resp.StatusCode, body)})
		return
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "模型列表响应不是预期格式：" + err.Error()})
		return
	}
	models := make([]string, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}
	log.Printf("  ➜ [AI模型] ✓ 拉到 %d 个模型", len(models))
	c.JSON(http.StatusOK, gin.H{"models": models})
}
