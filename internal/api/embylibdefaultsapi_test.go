package api

// N-2：门槛 F-P5-4 —— 假 Emby 缺 VICETK 名字 → 400 + 零回写；恢复名字 → 成功；
// dry_run 零回写。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

type defaultsFakeEmby struct {
	withoutVicetk atomic.Bool
	postCount     atomic.Int64
}

func (f *defaultsFakeEmby) handler() http.Handler {
	g := gin.New()
	g.GET("/Libraries/AvailableOptions", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		savers := []map[string]any{{"Name": "Nfo"}}
		img := []map[string]any{{"Name": "TheMovieDb"}, {"Name": "Image Capture"}}
		meta := []map[string]any{{"Name": "TheMovieDb"}, {"Name": "TheTVDB"}}
		if !f.withoutVicetk.Load() {
			savers = append(savers, map[string]any{"Name": "VICETK NFO"})
			img = append([]map[string]any{{"Name": "VICETK Images"}}, img...)
			meta = append([]map[string]any{{"Name": "VICETK NFO"}}, meta...)
		}
		to := []any{}
		for _, t := range []string{"Movie", "Series", "Season", "Episode", "Person"} {
			to = append(to, map[string]any{"Type": t, "MetadataFetchers": meta, "ImageFetchers": img})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"MetadataSavers": savers, "TypeOptions": to,
			"DefaultLibraryOptions": map[string]any{},
		})
	})))
	g.GET("/Library/VirtualFolders", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"Name": "电影", "ItemId": "2752", "CollectionType": "movies",
				"LibraryOptions": map[string]any{"PreferredMetadataLanguage": "en-US", "TypeOptions": []any{}}},
		})
	})))
	g.POST("/Library/VirtualFolders/LibraryOptions", gin.WrapF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.postCount.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})))
	return g
}

func setupApplyEnv(t *testing.T, fake *defaultsFakeEmby) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	newTestDB(t, "applydefaults.db")
	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	notifyConfigSource = cfg
	t.Cleanup(func() { notifyConfigSource = nil })
	h := &Handler{DB: model.DB, Config: cfg}
	ts := httptest.NewServer(fake.handler())
	t.Cleanup(ts.Close)
	v := `{"server_url":"` + ts.URL + `","api_key":"k","path_mapping":"/media#/mnt/share1"}`
	if err := cfg.SaveSetting("emby", v); err != nil {
		t.Fatal(err)
	}
	if err := model.DB.Save(&model.Setting{Key: "emby", Value: v}).Error; err != nil {
		t.Fatal(err)
	}
	return h
}

func postApply(t *testing.T, h *Handler, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/emby/libraries/apply-defaults", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.EmbyLibApplyDefaults(c)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestN2GateBlocksUnregisteredProvider(t *testing.T) {
	fake := &defaultsFakeEmby{}
	fake.withoutVicetk.Store(true) // 模拟 T02 未部署（avail 里没有 VICETK 名字）
	h := setupApplyEnv(t, fake)

	code, out := postApply(t, h, `{"dry_run":false}`)
	if code != http.StatusBadRequest {
		t.Fatalf("门槛应 400，实际 %d: %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "VICETK Provider 未注册") {
		t.Fatalf("错误文案应指路 T02: %v", out["error"])
	}
	if fake.postCount.Load() != 0 {
		t.Fatalf("门槛拦截后应零回写，实际 POST %d 次", fake.postCount.Load())
	}
	// 对照：恢复 VICETK 名字 → 200 且发生回写
	fake.withoutVicetk.Store(false)
	code, out = postApply(t, h, `{"dry_run":false}`)
	if code != http.StatusOK || out["ok"] == float64(0) {
		t.Fatalf("注册后应成功: %d %v", code, out)
	}
	if fake.postCount.Load() == 0 {
		t.Fatal("注册后应发生回写")
	}
	// dry_run：零 POST
	n := fake.postCount.Load()
	if code, _ := postApply(t, h, `{"dry_run":true}`); code != http.StatusOK {
		t.Fatalf("dry_run 应 200")
	}
	if fake.postCount.Load() != n {
		t.Fatalf("dry_run 不应回写，POST 计数 %d -> %d", n, fake.postCount.Load())
	}
}
