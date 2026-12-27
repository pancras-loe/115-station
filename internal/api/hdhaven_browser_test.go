//go:build hdhavenbrowser

package api

// 真浏览器 + 本地假站点：核对 Cookie 写入 / 读回 / 失效标记、账密没过人机验证时马上停并退到 Cookie。
// 不访问真站点（域名全映射到本机）。不进 CI（要浏览器）：
//
//	HDHAVEN_BROWSER="C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" go test -tags hdhavenbrowser -run HdhavenBrowser ./internal/api/ -v

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// verifyHDHProof 按栖影线上规则校验 X-HDH-Proof（ts.nonce.b64url(r||s)）
func verifyHDHProof(pub *ecdsa.PublicKey, method, path, header string) error {
	if pub == nil {
		return errors.New("未绑定设备公钥")
	}
	parts := strings.Split(header, ".")
	if len(parts) != 3 {
		return fmt.Errorf("X-HDH-Proof 格式不对: %q", header)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return fmt.Errorf("签名长度不对: len=%d err=%v", len(sig), err)
	}
	payload := fmt.Sprintf("%s\n%s\n%s\n%s", strings.ToUpper(method), path, parts[0], parts[1])
	sum := sha256.Sum256([]byte(payload))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return errors.New("ECDSA 验签未通过")
	}
	return nil
}

// TestHdhavenBrowserDeviceProofAndTurnstileWait 验证：
//  1. /login 异步延迟渲染 Turnstile 时不会抢跑提交；
//  2. 登录时站点写入 IndexedDB（hdh_security_v1/keys/device_p256）后，window.__s115hdh 自动附加有效 X-HDH-Proof；
//  3. 遇到 409 SESSION_PROOF_CLOCK 时自动校准时钟并重试成功。
func TestHdhavenBrowserDeviceProofAndTurnstileWait(t *testing.T) {
	bin := os.Getenv("HDHAVEN_BROWSER")
	if bin == "" {
		t.Skip("没设 HDHAVEN_BROWSER")
	}
	newRuntimeStateTestHandler(t)
	oldNote := hdhavenExitNote
	hdhavenExitNote = func() string { return "测试线路" }
	t.Cleanup(func() { hdhavenExitNote = oldNote; hdhavenCaptchaFailed.Store(0) })

	var mu sync.Mutex
	var boundPub *ecdsa.PublicKey
	var checkinAttempts atomic.Int32

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/registration-config":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"data":{"registration_open":false,"turnstile_site_key":"mock-site-key"}}`)
		case "/api/auth/login":
			dk := r.Header.Get("X-HDH-Device-Key")
			der, err := base64.RawURLEncoding.DecodeString(dk)
			if err != nil {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"success":false,"message":"bad device key: %v"}`, err)
				return
			}
			parsed, err := x509.ParsePKIXPublicKey(der)
			if err != nil {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"success":false,"message":"parse spki: %v"}`, err)
				return
			}
			pub, ok := parsed.(*ecdsa.PublicKey)
			if !ok {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"success":false,"message":"not ecdsa"}`)
				return
			}
			mu.Lock()
			boundPub = pub
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "bound-sess", Path: "/", HttpOnly: true, Secure: true})
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"data":{"ok":true}}`)
		case "/api/auth/me":
			ck, err := r.Cookie("session")
			if err != nil || ck.Value != "bound-sess" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"success":false,"code":"UNAUTHORIZED","message":"未登录"}`)
				return
			}
			mu.Lock()
			pub := boundPub
			mu.Unlock()
			if err := verifyHDHProof(pub, r.Method, r.URL.Path, r.Header.Get("X-HDH-Proof")); err != nil {
				w.WriteHeader(401)
				fmt.Fprintf(w, `{"success":false,"code":"UNAUTHORIZED","message":"登录凭证缺少设备签名，请重新登录 (%v)"}`, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"data":{"id":"42","username":"pancras","points":123}}`)
		case "/api/account/checkin":
			mu.Lock()
			pub := boundPub
			mu.Unlock()
			if err := verifyHDHProof(pub, r.Method, r.URL.Path, r.Header.Get("X-HDH-Proof")); err != nil {
				w.WriteHeader(401)
				fmt.Fprintf(w, `{"success":false,"message":"bad proof: %v"}`, err)
				return
			}
			if checkinAttempts.Add(1) == 1 {
				w.WriteHeader(409)
				fmt.Fprintf(w, `{"success":false,"code":"SESSION_PROOF_CLOCK","server_time":%d,"message":"clock skew"}`, time.Now().UnixMilli())
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"success":true,"data":{"earned":5,"points":128}}`)
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><html><body>
<form id="f">
  <div id="err" role="alert"></div>
  <input id="username" name="username">
  <input id="password" name="password" type="password">
  <div id="slot"></div>
  <button type="submit">登录</button>
</form>
<script>
let token = '';
setTimeout(() => {
  const inp = document.createElement('input');
  inp.type = 'hidden';
  inp.name = 'cf-turnstile-response';
  document.getElementById('slot').appendChild(inp);
  setTimeout(() => { token = 'mock-turnstile-ok'; inp.value = token; }, 800);
}, 1200);
function b64url(bytes) {
  let s = ''; for (let i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}
async function ensureDevKey() {
  const db = await new Promise((res, rej) => {
    const req = indexedDB.open('hdh_security_v1', 1);
    req.onupgradeneeded = () => { if (!req.result.objectStoreNames.contains('keys')) req.result.createObjectStore('keys'); };
    req.onsuccess = () => res(req.result); req.onerror = () => rej(req.error);
  });
  const pair = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign', 'verify']);
  const spki = b64url(new Uint8Array(await crypto.subtle.exportKey('spki', pair.publicKey)));
  await new Promise((res, rej) => {
    const tx = db.transaction('keys', 'readwrite');
    tx.objectStore('keys').put({ privateKey: pair.privateKey, publicKeySpki: spki }, 'device_p256');
    tx.oncomplete = () => res(); tx.onerror = () => rej(tx.error);
  });
  db.close();
  return spki;
}
document.getElementById('f').addEventListener('submit', async (e) => {
  e.preventDefault();
  if (!token) { document.getElementById('err').textContent = '请先完成人机验证'; return; }
  const spki = await ensureDevKey();
  const r = await fetch('/api/auth/login', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', 'X-HDH-Device-Key': spki },
    body: JSON.stringify({ username: document.getElementById('username').value, password: document.getElementById('password').value, turnstile_token: token }),
  });
  if (r.ok) location.replace('/');
});
</script></body></html>`)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<title>home</title>home`)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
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
	if err := c.openHome(); err != nil {
		t.Fatal(err)
	}
	cfg := &hdhavenCfg{Username: "pancras", Password: "secret", AuthMode: "password"}
	me, err := c.ensureLogin(cfg)
	if err != nil {
		t.Fatalf("账密登录 + 设备签名失败: %v", err)
	}
	if me.Username != "pancras" || me.Points != 123 {
		t.Fatalf("账号信息不对: %+v", me)
	}
	raw, err := c.do("POST", "/api/account/checkin", nil)
	if err != nil {
		t.Fatalf("带时钟校准重试的签到失败: %v", err)
	}
	if !strings.Contains(string(raw), `"earned":5`) || checkinAttempts.Load() != 2 {
		t.Fatalf("签到返回或重试次数不对: attempts=%d body=%s", checkinAttempts.Load(), string(raw))
	}
}
