package api

// ==================== 栖影（hdhaven.com）网页通道：浏览器里调站点自己的接口 ====================
//
// 站点是 Next.js (App Router) 应用，数据全走同源 /api/*（Cookie + 设备密钥签名鉴权）：
//   - 直接 HTTP 请求 /api/* 返回 403 BROWSER_REQUIRED；
//   - 登录页（/login）与偶发会话核验（/verify-session）带 Cloudflare Turnstile 人机验证；
//   - 2026-12 起站点启用 WebCrypto ECDSA P-256 设备绑定：登录时在 IndexedDB（hdh_security_v1/keys/device_p256）
//     生成不可导出密钥对并用 X-HDH-Device-Key 上报公钥，后续 /api/* 必须带 X-HDH-Proof 签名头，否则报「登录凭证缺少设备签名」。
//
// 与 RE0 / 癫影共用同一个 CloakBrowser 进程、用户数据目录与 re0OpMu 操作锁：
//   - 打开首页 → 若遇 Cloudflare 验证页或 /verify-session 则过 Turnstile → 注入同源 fetch 包装；
//   - 会话在 HttpOnly Cookie 里，用户数据目录持久化后不用每次登；
//   - 未登录时按登录方式来：账密走 /login（填账号密码、等 Turnstile token 出来后再点登录），Cookie 见 hdhavencookie.go。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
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
// 自动从 IndexedDB（hdh_security_v1 / keys / device_p256）读取站点登录时生成的 ECDSA P-256 设备私钥，
// 为需要鉴权的 /api/* 请求附加 X-HDH-Proof（ts.nonce.sig），并在 409 SESSION_PROOF_CLOCK 时校准时钟重试一次。
const hdhavenFetchJS = `() => {
  if (window.__s115hdh) return
  const devKeyPaths = new Set([
    '/api/auth/login', '/api/auth/register', '/api/auth/unfreeze', '/api/account/telegram-login',
  ])
  const noProofPaths = new Set([
    ...devKeyPaths,
    '/api/auth/logout', '/api/auth/registration-config', '/api/auth/login-backdrop',
    '/api/auth/signup-code', '/api/auth/invitation', '/api/account/services',
    '/api/account/forgot', '/api/account/reset', '/api/openapi/spec', '/api/openapi/quota',
  ])
  let keyPromise = null
  let clockOffset = 0
  const b64url = (bytes) => {
    let s = ''
    for (let i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i])
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
  }
  const normPath = (u) => {
    try { return new URL(u, window.location.origin).pathname.replace(/\/+$/, '') || '/' }
    catch { return String(u).split('?')[0].replace(/\/+$/, '') || '/' }
  }
  const openKey = async () => {
    const db = await new Promise((resolve, reject) => {
      const req = indexedDB.open('hdh_security_v1', 1)
      req.onupgradeneeded = () => {
        if (!req.result.objectStoreNames.contains('keys')) req.result.createObjectStore('keys')
      }
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => reject(req.error || new Error('indexedDB open failed'))
    })
    try {
      const rec = await new Promise((resolve, reject) => {
        const req = db.transaction('keys', 'readonly').objectStore('keys').get('device_p256')
        req.onsuccess = () => resolve(req.result)
        req.onerror = () => reject(req.error)
      })
      if (rec && rec.privateKey instanceof CryptoKey && typeof rec.publicKeySpki === 'string' && rec.publicKeySpki.length >= 40) {
        return { privateKey: rec.privateKey, publicKeySpki: rec.publicKeySpki }
      }
      const pair = await window.crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign', 'verify'])
      const spki = new Uint8Array(await window.crypto.subtle.exportKey('spki', pair.publicKey))
      const created = { privateKey: pair.privateKey, publicKeySpki: b64url(spki) }
      await new Promise((resolve, reject) => {
        const tx = db.transaction('keys', 'readwrite')
        tx.objectStore('keys').put(created, 'device_p256')
        tx.oncomplete = () => resolve()
        tx.onerror = () => reject(tx.error || new Error('indexedDB write failed'))
      })
      return created
    } finally {
      db.close()
    }
  }
  const getKey = () => keyPromise || (keyPromise = openKey().catch((e) => { keyPromise = null; throw e }))
  const makeProof = async (method, pathname) => {
    const { privateKey } = await getKey()
    const ts = Math.floor((Date.now() + clockOffset) / 1000)
    const rand = new Uint8Array(12)
    window.crypto.getRandomValues(rand)
    const nonce = b64url(rand)
    const msg = new TextEncoder().encode(method + '\n' + pathname + '\n' + ts + '\n' + nonce)
    const sig = new Uint8Array(await window.crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, privateKey, msg))
    return ts + '.' + nonce + '.' + b64url(sig)
  }
  window.__s115hdh = async (method, path, body) => {
    const m = String(method || 'GET').toUpperCase()
    const pathname = normPath(path)
    const needDevKey = devKeyPaths.has(pathname)
    const needProof = !noProofPaths.has(pathname) && pathname.startsWith('/api/')
    const canSign = !!(window.crypto && window.crypto.subtle && typeof indexedDB !== 'undefined')
    const send = async () => {
      const headers = { 'X-Requested-With': 'XMLHttpRequest' }
      if (body != null) headers['Content-Type'] = 'application/json'
      if (canSign && needDevKey) {
        headers['X-HDH-Device-Key'] = (await getKey()).publicKeySpki
      } else if (canSign && needProof) {
        headers['X-HDH-Proof'] = await makeProof(m, pathname)
      }
      const r = await fetch(path, {
        method: m,
        credentials: 'same-origin',
        cache: 'no-store',
        headers,
        body: body == null ? undefined : JSON.stringify(body),
      })
      const text = await r.text()
      return { status: r.status, text }
    }
    let res = await send()
    if (res.status === 409 && needProof && canSign) {
      try {
        const j = JSON.parse(res.text)
        if (j && j.code === 'SESSION_PROOF_CLOCK' && typeof j.server_time === 'number' && Number.isFinite(j.server_time) && j.server_time > 16e11) {
          clockOffset = j.server_time - Date.now()
          res = await send()
        }
      } catch {}
    }
    return res
  }
}`

// hdhavenNeedTurnstileJS 判断登录页是否需要等 Turnstile：
// 登录页异步请求 /api/auth/registration-config 拿到 turnstile_site_key 后才动态加载 Turnstile 脚本，
// 直接查 DOM 会抢跑导致「请先完成人机验证」。返回 yes / no / unknown。
const hdhavenNeedTurnstileJS = `async () => {
  if (document.querySelector('input[name="cf-turnstile-response"]')) return 'yes'
  try {
    const r = await fetch('/api/auth/registration-config', { credentials: 'same-origin', cache: 'no-store' })
    if (r.ok) {
      const j = await r.json()
      if (j && j.data && typeof j.data.turnstile_site_key === 'string') {
        return j.data.turnstile_site_key.trim() ? 'yes' : 'no'
      }
    }
  } catch {}
  return 'unknown'
}`

// hdhavenLoginAlertJS 读取登录表单里的 inline 报错横幅（提交中不读）
const hdhavenLoginAlertJS = `() => {
  const f = document.querySelector('form')
  if (f && f.getAttribute('aria-busy') === 'true') return ''
  const el = document.querySelector('form [role="alert"]')
  return el ? (el.innerText || '').trim() : ''
}`

// hdhavenTurnstileTokenJS 读取登录页 Turnstile 隐藏字段里的 token
const hdhavenTurnstileTokenJS = `() => {
  const el = document.querySelector('input[name="cf-turnstile-response"]')
  return el ? (el.value || '').trim() : ''
}`

// hdhavenCaller 一次网页操作里调接口用
type hdhavenCaller struct {
	p      *rod.Page
	quiet  bool // 后台保活：不走账密登录，遇到人机验证直接放弃
	manual bool // 用户点的「检查状态」：不受人机验证冷却与「Cookie 已失效」标记限制
}

// hdhavenOpts 一次网页操作的选项
type hdhavenOpts struct{ login, quiet, manual bool }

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
	if c.quiet {
		return errors.New("站点要求人机验证，后台保活不处理")
	}
	if err := hdhavenCaptchaCooling(); err != nil && !c.manual {
		return err
	}
	re0Step("过栖影会话验证")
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

const (
	hdhavenCaptchaMax   = 60 * time.Second // 整个人机验证最多等多久
	hdhavenCaptchaAfter = 25 * time.Second // 点过之后多久没结果就算没过
	hdhavenCaptchaCool  = 30 * time.Minute // 没过之后多久内不再自动试（用户点「检查状态」不受限）
)

var hdhavenCaptchaFailed atomic.Int64 // 上次人机验证没过的时间（unix 秒），0 = 没有

// hdhavenCaptchaCooling 刚没过人机验证：同样的线路马上再试还是一样，找资源 / 订阅 / 签到别接连去撞
func hdhavenCaptchaCooling() error {
	at := hdhavenCaptchaFailed.Load()
	if left := time.Until(time.Unix(at, 0).Add(hdhavenCaptchaCool)); at > 0 && left > 0 {
		return fmt.Errorf("栖影人机验证刚才没通过，%d 分钟内不再自动登录（可在栖影设置里改用 Cookie 登录，或换线路后点「检查状态」）", int(left.Minutes())+1)
	}
	return nil
}

// hdhavenCaptchaRejected 验证框里的字是不是「验证失败」。界面语言跟着浏览器语言走，认常见的几种；
// 认不出的语言靠 hdhavenCaptchaAfter 收尾
func hdhavenCaptchaRejected(state string) bool {
	low := strings.ToLower(state)
	for _, w := range []string{"失敗", "失败", "failed", "failure", "실패", "fehlgeschlagen", "échec", "échoué", "error de verificación", "falha", "falló", "не удал"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// hdhavenWaitTurnstile 等页面内嵌的 Cloudflare Turnstile 控件产出 token（leaveVerify=true 时等离开 /verify-session）。
// 只点一次；Cloudflare 判了不通过马上停：2026-12-22 现场连点三次三次都判失败，还干等到 90 秒
func hdhavenWaitTurnstile(p *rod.Page, leaveVerify bool) error {
	start := time.Now()
	var clickedAt time.Time
	sawFrame, shown := false, ""
	fail := func(why string) error {
		hdhavenCaptchaFailed.Store(time.Now().Unix())
		line := hdhavenExitNote()
		log.Printf("[栖影] ✗ 人机验证没通过，已停止（%s；%s）", why, line)
		return fmt.Errorf("栖影人机验证没通过（%s；%s）。可以改用 Cookie 登录，或切换「通过代理访问」后再试", why, line)
	}
	for {
		if err := p.GetContext().Err(); err != nil {
			return err
		}
		if leaveVerify && !hdhavenOnPath(p, hdhavenVerify) {
			hdhavenCaptchaFailed.Store(0)
			return nil
		}
		if !leaveVerify {
			if res, err := p.Eval(hdhavenTurnstileTokenJS); err == nil && res.Value.Str() != "" {
				log.Printf("[栖影] ✓ Turnstile 验证已通过（用时 %s）", time.Since(start).Round(time.Millisecond))
				hdhavenCaptchaFailed.Store(0)
				return nil
			}
		}
		state, clicked := re0CFWidget(p, clickedAt.IsZero())
		if state != "" && state != shown {
			shown = state
			log.Printf("[栖影]   验证框显示：%s", state)
		}
		if hdhavenCaptchaRejected(state) {
			return fail("Cloudflare 判定不通过")
		}
		if clicked {
			clickedAt = time.Now()
			log.Printf("[栖影]   已点 Turnstile 验证框，等结果")
			re0Step("过人机验证：已点验证框，等结果")
		}
		sawFrame = sawFrame || re0CFFramePresent(p)
		switch {
		case !clickedAt.IsZero() && time.Since(clickedAt) > hdhavenCaptchaAfter:
			return fail(fmt.Sprintf("点了验证框 %d 秒没有结果", int(hdhavenCaptchaAfter.Seconds())))
		case time.Since(start) > hdhavenCaptchaMax && !sawFrame:
			return fail(fmt.Sprintf("验证框 %d 秒内没加载出来", int(hdhavenCaptchaMax.Seconds())))
		case time.Since(start) > hdhavenCaptchaMax:
			return fail(fmt.Sprintf("%d 秒内没有结果", int(hdhavenCaptchaMax.Seconds())))
		}
		time.Sleep(time.Second)
	}
}

// ensureLogin 读一次 /api/auth/me，没登录就按登录方式登：账密在前，Cookie 兜底（只开一种就只用那一种）
func (c *hdhavenCaller) ensureLogin(cfg *hdhavenCfg) (*hdhavenMe, error) {
	if !hdhavenOnPath(c.p, hdhavenLoginPath) {
		me, err := c.me()
		if err == nil {
			log.Printf("[栖影] ○ 登录态有效（%s）", me.displayName())
			if cfg.usePassword() && loadHdhavenState().Session == "" {
				updateHdhavenState(func(st *hdhavenCookieState) { st.Session = cfg.passwordSession() })
			}
			return me, nil
		}
		var ae *hdhavenAPIErr
		if !errors.As(err, &ae) || !ae.needLogin() {
			return nil, err
		}
	}
	var perr error
	if cfg.usePassword() && !c.quiet {
		if perr = hdhavenCaptchaCooling(); perr == nil || c.manual {
			var me *hdhavenMe
			if me, perr = c.passwordLogin(cfg); perr == nil {
				updateHdhavenState(func(st *hdhavenCookieState) { st.Session = cfg.passwordSession() })
				return me, nil
			}
		}
	}
	if !cfg.useCookie() {
		if perr == nil {
			perr = errors.New("栖影未登录")
		}
		return nil, perr
	}
	if perr != nil {
		log.Printf("[栖影] ○ 账密登录没成（%v），改用 Cookie", perr)
	}
	me, cerr := c.cookieLogin(cfg)
	if cerr != nil && perr != nil {
		return nil, fmt.Errorf("账密登录：%v；Cookie 兜底：%w", perr, cerr)
	}
	return me, cerr
}

// passwordLogin 去 /login 填账号密码 + 过 Turnstile 登录
func (c *hdhavenCaller) passwordLogin(cfg *hdhavenCfg) (*hdhavenMe, error) {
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

	// 等 Turnstile 控件自动或点击通过：
	// /login 先异步拉 /api/auth/registration-config 才渲染 Turnstile，不能只看当下 DOM 里有没有 iframe
	hasTurnstile := re0CFFramePresent(p)
	if !hasTurnstile {
		if res, err := p.Eval(hdhavenNeedTurnstileJS); err == nil {
			switch res.Value.Str() {
			case "yes":
				hasTurnstile = true
			case "no":
				hasTurnstile = false
			default:
				hasTurnstile = re0CFFramePresent(p)
			}
		}
	}
	if hasTurnstile {
		re0Step("登录：过 Turnstile 人机验证")
		if err := hdhavenWaitTurnstile(p, false); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond) // 等 Turnstile onToken 回调写入 React state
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
		if res, err := p.Eval(hdhavenLoginAlertJS); err == nil {
			if alert := strings.TrimSpace(res.Value.Str()); alert != "" {
				return fmt.Errorf("登录失败：%s", truncateStr(strings.ReplaceAll(alert, "\n", " "), 120))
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
	return hdhavenWebOpts(what, hdhavenOpts{login: login}, timeout, fn)
}

func hdhavenWebOpts(what string, opt hdhavenOpts, timeout time.Duration, fn func(c *hdhavenCaller) error) error {
	cfg := loadHdhavenCfg()
	if opt.login && !hdhavenConfigured(cfg) {
		return fmt.Errorf("未配置栖影账号")
	}
	if opt.login && !opt.manual {
		if err := hdhavenLoginBlocked(cfg); err != nil {
			return err
		}
	}
	if cfg.usePassword() && cfg.useCookie() {
		timeout += 60 * time.Second // 账密没登上还要再走一遍 Cookie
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
	err := hdhavenWebRun(cfg, what, opt, timeout, fn)
	if err != nil {
		log.Printf("[栖影] ✗ %s 失败（用时 %s）: %v", what, time.Since(start).Round(time.Millisecond), err)
		return err
	}
	log.Printf("[栖影] ✓ %s（用时 %s）", what, time.Since(start).Round(time.Millisecond))
	return nil
}

func hdhavenWebRun(cfg *hdhavenCfg, what string, opt hdhavenOpts, timeout time.Duration, fn func(c *hdhavenCaller) error) (retErr error) {
	b, err := re0StartBrowserFor(hdhavenBase)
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
	c := &hdhavenCaller{p: p, quiet: opt.quiet, manual: opt.manual}
	if st := loadHdhavenState(); !hdhavenSessionFits(cfg, st.Session) {
		log.Printf("[栖影] ○ 账号或登录方式变了，清掉浏览器里旧的登录态")
		if err := hdhavenClearCookies(p); err != nil {
			return fmt.Errorf("清理旧登录态失败: %v", err)
		}
		updateHdhavenState(func(st *hdhavenCookieState) { st.Session = "" })
	}
	if err := c.openHome(); err != nil {
		return err
	}
	if opt.login {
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
	if err == nil && opt.login {
		c.saveSession(cfg)
	}
	return err
}

// openHome 打开首页，过掉验证页，注入同源调用
func (c *hdhavenCaller) openHome() error {
	re0Step("打开栖影")
	if err := c.p.Navigate(hdhavenBase + "/"); err != nil {
		return fmt.Errorf("打开栖影失败: %v", err)
	}
	wctx, wcancel := context.WithTimeout(c.p.GetContext(), 30*time.Second)
	_ = c.p.Context(wctx).WaitLoad()
	wcancel()
	if c.quiet {
		if res, err := c.p.Eval(re0ChallengeJS); err == nil && res.Value.Bool() {
			return errors.New("站点要求人机验证，后台保活不处理")
		}
	} else if err := re0WaitCloudflare(c.p); err != nil {
		return err
	}
	if hdhavenOnPath(c.p, hdhavenVerify) {
		if err := c.passSessionVerify(); err != nil {
			return err
		}
	}
	if _, err := c.p.Eval(hdhavenFetchJS); err != nil {
		return fmt.Errorf("注入脚本失败: %v", err)
	}
	return nil
}
