package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestParseHdhavenCookies(t *testing.T) {
	got, err := parseHdhavenCookies("Cookie: session=a=b==; csrf_token=x; cf_clearance=zzz; __cf_bm=y")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].Name != "session" || got[0].Value != "a=b==" || !got[0].HTTPOnly || got[1].HTTPOnly {
		t.Errorf("解析不对: %+v", got)
	}
	got, err = parseHdhavenCookies(`[{"name":"session","value":"v","domain":".hdhaven.com","expirationDate":1900000000.5,"sameSite":"lax"},
		{"name":"other","value":"v","domain":".example.com"},{"name":"x","value":"v","domain":"nothdhaven.com"}]`)
	if err != nil || len(got) != 1 || got[0].Name != "session" {
		t.Fatalf("JSON：got %+v, %v", got, err)
	}
	for _, bad := range []string{"", "随便一段话", "[{", "cf_clearance=secretvalue", `[{"name":"a","value":"secretvalue","domain":"example.com"}]`} {
		if _, err := parseHdhavenCookies(bad); err == nil {
			t.Errorf("%q 应当拒收", bad)
		} else if strings.Contains(err.Error(), "secretvalue") {
			t.Errorf("报错里带出了 Cookie 内容: %v", err)
		}
	}
}

func TestHdhavenCookieParam(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if (hdhavenCookie{Name: "a", Value: "b", Expires: 1_700_000_000}).param(now) != nil {
		t.Error("过期的不该写进浏览器")
	}
	p := hdhavenCookie{Name: "a", Value: "b", Domain: ".hdhaven.com"}.param(now)
	if p.Domain != ".hdhaven.com" || float64(p.Expires) <= float64(now.Unix()) || !p.Secure || p.Path != "/" {
		t.Errorf("%+v", p)
	}
	if p := (hdhavenCookie{Name: "__Host-a", Value: "b", Domain: ".hdhaven.com"}).param(now); p.Domain != "" {
		t.Error("__Host- 不许带 Domain")
	}
}

func TestHdhavenAuthModes(t *testing.T) {
	full := hdhavenCfg{Username: "u", Password: "p", Cookie: "a=1"}
	for _, c := range []struct {
		mode     string
		pw, cook bool
	}{{"", true, false}, {"password", true, false}, {"cookie", false, true}, {"both", true, true}, {"乱写", true, false}} {
		cfg := full
		cfg.AuthMode = c.mode
		if cfg.usePassword() != c.pw || cfg.useCookie() != c.cook || !hdhavenConfigured(&cfg) {
			t.Errorf("%q: 账密 %v Cookie %v", c.mode, cfg.usePassword(), cfg.useCookie())
		}
	}
	if hdhavenConfigured(&hdhavenCfg{AuthMode: "cookie", Username: "u", Password: "p"}) {
		t.Error("只用 Cookie 又没贴，不算配置好")
	}
	if !hdhavenConfigured(&hdhavenCfg{AuthMode: "both", Cookie: "a=1"}) {
		t.Error("兜底模式只有 Cookie 也能用")
	}
}

func TestHdhavenSessionFits(t *testing.T) {
	cfg := func(mode string) *hdhavenCfg {
		return &hdhavenCfg{Username: "u", Password: "p", Cookie: "a=1", AuthMode: mode}
	}
	ck := cfg("cookie").cookieSession()
	for _, c := range []struct {
		mode, session string
		want          bool
	}{
		{"password", "", true}, {"both", "", true}, {"cookie", "", false}, // 升级前登的：账密的接着用
		{"password", "p:u", true}, {"both", "p:u", true}, {"cookie", "p:u", false},
		{"password", ck, false}, {"both", ck, true}, {"cookie", ck, true},
		{"password", "p:old", false}, {"both", "p:old", false}, {"cookie", "c:old", false},
	} {
		if got := hdhavenSessionFits(cfg(c.mode), c.session); got != c.want {
			t.Errorf("%s / %q = %v", c.mode, c.session, got)
		}
	}
}

func TestHdhavenKeepAliveDue(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cfg := &hdhavenCfg{AuthMode: "cookie", Cookie: "a=1"}
	ago := func(d time.Duration) hdhavenCookieState { return hdhavenCookieState{OKAt: now.Add(-d).Unix()} }
	never := time.Unix(0, 0)
	if !hdhavenKeepAliveDue(cfg, ago(7*time.Hour), now, never) || hdhavenKeepAliveDue(cfg, ago(time.Hour), now, never) {
		t.Error("该按上次有效的时间算")
	}
	if hdhavenKeepAliveDue(cfg, ago(7*time.Hour), now, now.Add(-10*time.Minute)) {
		t.Error("刚试过的要等一等")
	}
	bad := ago(7 * time.Hour)
	bad.BadFP = hdhavenCookieFP(cfg.Cookie)
	if hdhavenKeepAliveDue(cfg, bad, now, never) {
		t.Error("已失效的不再保活")
	}
	if hdhavenKeepAliveDue(&hdhavenCfg{Username: "u", Password: "p", Cookie: "a=1"}, ago(7*time.Hour), now, never) {
		t.Error("只用账密时不保活")
	}
}

func TestHdhavenCaptcha(t *testing.T) {
	for s, want := range map[string]bool{
		"驗證失敗 / 隱私權 / 說明 / 疑難排解": true, "验证失败": true, "Verification failed / Troubleshoot": true,
		"正在驗證... / 隱私權 / 說明": false, "隱私權 / 說明": false, "Verify you are human": false, "": false,
	} {
		if got := hdhavenCaptchaRejected(s); got != want {
			t.Errorf("%q = %v", s, got)
		}
	}
	t.Cleanup(func() { hdhavenCaptchaFailed.Store(0) })
	hdhavenCaptchaFailed.Store(0)
	if hdhavenCaptchaCooling() != nil {
		t.Error("没失败过不该冷却")
	}
	hdhavenCaptchaFailed.Store(time.Now().Unix())
	if hdhavenCaptchaCooling() == nil {
		t.Error("刚失败应当冷却")
	}
	hdhavenCaptchaFailed.Store(time.Now().Add(-hdhavenCaptchaCool - time.Minute).Unix())
	if hdhavenCaptchaCooling() != nil {
		t.Error("过了冷却应当放行")
	}
}

// 保存接口：老前端只带账密不影响其余项、掩码不覆盖、换 Cookie 清掉失效标记、代理开关写进共用的那一份
func TestHdhavenSaveConfig(t *testing.T) {
	h := newRuntimeStateTestHandler(t)
	gin.SetMode(gin.TestMode)
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/hdhaven/config", bytes.NewBufferString(body))
		h.HdhavenSaveConfig(c)
		return w
	}
	if err := saveRe0Cfg(&re0Cfg{Username: "re0user", Password: "re0pw"}); err != nil {
		t.Fatal(err)
	}
	if w := post(`{"username":"","password":"","auth_mode":"cookie","cookie":"session=one","use_proxy":true}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if rc := loadRe0Cfg(); !rc.UseProxy || rc.Username != "re0user" || rc.Password != "re0pw" {
		t.Errorf("代理开关只该改那一项: %+v", rc)
	}
	cfg := loadHdhavenCfg()
	updateHdhavenState(func(st *hdhavenCookieState) { st.BadFP = hdhavenCookieFP(cfg.Cookie) })
	if !errors.Is(hdhavenLoginBlocked(cfg), errHdhavenCookieBad) {
		t.Error("失效的 Cookie 应当拦下")
	}
	post(`{"username":"","password":"","cookie":"` + settingMask + `"}`)
	if cfg = loadHdhavenCfg(); cfg.Cookie != "session=one" || cfg.AuthMode != "cookie" || hdhavenLoginBlocked(cfg) == nil {
		t.Errorf("掩码 / 没带的项不该改: %+v", cfg)
	}
	if w := post(`{"username":"","password":"","cookie":"cf_clearance=x"}`); w.Code != 400 || loadHdhavenCfg().Cookie != "session=one" {
		t.Errorf("认不出的 Cookie 应当拒收: %d", w.Code)
	}
	post(`{"username":"","password":"","cookie":"session=two"}`)
	if cfg = loadHdhavenCfg(); hdhavenLoginBlocked(cfg) != nil {
		t.Error("换了新的 Cookie 应当放行")
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	h.HdhavenGetConfig(c)
	var out map[string]any
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out["cookie"] != settingMask || out["use_proxy"] != true || strings.Contains(w.Body.String(), "session=two") {
		t.Errorf("读配置不该带出明文: %s", w.Body)
	}
}

func TestHdhavenExitText(t *testing.T) {
	hk := cloakGeo{IP: "1.1.1.1", Country: "HK", Timezone: "Asia/Hong_Kong"}
	if s := hdhavenExitText(hk, true); s != "走代理，栖影看到的出口 1.1.1.1 HK Asia/Hong_Kong" {
		t.Error(s)
	}
	if s := hdhavenExitText(cloakGeo{}, false); !strings.Contains(s, "直连") || !strings.Contains(s, "没查到") {
		t.Error(s)
	}
}
