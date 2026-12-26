//go:build hdhavenbrowser

package api

// 真浏览器 + 本地假站点：核对 Cookie 写入 / 读回 / 失效标记、账密没过人机验证时马上停并退到 Cookie。
// 不访问真站点（域名全映射到本机）。不进 CI（要浏览器）：
//
//	HDHAVEN_BROWSER="C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" go test -tags hdhavenbrowser -run HdhavenBrowser ./internal/api/ -v

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
)

func TestHdhavenBrowserLogin(t *testing.T) {
	bin := os.Getenv("HDHAVEN_BROWSER")
	if bin == "" {
		t.Skip("没设 HDHAVEN_BROWSER")
	}
	newRuntimeStateTestHandler(t)
	oldNote := hdhavenExitNote
	hdhavenExitNote = func() string { return "测试线路" }
	t.Cleanup(func() { hdhavenExitNote = oldNote; hdhavenCaptchaFailed.Store(0) })

	var valid atomic.Value // 站点现在认的会话
	valid.Store("one")
	var loginPages atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "challenges.cloudflare.com") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<p>驗證失敗</p><p>疑難排解</p>`)
			return
		}
		switch r.URL.Path {
		case "/api/auth/me":
			ck, err := r.Cookie("session")
			if err != nil || ck.Value != valid.Load() {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"success":false,"code":"UNAUTHORIZED"}`)
				return
			}
			valid.Store("rotated") // 站点轮换会话
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "rotated", Path: "/", HttpOnly: true, Secure: true})
			fmt.Fprint(w, `{"success":true,"data":{"id":"1","username":"demo","points":7}}`)
		case "/login":
			loginPages.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<form><input id="username"><input id="password" type="password"><input type="hidden" name="cf-turnstile-response"></form><iframe src="https://challenges.cloudflare.com/x" width=300 height=80></iframe>`)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<title>home</title>home`)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	// 全新用户目录先写好这一项，免得 Edge / Chrome 对 Windows 账户做空密码探测
	if err := os.WriteFile(filepath.Join(dir, "Local State"), []byte(`{"password_manager":{"os_password_blank":false,"os_password_last_changed":"9223372036854775807"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	addr := srv.Listener.Addr().String()
	l := launcher.New().Bin(bin).Leakless(false).Headless(true).UserDataDir(dir).Set("ignore-certificate-errors").
		Set("host-resolver-rules", "MAP * "+addr)
	u, err := l.Launch()
	if err != nil {
		t.Fatal(err)
	}
	b := rod.New().ControlURL(u).NoDefaultDevice()
	if err := b.Connect(); err != nil {
		t.Fatal(err)
	}
	defer func() { b.Close(); time.Sleep(time.Second) }()
	c := &hdhavenCaller{p: b.MustPage("about:blank").Timeout(60 * time.Second)}

	// 账密过不了验证 → 马上停 → Cookie 兜底
	cfg := &hdhavenCfg{Username: "demo", Password: "pw", AuthMode: "both", Cookie: "session=one"}
	if err := c.openHome(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	me, err := c.ensureLogin(cfg)
	if err != nil || me.Points != 7 {
		t.Fatalf("兜底没成: %+v %v", me, err)
	}
	if d := time.Since(start); d > 15*time.Second || loginPages.Load() != 1 || hdhavenCaptchaCooling() == nil {
		t.Errorf("早停不对：用时 %s，登录页 %d 次", d, loginPages.Load())
	}
	c.saveSession(cfg)
	st := loadHdhavenState()
	if len(st.Live) != 1 || st.Live[0].Value != "rotated" || st.Session != cfg.cookieSession() {
		t.Fatalf("轮换后的 Cookie 没存对（%d 条）", len(st.Live))
	}

	// 浏览器里的登录态丢了：用存下的最新值登回来，冷却期内不再碰登录页
	if err := hdhavenClearCookies(c.p); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ensureLogin(cfg); err != nil {
		t.Fatalf("用轮换后的值没登回来: %v", err)
	}
	if loginPages.Load() != 1 {
		t.Error("冷却期内又去了登录页")
	}

	// 站点不认了：标记失效，之后直接拦下
	valid.Store("gone")
	only := &hdhavenCfg{AuthMode: "cookie", Cookie: cfg.Cookie}
	if _, err := c.ensureLogin(only); !errors.Is(err, errHdhavenCookieBad) || hdhavenLoginBlocked(only) == nil {
		t.Errorf("应判失效: %v", err)
	}
}
