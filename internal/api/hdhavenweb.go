package api

// ==================== 栖影（hdhaven.com）网页通道：浏览器里调站点自己的接口 ====================
//
// 站点是 Next.js (App Router) 应用，数据全走同源 /api/*（Cookie 鉴权，无前端请求签名）。两道门：
//   - 直接 HTTP 请求 /api/* 返回 403 BROWSER_REQUIRED；
//   - 登录页（/login）与偶发会话核验（/verify-session）带 Cloudflare Turnstile 人机验证。
//
// 与 RE0 / 癫影共用同一个 CloakBrowser 进程、用户数据目录与 re0OpMu 操作锁：
//   - 打开首页 → 若遇 Cloudflare 验证页或 /verify-session 则过 Turnstile → 注入同源 fetch 包装；
//   - 会话在 HttpOnly Cookie 里，用户数据目录持久化后不用每次登；
//   - 未登录时跳转到 /login，填写账号密码并等 Turnstile token 出来后再点击登录。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

const (
	hdhavenBase      = "https://hdhaven.com"
	hdhavenLoginPath = "/login"
	hdhavenVerify    = "/verify-session"
)

// hdhavenFetchJS 注入页面：window.__s115hdh(method, path, body) → {status, text}，path 为 /api/...
const hdhavenFetchJS = `() => {
  if (window.__s115hdh) return
  window.__s115hdh = async (method, path, body) => {
    const headers = { 'X-Requested-With': 'XMLHttpRequest' }
    if (body != null) headers['Content-Type'] = 'application/json'
    const r = await fetch(path, {
      method,
      credentials: 'same-origin',
      cache: 'no-store',
      headers,
      body: body == null ? undefined : JSON.stringify(body),
    })
    const text = await r.text()
    return { status: r.status, text }
  }
}`

// hdhavenTurnstileTokenJS 读取登录页 Turnstile 隐藏字段里的 token
const hdhavenTurnstileTokenJS = `() => {
  const el = document.querySelector('input[name="cf-turnstile-response"]')
  return el ? (el.value || '').trim() : ''
}`

// hdhavenCaller 一次网页操作里调接口用
type hdhavenCaller struct {
	p *rod.Page
}

// hdhavenAPIErr 站点接口返回的错误（success=false 或 HTTP 非 2xx）
type hdhavenAPIErr struct {
	Status int
	Code   string
	Msg    string
}

func (e *hdhavenAPIErr) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Code != "" {
		return fmt.Sprintf("%s（HTTP %d）", e.Code, e.Status)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

func (e *hdhavenAPIErr) needLogin() bool {
	c := strings.ToUpper(e.Code)
	return e.Status == 401 || c == "UNAUTHORIZED" || c == "AUTH_REQUIRED" || c == "UNAUTHENTICATED"
}

func (e *hdhavenAPIErr) needSessionVerify() bool {
	c := strings.ToUpper(e.Code)
	return c == "SESSION_VERIFY_REQUIRED" || c == "SCRAPE_CHALLENGE_REQUIRED"
}

// doRaw 发一次同源请求并解析通用信封（不自动处理会话核验重试）
func (c *hdhavenCaller) doRaw(method, path string, body any) ([]byte, error) {
	var arg any = nil
	if body != nil {
		arg = body
	}
	res, err := c.p.Eval(`(m, p, b) => window.__s115hdh(m, p, b)`, method, path, arg)
	if err != nil {
		return nil, fmt.Errorf("页面里调用 %s 失败: %v", path, err)
	}
	status := res.Value.Get("status").Int()
	text := res.Value.Get("text").Str()
	var env struct {
		Success *bool  `json:"success"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal([]byte(text), &env) != nil {
		snippet := strings.TrimSpace(text)
		if strings.Contains(snippet, "Cloudflare") {
			return nil, &hdhavenAPIErr{Status: status, Msg: fmt.Sprintf("被 Cloudflare 拦下（HTTP %d），稍后再试或换个网络", status)}
		}
		return nil, &hdhavenAPIErr{Status: status, Msg: fmt.Sprintf("站点返回了非 JSON 内容（HTTP %d）: %s", status, truncateStr(snippet, 80))}
	}
	if status < 200 || status >= 300 || (env.Success != nil && !*env.Success) {
		return nil, &hdhavenAPIErr{Status: status, Code: env.Code, Msg: firstNonEmpty(env.Message, env.Error)}
	}
	return []byte(text), nil
}

// do 调一个接口；遇到 SESSION_VERIFY_REQUIRED 时自动走一次 /verify-session 过 Turnstile 后重试一次
func (c *hdhavenCaller) do(method, path string, body any) ([]byte, error) {
	raw, err := c.doRaw(method, path, body)
	if err == nil {
		return raw, nil
	}
	var ae *hdhavenAPIErr
	if errors.As(err, &ae) && ae.needSessionVerify() {
		log.Printf("[栖影] ○ 触发会话人机验证（%s），尝试自动通过", ae.Code)
		if verr := c.passSessionVerify(); verr != nil {
			return nil, fmt.Errorf("会话人机验证未通过：%v", verr)
		}
		return c.doRaw(method, path, body)
	}
	return nil, err
}

// hdhavenMe /api/auth/me 里用得到的几项
type hdhavenMe struct {
	ID             string `json:"id"`
	Username       string `json:"username"`
	Nickname       string `json:"nickname"`
	Points         int    `json:"points"`
	MembershipType string `json:"membership_type"`
}

func (m *hdhavenMe) displayName() string {
	return firstNonEmpty(strings.TrimSpace(m.Nickname), strings.TrimSpace(m.Username), m.ID)
}

func (m *hdhavenMe) isVIP() bool {
	t := strings.ToLower(strings.TrimSpace(m.MembershipType))
	return t != "" && t != "free" && t != "none" && t != "normal"
}

func (c *hdhavenCaller) me() (*hdhavenMe, error) {
	raw, err := c.do("GET", "/api/auth/me", nil)
	if err != nil {
		return nil, err
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析账号信息失败: %v", err)
	}
	var me hdhavenMe
	if err := json.Unmarshal(env.Data, &me); err != nil {
		return nil, fmt.Errorf("解析账号字段失败: %v", err)
	}
	// 兼容 data.user 嵌套形态
	if me.displayName() == "" {
		var nested struct {
			User hdhavenMe `json:"user"`
		}
		if json.Unmarshal(env.Data, &nested) == nil && nested.User.displayName() != "" {
			me = nested.User
		}
	}
	if me.displayName() == "" {
		return nil, &hdhavenAPIErr{Status: 401, Code: "UNAUTHORIZED", Msg: "未登录"}
	}
	return &me, nil
}

// hdhavenOnPath 当前页面路径是否以 prefix 开头
func hdhavenOnPath(p *rod.Page, prefix string) bool {
	u := re0URL(p)
	idx := strings.Index(u, "://")
	if idx >= 0 {
		u = u[idx+3:]
	}
	if slash := strings.IndexByte(u, '/'); slash >= 0 {
		u = u[slash:]
	} else {
		u = "/"
	}
	return strings.HasPrefix(u, prefix)
}

// passSessionVerify 打开 /verify-session，等 Turnstile 验证通过并跳离验证页，再重新注入 fetch 包装
func (c *hdhavenCaller) passSessionVerify() error {
	re0Step("过栖影会话验证（最长 90 秒）")
	if !hdhavenOnPath(c.p, hdhavenVerify) {
		if err := c.p.Navigate(hdhavenBase + hdhavenVerify + "?next=%2F"); err != nil {
			return err
		}
		wctx, wcancel := context.WithTimeout(c.p.GetContext(), 20*time.Second)
		_ = c.p.Context(wctx).WaitLoad()
		wcancel()
	}
	if err := hdhavenWaitTurnstile(c.p, true); err != nil {
		return err
	}
	_, err := c.p.Eval(hdhavenFetchJS)
	return err
}

// hdhavenWaitTurnstile 等页面内嵌的 Cloudflare Turnstile 控件产出 token（leaveVerify=true 时等离开 /verify-session）
func hdhavenWaitTurnstile(p *rod.Page, leaveVerify bool) error {
	start := time.Now()
	deadline := start.Add(90 * time.Second)
	clicks, sawFrame := 0, false
	var nextClick time.Time
	var shown string
	for time.Now().Before(deadline) {
		if leaveVerify && !hdhavenOnPath(p, hdhavenVerify) {
			return nil
		}
		if !leaveVerify {
			if res, err := p.Eval(hdhavenTurnstileTokenJS); err == nil && res.Value.Str() != "" {
				log.Printf("[栖影] ✓ Turnstile 验证已通过（用时 %s）", time.Since(start).Round(time.Millisecond))
				return nil
			}
		}
		if time.Now().After(nextClick) {
			state, clicked := re0CFWidget(p, clicks < 3)
			if state != "" && state != shown {
				shown = state
				log.Printf("[栖影]   验证框显示：%s", state)
			}
			if clicked {
				clicks++
				log.Printf("[栖影]   已点 Turnstile 验证框（第 %d 次）", clicks)
				re0Step("过人机验证：已点验证框（第 %d 次），等结果", clicks)
			}
			nextClick = time.Now().Add(5 * time.Second)
		}
		if !sawFrame {
			sawFrame = re0CFFramePresent(p)
		}
		if err := p.GetContext().Err(); err != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !sawFrame {
		return fmt.Errorf("人机验证框 90 秒内没加载出来，请检查网络或代理设置")
	}
	last := ""
	if shown != "" {
		last = "，验证框最后显示「" + shown + "」"
	}
	return fmt.Errorf("人机验证 90 秒内没通过（点了 %d 次%s），可能是出口 IP 被判高风险", clicks, last)
}

// ensureLogin 读一次 /api/auth/me，没登录就去 /login 填账号密码 + 过 Turnstile 登录
func (c *hdhavenCaller) ensureLogin(cfg *hdhavenCfg) (*hdhavenMe, error) {
	if !hdhavenOnPath(c.p, hdhavenLoginPath) {
		me, err := c.me()
		if err == nil {
			log.Printf("[栖影] ○ 登录态有效（%s）", me.displayName())
			return me, nil
		}
		var ae *hdhavenAPIErr
		if !errors.As(err, &ae) || !ae.needLogin() {
			return nil, err
		}
	}
	re0Step("登录栖影")
	log.Printf("[栖影] ○ 未登录，登录账号 %s", re0MaskUser(cfg.Username))
	if !hdhavenOnPath(c.p, hdhavenLoginPath) {
		if err := c.p.Navigate(hdhavenBase + hdhavenLoginPath); err != nil {
			return nil, fmt.Errorf("打开栖影登录页失败: %v", err)
		}
		wctx, wcancel := context.WithTimeout(c.p.GetContext(), 25*time.Second)
		_ = c.p.Context(wctx).WaitLoad()
		wcancel()
	}
	if err := re0WaitCloudflare(c.p); err != nil {
		return nil, err
	}
	if err := hdhavenFillAndSubmitLogin(c.p, cfg); err != nil {
		return nil, err
	}
	if hdhavenOnPath(c.p, hdhavenVerify) {
		if err := c.passSessionVerify(); err != nil {
			return nil, fmt.Errorf("登录后会话验证未通过：%v", err)
		}
	}
	if _, err := c.p.Eval(hdhavenFetchJS); err != nil {
		return nil, fmt.Errorf("登录后注入脚本失败: %v", err)
	}
	me, err := c.me()
	if err != nil {
		return nil, fmt.Errorf("登录后读取账号失败：%v", err)
	}
	log.Printf("[栖影] ✓ 已登录（%s，积分 %d）", me.displayName(), me.Points)
	return me, nil
}

// hdhavenFillAndSubmitLogin 在 /login 页填写账号密码、等 Turnstile、点提交并等待离开登录页
func hdhavenFillAndSubmitLogin(p *rod.Page, cfg *hdhavenCfg) error {
	start := time.Now()
	re0Step("登录：填写账号密码")
	user, err := re0WaitVisible(p, `input#username, input[name="username"]`, 15*time.Second)
	if err != nil {
		return fmt.Errorf("登录页上没找到账号输入框（%s）", re0URL(p))
	}
	pass, err := re0WaitVisible(p, `input#password, input[name="password"][type="password"]`, 15*time.Second)
	if err != nil {
		return fmt.Errorf("登录页上没找到密码输入框")
	}
	fields := []struct {
		label string
		el    *rod.Element
		val   string
	}{{"账号", user, strings.TrimSpace(cfg.Username)}, {"密码", pass, cfg.Password}}
	ok := false
	for attempt := 1; attempt <= 3 && !ok; attempt++ {
		for _, f := range fields {
			if re0InputValue(f.el) == f.val {
				continue
			}
			_ = f.el.SelectAllText()
			if err := f.el.Input(f.val); err != nil {
				log.Printf("[栖影]   %s常规填写出错（%v），检查实际值", f.label, err)
			}
			if re0InputValue(f.el) != f.val {
				if _, err := f.el.Eval(re0NativeSetJS, f.val); err == nil {
					log.Printf("[栖影]   %s值没留住，改用原生输入事件写入", f.label)
				}
			}
		}
		time.Sleep(400 * time.Millisecond)
		ok = true
		for _, f := range fields {
			if re0InputValue(f.el) != f.val {
				ok = false
				log.Printf("[栖影]   第 %d 次复核：%s没填上", attempt, f.label)
			}
		}
	}
	if !ok {
		return fmt.Errorf("登录表单填不上，已停止提交")
	}

	// 等 Turnstile 控件自动或点击通过（仅当页面存在 Turnstile 隐藏域或 CF iframe 时）
	hasTurnstile := re0CFFramePresent(p)
	if !hasTurnstile {
		if res, err := p.Eval(`() => !!document.querySelector('input[name="cf-turnstile-response"]')`); err == nil && res.Value.Bool() {
			hasTurnstile = true
		}
	}
	if hasTurnstile {
		re0Step("登录：过 Turnstile 人机验证")
		if err := hdhavenWaitTurnstile(p, false); err != nil {
			return err
		}
	}

	_, _ = p.Eval(re0ToastObserverJS)
	defer re0StopToasts(p)
	submitted := false
	if btn := re0FindVisible(p, `button[type="submit"]`); btn != nil {
		submitted = re0Click(btn) == nil
	}
	if !submitted {
		_ = pass.Type(input.Enter)
	}
	log.Printf("[栖影]   已提交登录表单，等离开登录页")
	re0Step("登录：已提交，等站点跳转")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !hdhavenOnPath(p, hdhavenLoginPath) {
			log.Printf("[栖影] ✓ 登录表单通过（用时 %s）", time.Since(start).Round(time.Millisecond))
			return nil
		}
		if re0FindVisible(p, `input[name="totp_code"], input[name="totp"]`) != nil {
			return fmt.Errorf("栖影账号开启了两步验证（2FA），本站暂不支持自动输入动态验证码")
		}
		for _, t := range re0ReadToasts(p) {
			if t.Status == "error" || strings.Contains(t.Text, "错误") || strings.Contains(t.Text, "失败") || strings.Contains(t.Text, "冻结") {
				return fmt.Errorf("登录失败：%s", truncateStr(strings.ReplaceAll(strings.TrimSpace(t.Text), "\n", " "), 120))
			}
		}
		if err := p.GetContext().Err(); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
	if res, err := p.Eval(re0LoginHintJS); err == nil {
		if hint := strings.TrimSpace(res.Value.Str()); hint != "" {
			return fmt.Errorf("登录失败：%s", truncateStr(hint, 120))
		}
	}
	return fmt.Errorf("登录超时（30 秒还在登录页），请检查账号密码或人机验证")
}

// hdhavenWeb 一次网页操作：起（复用）浏览器 → 打开首页 → 注入同源调用 → login=true 时确保已登录 → fn。
// 与 RE0 / 癫影共用浏览器进程与 re0OpMu：同一个浏览器同一时间只做一件事
func hdhavenWeb(what string, login bool, timeout time.Duration, fn func(c *hdhavenCaller) error) error {
	cfg := loadHdhavenCfg()
	if login && !hdhavenConfigured(cfg) {
		return fmt.Errorf("未配置栖影账号密码")
	}
	if why := re0BrowserBlocked("栖影" + what + "时发现浏览器没装"); why != "" {
		return errors.New(why)
	}
	if !re0OpMu.TryLock() {
		if cur := re0OpSnapshot(); cur != nil {
			log.Printf("[栖影] ○ %s 排队：等「%s」做完", what, cur.What)
		}
		re0OpMu.Lock()
	}
	defer re0OpMu.Unlock()
	start := time.Now()
	re0OpStMu.Lock()
	re0OpSt = &re0OpState{What: "栖影" + what, Step: "准备", Since: start.Unix()}
	re0OpStMu.Unlock()
	defer func() {
		re0OpStMu.Lock()
		re0OpSt = nil
		re0OpStMu.Unlock()
		re0BrMu.Lock()
		re0BrLastUse = time.Now()
		re0BrMu.Unlock()
	}()
	err := hdhavenWebRun(cfg, what, login, timeout, fn)
	if err != nil {
		log.Printf("[栖影] ✗ %s 失败（用时 %s）: %v", what, time.Since(start).Round(time.Millisecond), err)
		return err
	}
	log.Printf("[栖影] ✓ %s（用时 %s）", what, time.Since(start).Round(time.Millisecond))
	return nil
}

func hdhavenWebRun(cfg *hdhavenCfg, what string, login bool, timeout time.Duration, fn func(c *hdhavenCaller) error) (retErr error) {
	b, err := re0StartBrowser()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	page, err := b.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		re0CloseBrowser("开新页面失败")
		return fmt.Errorf("开页面失败: %v", err)
	}
	defer page.Close()
	defer func() {
		if retErr != nil {
			re0SaveDebug(page, "栖影"+what)
		}
	}()
	p := page.Context(ctx)
	_ = (proto.EmulationSetDeviceMetricsOverride{Width: 1920, Height: 947, DeviceScaleFactor: 1}).Call(p)
	re0Step("打开栖影")
	if err := p.Navigate(hdhavenBase + "/"); err != nil {
		return fmt.Errorf("打开栖影失败: %v", err)
	}
	wctx, wcancel := context.WithTimeout(ctx, 30*time.Second)
	_ = p.Context(wctx).WaitLoad()
	wcancel()
	if err := re0WaitCloudflare(p); err != nil {
		return err
	}
	c := &hdhavenCaller{p: p}
	if hdhavenOnPath(p, hdhavenVerify) {
		if err := c.passSessionVerify(); err != nil {
			return err
		}
	}
	if _, err := p.Eval(hdhavenFetchJS); err != nil {
		return fmt.Errorf("注入脚本失败: %v", err)
	}
	if login {
		re0Step("确认登录状态")
		if _, err := c.ensureLogin(cfg); err != nil {
			return err
		}
	}
	re0Step("%s", what)
	err = fn(c)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("操作超时（%s）: %v", timeout, err)
	}
	return err
}
