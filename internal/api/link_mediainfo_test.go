package api

// /api/emby/mediaInfo 的行为约束（link_mediainfo.go）。
//
// 这些用例守的是设计文档 §5.0 / H5 的几条硬约束，不是「跑通就行」：
// 单库绝不能返回 probePath、probePath 不能回显请求路径、挂载没文件要降级、
// 过期缓存要当没有。任何一条破了都是线上事故（单库用户行为被改变 / ffprobe 必失败）

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// mediainfoTestEnv 一套测试环境：媒体根 / 挂载根都是临时目录
type mediainfoTestEnv struct {
	h       *Handler
	root    string // 媒体根（本地，容器内是 /media）
	mount   string // 挂载根（本地模拟 /mnt/cloudnas/...）
	embyPre string // Emby 视角前缀（容器内是 /mnt/share1）
}

// setupMediaInfoEnv 建库、建配置。lib 由调用方给（Local / SyncMode / MountRoot）
func setupMediaInfoEnv(t *testing.T, libs ...model.Library) *mediainfoTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	newTestDB(t, "mediainfo.db")
	resetMediaInfoMountCache()

	env := &mediainfoTestEnv{root: t.TempDir(), mount: t.TempDir(), embyPre: "/mnt/share1"}
	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	notifyConfigSource = cfg
	t.Cleanup(func() { notifyConfigSource = nil })
	env.h = &Handler{DB: model.DB, Config: cfg}

	// 媒体根：单元测试走 mediaRootLegacyForTests，读 full.local_path
	full, _ := json.Marshal(map[string]string{"local_path": filepath.ToSlash(env.root)})
	if err := model.DB.Create(&model.Setting{Key: "full", Value: string(full)}).Error; err != nil {
		t.Fatal(err)
	}
	// path_mapping 与线上同形：<本地绝对路径>#<Emby 里的前缀>
	if err := cfg.SaveSetting("emby", `{"server_url":"http://e:8096","api_key":"k","path_mapping":`+
		jsonStr(filepath.ToSlash(env.root)+"#"+env.embyPre)+`}`); err != nil {
		t.Fatal(err)
	}
	// token：与 webhook 同一个配置项
	if err := cfg.SaveSetting("emby-notify", `{"token":"tk"}`); err != nil {
		t.Fatal(err)
	}

	for i := range libs {
		if libs[i].MountRoot != "" && libs[i].MountRoot == "MOUNT" {
			libs[i].MountRoot = env.mount
		}
		if libs[i].Name == "" {
			libs[i].Name = libs[i].Local
		}
		if libs[i].Cid == "" {
			libs[i].Cid = "100"
		}
		if err := model.DB.Create(&libs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	forgetLibraries()
	t.Cleanup(forgetLibraries)
	return env
}

// jsonStr 转成 JSON 字符串字面量（省得手写转义）
func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// resetMediaInfoMountCache 挂载存在性是包级缓存，用例之间必须清掉
// （否则前一个用例的「没有这个文件」会被后一个用例当成真的没有）
func resetMediaInfoMountCache() {
	mediaInfoMountCache.Lock()
	mediaInfoMountCache.m = nil
	mediaInfoMountCache.Unlock()
}

// embyPath 媒体根下的相对路径 → Emby 视角路径
func (e *mediainfoTestEnv) embyPath(rel string) string {
	return e.embyPre + "/" + rel
}

// writeFile 在 base 下按相对路径落一个文件
func writeFile(t *testing.T, base, rel string) string {
	t.Helper()
	p := filepath.Join(base, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// get 用 Emby 路径发一次 GET（路径里常有空格与括号，必须交给 url.Values 编码）
func (e *mediainfoTestEnv) get(embyPath, token string) (int, map[string]any, string) {
	q := url.Values{}
	if embyPath != "" {
		q.Set("path", embyPath)
	}
	if token != "" {
		q.Set("token", token)
	}
	return e.do("/emby/mediaInfo?" + q.Encode())
}

// do 按完整 URL 发一次 GET，返回状态码与解析后的 JSON
func (e *mediainfoTestEnv) do(rawURL string) (int, map[string]any, string) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, rawURL, nil)
	e.h.EmbyMediaInfo(c)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

// seedProbe 写一条台账 + 一条探测缓存（Info 里一视频一音频）
func seedProbe(t *testing.T, rel, pickcode string, probedAt time.Time) {
	t.Helper()
	if err := model.DB.Create(&model.SyncedFile{
		FileID: "fid-" + pickcode, PickCode: pickcode, RelPath: rel, Kind: "video", Size: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	info := `{"container":"mkv","video":{"codec":"hevc","width":3840,"height":2160,"bit_depth":10},` +
		`"audios":[{"codec":"dtshd_ma","channels":8,"lang":"eng","default":true,"name":"Surround"},` +
		`{"codec":"aac","channels":2,"lang":"chi"}]}`
	if err := model.DB.Create(&model.MediaProbe{
		Key: "pc:" + pickcode, Name: rel, Info: info, ProbedAt: probedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

// ---------- 约束 1 / 2 / 3：probePath 的来源与降级 ----------

// dual 库、挂载内有同名 mkv → probe，且 probePath 是挂载路径（绝不回显 /mnt/share1）
func TestMediaInfoProbeUsesMountPath(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "dual", MountRoot: "MOUNT"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel) // 本地只放 strm（真实情况就是这样）
	want := writeFile(t, env.mount, "电影/某片 (2020)/某片.mkv")

	code, out, body := env.get(env.embyPath(rel), "tk")
	if code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	if out["mode"] != mediaInfoModeProbe {
		t.Fatalf("dual 库且挂载有文件，应 probe：%s", body)
	}
	if got := out["probePath"]; filepath.ToSlash(got.(string)) != filepath.ToSlash(want) {
		t.Fatalf("probePath 必须是挂载内真实文件 %s，实际 %v", want, got)
	}
	if strings.HasPrefix(out["probePath"].(string), env.embyPre) {
		t.Fatalf("把请求路径当成 probePath 了（送进 ffprobe 必失败）：%v", out["probePath"])
	}
	if out["libSyncMode"] != "dual" {
		t.Fatalf("libSyncMode 应透传 dual：%s", body)
	}
}

// 单库条目即使 MountRoot 里有文件，也绝不能返回 probe（H5：单库用户行为零变化）
func TestMediaInfoSingleLibNeverProbes(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "strm302", MountRoot: "MOUNT"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)
	writeFile(t, env.mount, "电影/某片 (2020)/某片.mkv") // 文件真的在，也不许给

	code, out, body := env.get(env.embyPath(rel), "tk")
	if code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	if out["mode"] == mediaInfoModeProbe {
		t.Fatalf("单库返回了 probePath，破坏「单库用户行为零变化」：%s", body)
	}
	if _, ok := out["probePath"]; ok {
		t.Fatalf("单库响应里不该出现 probePath 字段：%s", body)
	}
	if out["mode"] != mediaInfoModeNone {
		t.Fatalf("既没挂载副本也没缓存，应 none：%s", body)
	}
}

// dual 库但挂载里没有对应文件 → 降级 none（约束 3）
func TestMediaInfoDualWithoutMountFileFallsBack(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "dual", MountRoot: "MOUNT"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)

	_, out, body := env.get(env.embyPath(rel), "tk")
	if out["mode"] != mediaInfoModeNone {
		t.Fatalf("挂载里没文件又没缓存，应 none：%s", body)
	}
}

// ---------- 约束 4：缓存与 TTL ----------

// 缓存命中 → cached，轨道映射成 Emby 口径（index 从 0 连续、type 用英文枚举名）
func TestMediaInfoCachedStreams(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "strm302"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)
	seedProbe(t, rel, "pc1", time.Now().Add(-time.Hour))

	_, out, body := env.get(env.embyPath(rel), "tk")
	if out["mode"] != mediaInfoModeCached {
		t.Fatalf("单库有缓存，应 cached：%s", body)
	}
	streams, _ := out["mediaStreams"].([]any)
	if len(streams) != 3 {
		t.Fatalf("1 视频 + 2 音轨，应 3 条：%s", body)
	}
	for i, raw := range streams {
		s, _ := raw.(map[string]any)
		if int(s["index"].(float64)) != i {
			t.Fatalf("index 必须从 0 连续，第 %d 条是 %v：%s", i, s["index"], body)
		}
		// 契约 12 项一个都不能少（缺了插件不会崩，但客户端看不到轨道细节）
		for _, k := range []string{"index", "type", "codec", "language", "title", "displayTitle",
			"isDefault", "isForced", "isExternal", "width", "height", "bitRate"} {
			if _, ok := s[k]; !ok {
				t.Fatalf("第 %d 条缺字段 %q：%s", i, k, body)
			}
		}
	}
	video, _ := streams[0].(map[string]any)
	if video["type"] != "Video" || video["codec"] != "hevc" || video["width"].(float64) != 3840 {
		t.Fatalf("视频轨映射不对：%v", video)
	}
	audio, _ := streams[1].(map[string]any)
	// mediaprobe 把 DTS-HD MA 叫 dtshd_ma，ffprobe/Emby 一律叫 dts，必须合回去
	if audio["type"] != "Audio" || audio["codec"] != "dts" || audio["language"] != "eng" || audio["isDefault"] != true {
		t.Fatalf("音轨映射不对：%v", audio)
	}
}

// 缓存过期 → 当没有（宁可让 Emby 自己探，也不给旧数据）
func TestMediaInfoExpiredCacheIgnored(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "strm302"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)
	seedProbe(t, rel, "old1", time.Now().Add(-mediaInfoCacheTTL-time.Hour))

	_, out, body := env.get(env.embyPath(rel), "tk")
	if out["mode"] != mediaInfoModeNone {
		t.Fatalf("过期缓存应忽略，实际 %v：%s", out["mode"], body)
	}
}

// 只记了「读失败」的缓存行不算命中：会把失败当成功回给插件
func TestMediaInfoFailedProbeRowIsNotCache(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "strm302"})
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)
	if err := model.DB.Create(&model.SyncedFile{
		FileID: "fid-f1", PickCode: "f1", RelPath: rel, Kind: "video",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := model.DB.Create(&model.MediaProbe{
		Key: "pc:f1", Err: "不支持的格式", ProbedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	_, out, body := env.get(env.embyPath(rel), "tk")
	if out["mode"] != mediaInfoModeNone {
		t.Fatalf("失败行不该当缓存，实际 %v：%s", out["mode"], body)
	}
}

// ---------- 鉴权与参数 ----------

// token 与 webhook 共用同一份判断：错 token 一律 401，绝不降级放行
func TestMediaInfoTokenRequired(t *testing.T) {
	env := setupMediaInfoEnv(t)
	rel := "Strms/电影/某片 (2020)/某片.strm"
	writeFile(t, env.root, rel)

	if code, _, body := env.get(env.embyPath(rel), ""); code != http.StatusUnauthorized {
		t.Fatalf("不带 token 应 401，实际 %d：%s", code, body)
	}
	if code, _, _ := env.get(env.embyPath(rel), "bad"); code != http.StatusUnauthorized {
		t.Fatalf("错 token 应 401，实际 %d", code)
	}
	if code, _, _ := env.get(env.embyPath(rel), "tk"); code != http.StatusOK {
		t.Fatalf("对 token 应 200，实际 %d", code)
	}
	// 本站根本没配 token 时也要拒（此前可空 = 谁都能伪造请求）
	if err := env.h.Config.SaveSetting("emby-notify", "{}"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := env.get(env.embyPath(rel), "tk"); code != http.StatusUnauthorized {
		t.Fatalf("没配 token 应 401，实际 %d", code)
	}
}

// 缺 path → 400；路径不在媒体根映射内 → 200 + none（正常降级，不制造重试风暴）
func TestMediaInfoPathHandling(t *testing.T) {
	env := setupMediaInfoEnv(t)
	if code, _, _ := env.get("", "tk"); code != http.StatusBadRequest {
		t.Fatalf("缺 path 应 400，实际 %d", code)
	}
	code, out, body := env.do("/emby/mediaInfo?path=/somewhere/else/x.strm&token=tk")
	if code != http.StatusOK || out["mode"] != mediaInfoModeNone {
		t.Fatalf("库外路径应 200 + none，实际 %d %v：%s", code, out["mode"], body)
	}
}

// 诊断计数：三种 mode 各记一笔，够 /api/emby/mediaInfo/stats 用
func TestMediaInfoDiagCounts(t *testing.T) {
	env := setupMediaInfoEnv(t, model.Library{Local: "Strms", SyncMode: "dual", MountRoot: "MOUNT"})
	probeRel := "Strms/电影/A/A.strm"
	writeFile(t, env.root, probeRel)
	writeFile(t, env.mount, "电影/A/A.mkv")

	cachedRel := "Strms/电影/B/B.strm"
	writeFile(t, env.root, cachedRel)
	seedProbe(t, cachedRel, "pcb", time.Now())

	mediaInfoDiag.Lock()
	mediaInfoDiag.total = nil
	mediaInfoDiag.n, mediaInfoDiag.next = 0, 0
	mediaInfoDiag.Unlock()

	env.get(env.embyPath(probeRel), "tk")
	env.get(env.embyPath(cachedRel), "tk")
	env.get(env.embyPath("Strms/电影/没有这个/N.strm"), "tk")

	total, recent, p50, _ := mediaInfoDiagSnapshot()
	if total[mediaInfoModeProbe] != 1 || total[mediaInfoModeCached] != 1 || total[mediaInfoModeNone] != 1 {
		t.Fatalf("三种 mode 应各 1 次：%v", total)
	}
	if len(recent) != 3 || recent[2].Mode != mediaInfoModeNone {
		t.Fatalf("环形缓冲应按时间正序留 3 条：%+v", recent)
	}
	if p50 < 0 {
		t.Fatalf("耗时分位不该是负数：%v", p50)
	}
}
