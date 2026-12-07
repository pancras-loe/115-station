package api

import (
	"net/url"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// setupEmbyProxy 起一个假 Emby（只回 PlaybackInfo）+ 本站反代，返回反代地址与 strm 的绝对路径
func setupEmbyProxy(t *testing.T) (proxyURL, strmPath string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dir := t.TempDir()
	strmPath = filepath.Join(dir, "某片.mkv.strm")
	if err := os.WriteFile(strmPath, []byte("http://旧域名:6060/d/abc123.mkv?/某片.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	emby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(strings.ToLower(r.URL.Path), "/playbackinfo") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []map[string]any{
				{"Path": strmPath, "Protocol": "File", "SupportsDirectStream": true, "SupportsTranscoding": true},
			},
		})
	}))
	t.Cleanup(emby.Close)

	// 真 DB：改写命中后会起一个预取协程打 115 取直链，
	// 传 nil 会在那条协程里 panic（生产上 db 永远不为 nil）
	newTestDB(t, "embyproxy.db")

	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	full, _ := json.Marshal(map[string]string{"local_path": dir})
	if err := cfg.SaveSetting("full", string(full)); err != nil {
		t.Fatal(err)
	}
	oldResolver := playbackLinks
	playbackLinks = newPlaybackLinkResolver(func(_ *gorm.DB, _ *config.Config, pc, ua string) (string, map[string]string, error) {
		return "https://cdn.example/video", map[string]string{"User-Agent": ua}, nil
	})
	t.Cleanup(func() { playbackLinks = oldResolver })
	if err := cfg.SaveSetting("emby", `{"server_url":"`+emby.URL+`","api_key":"k"}`); err != nil {
		t.Fatal(err)
	}
	UpdateEmbyConfig("") // 清掉上一个用例留在包级变量里的地址缓存
	t.Cleanup(func() { UpdateEmbyConfig("") })

	r := gin.New()
	registerEmbyProxy(r, model.DB, cfg)
	front := httptest.NewServer(r)
	t.Cleanup(front.Close)
	return front.URL, strmPath
}

// 拿到改写后的 MediaSources[0]
func fetchRewritten(t *testing.T, url string) map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d: %s", resp.StatusCode, body)
	}
	var out struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	if err := json.Unmarshal(body, &out); err != nil || len(out.MediaSources) == 0 {
		t.Fatalf("响应解析失败: %s", body)
	}
	return out.MediaSources[0]
}

func assertDirectPlay(t *testing.T, ms map[string]any) {
	t.Helper()
	p, _ := ms["Path"].(string)
	// 直链本体 + 域名换成客户端访问反代的地址（X-Original-Host）
	u, err := url.Parse(p)
	if err != nil || !strings.HasSuffix(u.Path, "/d/abc123.mkv") || u.Query().Get("/某片.mkv") == "" && !strings.Contains(p, "?/某片.mkv") {
		t.Fatalf("播放地址不是 STRM 直链: %v (parsed %v)", ms, err)
	}
	if ms["DirectStreamUrl"] != p {
		t.Fatalf("DirectStreamUrl 不一致: %v", ms)
	}
	if ms["SupportsDirectStream"] != true || ms["SupportsDirectPlay"] != false {
		t.Fatalf("客户端没有被引导至可重定向的流入口: %v", ms)
	}
	if ms["SupportsTranscoding"] != false {
		t.Fatalf("Transcoding 没关掉: %v", ms)
	}
}

// /emby 前缀那条：原本就在工作，作为对照组
func TestEmbyProxyRewritesUnderEmbyPrefix(t *testing.T) {
	proxyURL, _ := setupEmbyProxy(t)
	assertDirectPlay(t, fetchRewritten(t, proxyURL+"/emby/Items/1/PlaybackInfo"))
}

// 根路径那条：首页与文档都教用户把服务器地址填成 http://ip:6086/，
// 但它此前是另写的一份反代、没挂 ModifyResponse —— 直连改写整条不生效，
// 播放照样走 Emby 转码
func TestEmbyProxyRewritesAtRootPath(t *testing.T) {
	proxyURL, _ := setupEmbyProxy(t)
	assertDirectPlay(t, fetchRewritten(t, proxyURL+"/Items/1/PlaybackInfo"))
}

// 相对入口沿用客户端的协议，不把旧域名或不可信代理头拼进播放地址。
func TestEmbyProxyRewritesHostToClientAddress(t *testing.T) {
	proxyURL, _ := setupEmbyProxy(t)
	ms := fetchRewritten(t, proxyURL+"/Items/1/PlaybackInfo")
	p, _ := ms["Path"].(string)
	// 直链路径段保留；域名换成客户端访问反代的地址（旧域名被替换是预期）
	if !strings.Contains(p, "/d/abc123.mkv?/某片.mkv") || strings.Contains(p, "旧域名") {
		t.Fatalf("播放地址不是直链本体+客户端域名：%s", p)
	}
}
