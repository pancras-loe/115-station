package api

// ==================== 栖影：Cookie 登录与保活 ====================
//
// 2026-12-22 现场：登录页的 Cloudflare 人机验证稳定判不通过，账密登录走不下去。人机验证交给用户自己过：
// 用户在自己的浏览器里登录栖影，把 Cookie 贴进来，本站放进共用浏览器里用，不碰登录页。
//
// 登录方式（hdhavenCfg.AuthMode）：password 只用账密（默认，老配置）/ cookie 只用 Cookie /
// both 先账密、登不上再用 Cookie 兜底。浏览器里现成的登录态有效时哪种都不重新登。
//
//   - 用户贴的原文存 setting「hdhaven」（掩码规则按字段名 cookie 认）；站点会轮换 Cookie，每次用完从浏览器
//     读回来的最新值存运行态 hdhaven-cookie，不改用户贴的那份。
//   - cf_clearance / __cf_bm 这类 Cloudflare 自己的 Cookie 一律不收：那是发给用户那个浏览器的验证结果，不该搬过来用。
//   - 保活：hdhavenKeepAliveGap 没用过就后台打开一次读账号，让按活跃时间续期的会话续上。站点若给的是固定有效期，
//     保活延不了，到期只能重新贴。确认失效后推一次通知、不再自动试，等用户换新的。
//     保活只读不登录：不走账密、遇到人机验证直接放弃。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

const (
	hdhavenAuthPassword = "password"
	hdhavenAuthCookie   = "cookie"
	hdhavenAuthBoth     = "both"

	hdhavenCookieHost     = "hdhaven.com"
	hdhavenCookieStateKey = "hdhaven-cookie"
	hdhavenKeepAliveGap   = 6 * time.Hour
	hdhavenKeepAliveRetry = time.Hour // 保活因为网络等原因没做成，隔多久再试
	hdhavenCookieKeepDays = 30        // 没写有效期的会话 Cookie 在本站浏览器里留多久（浏览器空闲就关，不设会丢）
)

var errHdhavenCookieBad = errors.New("栖影 Cookie 已失效：请在自己的浏览器里重新登录栖影，再把新的 Cookie 贴到「发现与订阅 → 设置 → 栖影」")

func hdhavenNormAuthMode(m string) string {
	switch m {
	case hdhavenAuthCookie, hdhavenAuthBoth:
		return m
	}
	return hdhavenAuthPassword
}

// usePassword 这份配置能不能走账密登录
func (cfg *hdhavenCfg) usePassword() bool {
	return hdhavenNormAuthMode(cfg.AuthMode) != hdhavenAuthCookie && strings.TrimSpace(cfg.Username) != "" && cfg.Password != ""
}

// useCookie 这份配置能不能走 Cookie 登录
func (cfg *hdhavenCfg) useCookie() bool {
	return hdhavenNormAuthMode(cfg.AuthMode) != hdhavenAuthPassword && cfg.Cookie != ""
}

// ---- 解析用户贴的 Cookie ----

// hdhavenCookie 一条 Cookie；字段名与常见导出插件（Cookie-Editor 等）的 JSON 一致
type hdhavenCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain,omitempty"` // 点开头 = 含子域名；空或不带点 = 只限本站
	Path     string  `json:"path,omitempty"`
	Expires  float64 `json:"expirationDate,omitempty"` // unix 秒，0 = 会话 Cookie
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
}

var hdhavenCookieNameRe = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

// hdhavenCFCookie Cloudflare 自己的 Cookie（绑定用户那个浏览器，不收）
func hdhavenCFCookie(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "cf_") || strings.HasPrefix(n, "__cf") || strings.HasPrefix(n, "_cf")
}

// parseHdhavenCookies 认两种写法：请求头里的一行「a=1; b=2」（可带 Cookie: 前缀），或导出插件的 JSON 数组。
// 报错里不带内容：Cookie 等于密码
func parseHdhavenCookies(raw string) ([]hdhavenCookie, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("Cookie 是空的")
	}
	var list []hdhavenCookie
	if strings.HasPrefix(raw, "[") {
		if json.Unmarshal([]byte(raw), &list) != nil {
			return nil, errors.New("Cookie 看起来是 JSON，但格式不对")
		}
	} else {
		if len(raw) > 7 && strings.EqualFold(raw[:7], "cookie:") {
			raw = raw[7:]
		}
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == '\n' || r == '\r' }) {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			low := strings.ToLower(k)
			// 防 XSRF 的 Cookie 要给页面脚本读，其余按 HttpOnly 放
			list = append(list, hdhavenCookie{Name: k, Value: strings.TrimSpace(v),
				HTTPOnly: !strings.Contains(low, "csrf") && !strings.Contains(low, "xsrf")})
		}
	}
	var out []hdhavenCookie
	cf := 0
	for _, ck := range list {
		if d := strings.ToLower(strings.TrimPrefix(ck.Domain, ".")); d != "" && d != hdhavenCookieHost {
			continue
		}
		if !hdhavenCookieNameRe.MatchString(ck.Name) || ck.Value == "" {
			continue
		}
		if hdhavenCFCookie(ck.Name) {
			cf++
			continue
		}
		out = append(out, ck)
	}
	if len(out) == 0 {
		if cf > 0 {
			return nil, errors.New("贴的只有 Cloudflare 的 Cookie，没有栖影的登录 Cookie：请先登录栖影，再从请求头里复制整行 Cookie")
		}
		return nil, errors.New("没认出栖影的 Cookie：请从 hdhaven.com 的请求头里复制整行 Cookie（形如 a=1; b=2）")
	}
	return out, nil
}

// param 换成 CDP 的写入参数；过期的返回 nil
func (ck hdhavenCookie) param(now time.Time) *proto.NetworkCookieParam {
	exp := ck.Expires
	if exp <= 0 {
		exp = float64(now.AddDate(0, 0, hdhavenCookieKeepDays).Unix())
	} else if exp <= float64(now.Unix()) {
		return nil
	}
	p := &proto.NetworkCookieParam{Name: ck.Name, Value: ck.Value, URL: hdhavenBase, Path: firstNonEmpty(ck.Path, "/"),
		Secure: true, HTTPOnly: ck.HTTPOnly, Expires: proto.TimeSinceEpoch(exp)}
	// __Host- 前缀的 Cookie 不许带 Domain，浏览器会拒收
	if strings.HasPrefix(ck.Domain, ".") && !strings.HasPrefix(ck.Name, "__Host-") {
		p.Domain = ck.Domain
	}
	switch strings.ToLower(ck.SameSite) {
	case "lax":
		p.SameSite = proto.NetworkCookieSameSiteLax
	case "strict":
		p.SameSite = proto.NetworkCookieSameSiteStrict
	case "none", "no_restriction":
		p.SameSite = proto.NetworkCookieSameSiteNone
	}
	return p
}

// ---- 运行态 ----

// hdhavenCookieState 运行态 hdhaven-cookie
type hdhavenCookieState struct {
	Session string          `json:"session"` // 浏览器里现在的登录态是谁的：p:账号 / c:Cookie 指纹；空 = 不知道（升级前登的）
	Live    []hdhavenCookie `json:"live"`    // 站点轮换后的最新 Cookie
	LiveFP  string          `json:"live_fp"` // Live 是从哪份用户贴的 Cookie 来的
	OKAt    int64           `json:"ok_at"`   // 上次确认登录有效
	BadFP   string          `json:"bad_fp"`  // 这份 Cookie 已确认失效
	BadAt   int64           `json:"bad_at"`
}

var hdhavenStateMu sync.Mutex

func loadHdhavenState() hdhavenCookieState {
	var st hdhavenCookieState
	if v := getRuntimeStateGlobal(hdhavenCookieStateKey); v != "" {
		_ = json.Unmarshal([]byte(v), &st)
	}
	return st
}

func updateHdhavenState(fn func(*hdhavenCookieState)) {
	hdhavenStateMu.Lock()
	defer hdhavenStateMu.Unlock()
	st := loadHdhavenState()
	fn(&st)
	b, _ := json.Marshal(st)
	if err := saveRuntimeStateGlobal(hdhavenCookieStateKey, string(b)); err != nil {
		log.Printf("[栖影] ⚠ 登录状态没存上: %v", err)
	}
}

func hdhavenCookieFP(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

func (cfg *hdhavenCfg) passwordSession() string { return "p:" + strings.TrimSpace(cfg.Username) }
func (cfg *hdhavenCfg) cookieSession() string   { return "c:" + hdhavenCookieFP(cfg.Cookie) }

// hdhavenSessionFits 浏览器里现有的登录态能不能给这份配置接着用；不能就要先清掉，免得换了账号 / 方式还顶着旧身份
func hdhavenSessionFits(cfg *hdhavenCfg, session string) bool {
	mode := hdhavenNormAuthMode(cfg.AuthMode)
	if session == "" {
		return mode != hdhavenAuthCookie
	}
	if mode != hdhavenAuthCookie && session == cfg.passwordSession() {
		return true
	}
	return mode != hdhavenAuthPassword && cfg.Cookie != "" && session == cfg.cookieSession()
}

// hdhavenCookieIsBad 现在这份 Cookie 是不是已经确认失效
func hdhavenCookieIsBad(cfg *hdhavenCfg, st hdhavenCookieState) bool {
	return cfg.Cookie != "" && st.BadFP == hdhavenCookieFP(cfg.Cookie)
}

// hdhavenLoginBlocked 只剩一份已失效的 Cookie 可用时返回原因：别每次找资源都起一遍浏览器再失败
func hdhavenLoginBlocked(cfg *hdhavenCfg) error {
	if !cfg.usePassword() && cfg.useCookie() && hdhavenCookieIsBad(cfg, loadHdhavenState()) {
		return errHdhavenCookieBad
	}
	return nil
}

// hdhavenMarkCookieBad 这份 Cookie 确认失效：记下来，同一份只通知一次
func hdhavenMarkCookieBad(cfg *hdhavenCfg) {
	fp, first := hdhavenCookieFP(cfg.Cookie), false
	updateHdhavenState(func(st *hdhavenCookieState) {
		first = st.BadFP != fp
		st.BadFP, st.BadAt = fp, time.Now().Unix()
		st.Session = ""
	})
	log.Printf("[栖影] ✗ Cookie 已失效，换新的之前不再自动使用")
	if first {
		NotifyMessage(kindCheckin, "栖影 Cookie 已失效", "请在自己的浏览器里重新登录栖影，再把新的 Cookie 贴到「发现与订阅 → 设置 → 栖影」")
	}
}

// ---- 浏览器里的 Cookie ----

func hdhavenBrowserCookies(p *rod.Page) ([]*proto.NetworkCookie, error) {
	res, err := proto.NetworkGetCookies{Urls: []string{hdhavenBase + "/"}}.Call(p)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(res.Cookies, func(ck *proto.NetworkCookie) bool { return hdhavenCFCookie(ck.Name) }), nil
}

// hdhavenClearCookies 清掉浏览器里栖影的登录态（只在本地清，不通知站点退出：
// Cookie 登录时那会把用户自己浏览器里的登录一起踢掉）
func hdhavenClearCookies(p *rod.Page) error {
	list, err := hdhavenBrowserCookies(p)
	if err != nil {
		return err
	}
	for _, ck := range list {
		if err := (proto.NetworkDeleteCookies{Name: ck.Name, Domain: ck.Domain, Path: ck.Path}).Call(p); err != nil {
			return err
		}
	}
	return nil
}

// cookieLogin 用用户贴的 Cookie 登录：先试站点轮换后的最新值，不行再试原文
func (c *hdhavenCaller) cookieLogin(cfg *hdhavenCfg) (*hdhavenMe, error) {
	st := loadHdhavenState()
	if hdhavenCookieIsBad(cfg, st) && !c.manual {
		return nil, errHdhavenCookieBad
	}
	pasted, err := parseHdhavenCookies(cfg.Cookie)
	if err != nil {
		return nil, err
	}
	tries := [][]hdhavenCookie{pasted}
	if st.LiveFP == hdhavenCookieFP(cfg.Cookie) && len(st.Live) > 0 {
		tries = [][]hdhavenCookie{st.Live, pasted}
	}
	re0Step("用 Cookie 登录栖影")
	// 先记再试：中途断了，浏览器里留下的也已经是 Cookie 的登录态
	updateHdhavenState(func(st *hdhavenCookieState) { st.Session = cfg.cookieSession() })
	for i, list := range tries {
		log.Printf("[栖影] ○ 用 Cookie 登录（%d 项，第 %d/%d 份）", len(list), i+1, len(tries))
		me, err := c.tryCookies(list)
		if err == nil {
			updateHdhavenState(func(st *hdhavenCookieState) { st.BadFP, st.BadAt = "", 0 })
			log.Printf("[栖影] ✓ Cookie 有效（%s，积分 %d）", me.displayName(), me.Points)
			return me, nil
		}
		// 网络出错、要过人机验证都不等于 Cookie 失效，只有站点明说没登录才算
		var ae *hdhavenAPIErr
		if !errors.As(err, &ae) || !ae.needLogin() {
			return nil, fmt.Errorf("用 Cookie 登录没成: %w", err)
		}
	}
	hdhavenMarkCookieBad(cfg)
	return nil, errHdhavenCookieBad
}

func (c *hdhavenCaller) tryCookies(list []hdhavenCookie) (*hdhavenMe, error) {
	if err := hdhavenClearCookies(c.p); err != nil {
		return nil, fmt.Errorf("清理旧登录态失败: %w", err)
	}
	now := time.Now()
	for _, ck := range list {
		param := ck.param(now)
		if param == nil {
			continue
		}
		if err := c.p.SetCookies([]*proto.NetworkCookieParam{param}); err != nil {
			return nil, fmt.Errorf("Cookie「%s」写不进浏览器: %v", ck.Name, err)
		}
	}
	if err := c.openHome(); err != nil {
		return nil, err
	}
	if hdhavenOnPath(c.p, hdhavenLoginPath) {
		return nil, &hdhavenAPIErr{Status: 401, Code: "UNAUTHORIZED", Msg: "未登录"}
	}
	return c.me()
}

// saveSession 用完之后：记下登录有效的时间；Cookie 登录的把站点轮换过的值读回来存好
func (c *hdhavenCaller) saveSession(cfg *hdhavenCfg) {
	var live []hdhavenCookie
	if cfg.useCookie() && loadHdhavenState().Session == cfg.cookieSession() {
		list, err := hdhavenBrowserCookies(c.p)
		if err != nil {
			log.Printf("[栖影] ⚠ 读不出浏览器里的 Cookie，这次不更新: %v", err)
		}
		for _, ck := range list {
			one := hdhavenCookie{Name: ck.Name, Value: ck.Value, Domain: ck.Domain, Path: ck.Path,
				HTTPOnly: ck.HTTPOnly, SameSite: string(ck.SameSite)}
			if !ck.Session {
				one.Expires = float64(ck.Expires)
			}
			live = append(live, one)
		}
	}
	updateHdhavenState(func(st *hdhavenCookieState) {
		st.OKAt = time.Now().Unix()
		if len(live) > 0 {
			st.Live, st.LiveFP = live, hdhavenCookieFP(cfg.Cookie)
		}
	})
}

// ---- 出口 ----

// hdhavenExitNote 一句话说清栖影这次用的线路与出口（浏览器已按栖影出口对齐，优先直接读当前浏览器记下的）
var hdhavenExitNote = func() string {
	re0BrMu.Lock()
	geo, viaProxy := re0BrGeo, re0BrProxyFull != ""
	aligned := re0BrSites[cloakSiteKey(hdhavenBase)]
	re0BrMu.Unlock()
	if aligned && geo.IP != "" {
		return hdhavenExitText(geo, viaProxy)
	}
	cfg, proxy := loadRe0Cfg(), ""
	if cfg.UseProxy {
		proxy = getProxyURL()
	}
	return hdhavenExitText(cloakTraceExit(hdhavenBase, proxy), proxy != "")
}

func hdhavenExitText(hdh cloakGeo, viaProxy bool) string {
	line := "直连"
	if viaProxy {
		line = "走代理"
	}
	if hdh.IP == "" {
		return line + "，没查到栖影看到的出口"
	}
	return fmt.Sprintf("%s，栖影看到的出口 %s", line, hdh)
}

// ---- 保活 ----

var hdhavenKeepAliveTried atomic.Int64

// hdhavenKeepAliveDue 该不该保活：开了 Cookie、没确认失效、上次有效到现在够久、刚失败过的等一等
func hdhavenKeepAliveDue(cfg *hdhavenCfg, st hdhavenCookieState, now, lastTry time.Time) bool {
	return cfg.useCookie() && !hdhavenCookieIsBad(cfg, st) &&
		now.Sub(time.Unix(st.OKAt, 0)) >= hdhavenKeepAliveGap && now.Sub(lastTry) >= hdhavenKeepAliveRetry
}

func hdhavenKeepAliveTick() {
	cfg, now := loadHdhavenCfg(), time.Now()
	if !hdhavenKeepAliveDue(cfg, loadHdhavenState(), now, time.Unix(hdhavenKeepAliveTried.Load(), 0)) {
		return
	}
	if _, ok := cloakInstalled(); !ok {
		return
	}
	hdhavenKeepAliveTried.Store(now.Unix())
	// 结果与失败原因由 hdhavenWebOpts 记日志
	_ = hdhavenWebOpts("Cookie 保活", hdhavenOpts{login: true, quiet: true}, 90*time.Second, func(c *hdhavenCaller) error { return nil })
}
