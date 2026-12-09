package api

// 「已发送」路径台账（medianotifsent.go）的用例。
//
// 守的行为是 2026-12-06 现场：Emby 重启后扫库整批重推 library.new，
// 同一批片间隔远超 mergeKey 的 10 分钟窗口，每波都发 TG 卡。
// 台账按路径 7 天拦截；新片/新集（新路径）必须放行。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"115-station/internal/config"
	"115-station/internal/model"
)

// sentPathTestEnv 台账测试的公共环境（notifyConfigSource 必须就位才能落盘）
func sentPathTestEnv(t *testing.T) *config.Config {
	t.Helper()
	newTestDB(t, "sentpaths.db")
	cfg := &config.Config{DataDir: t.TempDir(), ConfigDir: t.TempDir()}
	notifyConfigSource = cfg
	t.Cleanup(func() { notifyConfigSource = nil })
	resetSentPathsForTests()
	t.Cleanup(resetSentPathsForTests)
	return cfg
}

// Emby 重启重推：同一部片两条事件间隔超过 10 分钟（sent 窗口已过期）→
// 第二条被路径台账拦下。这里直接验证台账判定本身 + 发卡后的记录链路
func TestSentPathBlocksRepushAfterWindow(t *testing.T) {
	sentPathTestEnv(t)

	local := "/media/电影/国际机场 (1970)/国际机场.strm"
	if embySentPathEcho(local) {
		t.Fatal("还没发过卡，不该命中台账")
	}
	// 第一次发卡：FlushMediaNotif 里 markSentPaths 的等价动作
	markSentPaths([]string{local})
	if !embySentPathEcho(local) {
		t.Fatal("发卡后同路径应命中台账")
	}
	// 模拟 10 分钟窗口过期后 Emby 重推同一部片（路径不变）
	if !embySentPathEcho(local) {
		t.Fatal("窗口过期后重推，台账应仍然拦住（7 天内）")
	}
}

// 已发过 S01 卡，新集 E09 到达（新路径）→ 放行
func TestSentPathAllowsNewEpisode(t *testing.T) {
	sentPathTestEnv(t)
	markSentPaths([]string{
		"/media/剧集/异人之下 (2023)/Season 1/异人之下.S01E01.strm",
	})
	if !embySentPathEcho("/media/剧集/异人之下 (2023)/Season 1/异人之下.S01E01.strm") {
		t.Fatal("已发路径应命中")
	}
	if embySentPathEcho("/media/剧集/异人之下 (2023)/Season 1/异人之下.S01E09.strm") {
		t.Fatal("新集（新路径）应放行，不能被同目录的已发记录误拦")
	}
}

// 同名不同年两部片（翻拍）→ 各自路径独立，互不拦截
func TestSentPathIndependentPerPath(t *testing.T) {
	sentPathTestEnv(t)
	old := "/media/电影/国际机场 (1970)/国际机场.strm"
	new := "/media/电影/国际机场 (1975)/国际机场.strm"
	markSentPaths([]string{old})
	if !embySentPathEcho(old) {
		t.Fatal("已发路径应命中")
	}
	if embySentPathEcho(new) {
		t.Fatal("同名不同年是另一部片（另一条路径），不应被拦")
	}
}

// 目录口径：卡片记片目目录，Emby 重推里面的 .strm —— 也要拦
func TestSentPathMatchesDirectoryPrefix(t *testing.T) {
	sentPathTestEnv(t)
	dir := "/media/电影/国际机场 (1970)"
	markSentPaths([]string{dir})
	if !embySentPathEcho(dir+"/国际机场.strm") {
		t.Fatal("台账记目录、事件报目录下的 strm，应命中")
	}
	// 反向不拦：事件报的是目录本身的上层（分类目录），不能把别的片也吞了
	if embySentPathEcho("/media/电影") {
		t.Fatal("事件路径比台账路径浅（覆盖其他片），不应命中")
	}
}

// 路径归一与持久化：反斜杠、尾斜杠都能对上；跨实例（重启）从 setting 读回
func TestSentPathNormalizeAndPersist(t *testing.T) {
	cfg := sentPathTestEnv(t)
	markSentPaths([]string{`/media\电影\国际机场 (1970)/`})
	if !embySentPathEcho("/media/电影/国际机场 (1970)") {
		t.Fatal("反斜杠与尾斜杠归一后应命中同一条记录")
	}
	// 落盘：markSentPaths 第一次是紧急写（savedAt 为零 → 立即写）
	raw := cfg.GetSetting(mediaNotifSentPathsKey)
	if raw == "" {
		t.Fatal("台账应已落盘到 setting")
	}
	var v struct {
		Items []sentPathRecord `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil || len(v.Items) == 0 {
		t.Fatalf("setting 内容不对: %q (err=%v)", raw, err)
	}
	// 模拟重启：内存清空、从 setting 读回
	resetSentPathsForTests()
	if !embySentPathEcho("/media/电影/国际机场 (1970)") {
		t.Fatal("重启后应从 setting 恢复台账")
	}
}

// 7 天 TTL：过期条目不再命中（不然换硬盘/重新整理后的同名目录永远发不出卡）
func TestSentPathTTLExpires(t *testing.T) {
	sentPathTestEnv(t)
	// 直接构造一条过期的 setting 记录
	cfg := notifyConfigSource
	old := time.Now().Add(-mediaNotifSentPathTTL - time.Hour)
	b, _ := json.Marshal(struct {
		Items []sentPathRecord `json:"items"`
	}{Items: []sentPathRecord{{Path: "/media/电影/老片 (1960)/老片.strm", At: old.Unix()}}})
	if err := cfg.SaveSetting(mediaNotifSentPathsKey, string(b)); err != nil {
		t.Fatal(err)
	}
	resetSentPathsForTests() // 强制从 setting 重读
	if embySentPathEcho("/media/电影/老片 (1960)/老片.strm") {
		t.Fatal("过期的台账条目应失效")
	}
}

// 端到端：queueEmbyAddedNotif 建卡 → FlushMediaNotif 落台账 → 再来同路径事件被拦。
// 走完整的 webhook 入口（跟线上同一份代码），不是只测台账函数
func TestSentPathEndToEndViaWebhook(t *testing.T) {
	cfg := sentPathTestEnv(t)
	resetMediaNotifQueue(t) // mediaNotif 队列是包级全局：别的用例的卡不能漏进来
	if err := cfg.SaveSetting("emby-notify", `{"token":"tk"}`); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SaveSetting("emby", `{"server_url":"http://e:8096","api_key":"k","path_mapping":"/media#/mnt/share1"}`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	full, _ := json.Marshal(map[string]string{"local_path": filepath.ToSlash(root)})
	if err := model.DB.Create(&model.Setting{Key: "full", Value: string(full)}).Error; err != nil {
		t.Fatal(err)
	}
	// 本地片目目录（Emby 路径 /mnt/share1/... 映射到 root 下）
	movieDir := filepath.Join(root, "电影", "国际机场 (1970)")
	if err := mkAllDirs(movieDir); err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: model.DB, Config: cfg}
	payload := func() map[string]any {
		return map[string]any{
			"Event": "library.new",
			"Item": map[string]any{
				"Id":   "abc", "Name": "国际机场", "Type": "Movie",
				"Path": "/mnt/share1/电影/国际机场 (1970)/国际机场.strm",
			},
		}
	}
 // 从未发送过的手动入库即使有移动标记，也必须能建立首张卡。
 resetEmbyChangeMarks()
 t.Cleanup(resetEmbyChangeMarks)
 markEmbyRenamed("/media/电影/国际机场 (1970)/国际机场.strm")
	// 第一波：建卡入队
	h.queueEmbyAddedNotif(payload())
	mediaNotif.mu.Lock()
	n := len(mediaNotif.items)
	var paths []string
	if n > 0 {
		paths = mediaNotif.items[0].Paths
	}
	mediaNotif.mu.Unlock()
	if n == 0 {
		t.Fatal("第一次事件应建卡")
	}
	if len(paths) == 0 {
		t.Fatal("卡片应带上事件路径（发卡时写台账用）")
	}
	// 发卡（没有配置通知渠道 → 走 webhook-live 分支直接丢弃，但台账必须先落）
	FlushMediaNotif()
	// 第二波（模拟 >10 分钟后 Emby 重启重推）：被台账拦下，不再建卡
	h.queueEmbyAddedNotif(payload())
	mediaNotif.mu.Lock()
	n2 := len(mediaNotif.items)
	mediaNotif.mu.Unlock()
	if n2 != 0 {
		t.Fatalf("同路径重推应被台账拦下，队列里却有 %d 张卡", n2)
	}
}

// mkAllDirs 简单包一下（测试里多处用）
func mkAllDirs(p string) error {
	return os.MkdirAll(p, 0o755)
}
