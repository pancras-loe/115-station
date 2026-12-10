package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// resetLinkServiceTokenCache 清掉 event_token 缓存，避免用例之间互相污染
func resetLinkServiceTokenCache() {
	linkServiceTokenCache.mu.Lock()
	linkServiceTokenCache.token = ""
	linkServiceTokenCache.at = time.Time{}
	linkServiceTokenCache.mu.Unlock()
}

// setupLinkServiceStateFile 写一个临时的 link-service state.json 并指向它，
// 用于开启插件通道。eventToken 为空串表示「文件存在但 event_token 空」
func setupLinkServiceStateFile(t *testing.T, eventToken string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(f, []byte(`{"event_token":"`+eventToken+`"}`), 0o644); err != nil {
		t.Fatalf("写 state.json 失败: %v", err)
	}
	t.Setenv("LINK_SERVICE_STATE_FILE", f)
	resetLinkServiceTokenCache()
}

// ---- event_token 自动发现 ----

func TestLinkServiceEventTokenReadsStateFile(t *testing.T) {
	setupLinkServiceStateFile(t, "tok-abc")
	if got := linkServiceEventToken(); got != "tok-abc" {
		t.Fatalf("event_token 读取不对: %q", got)
	}
	// 命中缓存：改文件不重读
	if err := os.WriteFile(linkServiceStatePath(), []byte(`{"event_token":"tok-new"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := linkServiceEventToken(); got != "tok-abc" {
		t.Fatalf("缓存未生效（TTL 内应返回旧值）: %q", got)
	}
	// 强制重读
	if got := linkServiceEventTokenForce(); got != "tok-new" {
		t.Fatalf("强制重读不对: %q", got)
	}
}

func TestLinkServiceEventTokenEmptyOnMissingFile(t *testing.T) {
	t.Setenv("LINK_SERVICE_STATE_FILE", filepath.Join(t.TempDir(), "nope.json"))
	resetLinkServiceTokenCache()
	if got := linkServiceEventToken(); got != "" {
		t.Fatalf("文件缺失应返回空串: %q", got)
	}
}

func TestLinkServiceEventTokenEmptyOnEmptyField(t *testing.T) {
	setupLinkServiceStateFile(t, "")
	if got := linkServiceEventToken(); got != "" {
		t.Fatalf("event_token 空应返回空串: %q", got)
	}
}

// ---- 出站薄封装 ----

func TestLinkRefreshNotifyDoubleHeadersAndBody(t *testing.T) {
	var mu sync.Mutex
	var gotEmbyToken, gotLinkToken, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotEmbyToken = r.Header.Get("X-Emby-Token")
		gotLinkToken = r.Header.Get("X-Link-Token")
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"Accepted": 1, "Rejected": 0})
	}))
	defer srv.Close()

	err := linkRefreshNotify(srv.URL, "emby-key", "link-token", []linkRefreshItem{
		{Path: "/mnt/share1/a.strm", Action: "added", RestoreMedia: true, ReScrape: false},
	})
	if err != nil {
		t.Fatalf("linkRefreshNotify 失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/api/link/refresh-notify" {
		t.Fatalf("路径不对: %q", gotPath)
	}
	if gotEmbyToken != "emby-key" {
		t.Fatalf("X-Emby-Token 不对: %q", gotEmbyToken)
	}
	if gotLinkToken != "link-token" {
		t.Fatalf("X-Link-Token 不对: %q", gotLinkToken)
	}
	var payload struct {
		Items []linkRefreshItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
		t.Fatalf("请求体解析失败: %v（原文 %s）", err, gotBody)
	}
	if len(payload.Items) != 1 || payload.Items[0].Path != "/mnt/share1/a.strm" ||
		payload.Items[0].Action != "added" || !payload.Items[0].RestoreMedia {
		t.Fatalf("请求体字段不对: %s", gotBody)
	}
}

func TestLinkRefreshNotifyAllRejectedIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"Accepted": 0, "Rejected": 1})
	}))
	defer srv.Close()

	err := linkRefreshNotify(srv.URL, "k", "t", []linkRefreshItem{{Path: "/x", Action: "added"}})
	if err == nil || !strings.Contains(err.Error(), "未受理") {
		t.Fatalf("全量拒绝应报错，实际: %v", err)
	}
}

func TestLinkRefreshNotifyNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if err := linkRefreshNotify(srv.URL, "k", "t", []linkRefreshItem{{Path: "/x", Action: "added"}}); err == nil {
		t.Fatalf("非 2xx 应报错")
	}
}

func TestLinkRefreshNotify401IsTokenInvalid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	if err := linkRefreshNotify(srv.URL, "k", "t", []linkRefreshItem{{Path: "/x", Action: "added"}}); err != errLinkTokenInvalid {
		t.Fatalf("401 应返回 errLinkTokenInvalid，实际: %v", err)
	}
}

func TestLinkRefreshNotifyEmptyArgsIsError(t *testing.T) {
	if err := linkRefreshNotify("", "k", "t", []linkRefreshItem{{Path: "/x", Action: "added"}}); err == nil {
		t.Fatalf("缺 Emby 地址应报错")
	}
	if err := linkRefreshNotify("http://x", "k", "", []linkRefreshItem{{Path: "/x", Action: "added"}}); err == nil {
		t.Fatalf("缺 Link 令牌应报错")
	}
	if err := linkRefreshNotify("http://x", "k", "t", nil); err == nil {
		t.Fatalf("空条目应报错")
	}
}
