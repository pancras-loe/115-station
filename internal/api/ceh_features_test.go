package api

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"115-station/internal/mediaprobe"
)

func TestDoubanCastMatchCacheAndCircuitBreaker(t *testing.T) {
	newTestDB(t, "douban-cast-test.db")

	oldHook := doubanFetchHook
	t.Cleanup(func() {
		doubanFetchHook = oldHook
		doubanMu.Lock()
		doubanBlockedUntil = time.Time{}
		doubanMu.Unlock()
	})

	calls := 0
	doubanFetchHook = func(title, year, kind string) ([]doubanCelebrity, error) {
		calls++
		return []doubanCelebrity{
			{Name: "汤姆·汉克斯", LatinName: "Tom Hanks", Role: cleanDoubanRole("饰 阿甘"), Job: "Actor"},
			{Name: "罗伯特·泽米吉斯", LatinName: "Robert Zemeckis", Job: "Director"},
		}, nil
	}

	r := &personRunner{cfg: personFillCfg{DoubanCast: true}}
	item := embyTitleItem{ID: "m1", Name: "阿甘正传", Type: "Movie", ProductionYear: 1994}
	cels := r.doubanCastOf(item)
	if calls != 1 || len(cels) != 2 {
		t.Fatalf("首次应拉取 1 次并得 2 人: calls=%d len=%d", calls, len(cels))
	}
	c, ok := matchDoubanPerson(cels, "Tom Hanks", "Actor")
	if !ok || c.Name != "汤姆·汉克斯" || c.Role != "阿甘" {
		t.Fatalf("豆瓣匹配结果不符: ok=%v c=%+v", ok, c)
	}

	// 新 runner（清内存缓存）应直接命中 SQLite 缓存，不再调远端
	r2 := &personRunner{cfg: personFillCfg{DoubanCast: true}}
	cels2 := r2.doubanCastOf(item)
	if calls != 1 || len(cels2) != 2 {
		t.Fatalf("二次应命中 SQLite 缓存: calls=%d len=%d", calls, len(cels2))
	}

	// 触发 403 熔断后，新片目应直接跳过不发请求
	doubanTripBlock(403)
	if !doubanIsBlocked() {
		t.Fatal("触发 403 后应处于熔断状态")
	}
	cels3 := r2.doubanCastOf(embyTitleItem{ID: "m2", Name: "泰坦尼克号", Type: "Movie", ProductionYear: 1997})
	if calls != 1 || len(cels3) != 0 {
		t.Fatalf("熔断期不应发请求: calls=%d len=%d", calls, len(cels3))
	}
}

func TestDoubanPriorToAIRoles(t *testing.T) {
	newTestDB(t, "douban-before-ai.db")

	oldDouban, oldCfg, oldChat := doubanFetchHook, personAICfgHook, personAIChatHook
	t.Cleanup(func() {
		doubanFetchHook = oldDouban
		personAICfgHook = oldCfg
		personAIChatHook = oldChat
		doubanMu.Lock()
		doubanBlockedUntil = time.Time{}
		doubanMu.Unlock()
	})

	doubanFetchHook = func(title, year, kind string) ([]doubanCelebrity, error) {
		return []doubanCelebrity{
			{Name: "汤姆·汉克斯", LatinName: "Tom Hanks", Role: "阿甘", Job: "Actor"},
		}, nil
	}
	var aiInput string
	personAICfgHook = func() *aiRecognizeCfg {
		return &aiRecognizeCfg{URL: "http://mock", Model: "test"}
	}
	personAIChatHook = func(cfg aiRecognizeCfg, messages []map[string]string, maxTokens int, timeout time.Duration) (string, error) {
		aiInput = messages[1]["content"]
		return `{"Jenny Curran":"珍妮·库兰"}`, nil
	}

	r := &personRunner{
		cfg: personFillCfg{DoubanCast: true, RoleTranslate: true, MaxCast: 10},
	}
	title := embyTitleItem{
		ID:   "m1",
		Name: "阿甘正传",
		Type: "Movie",
		People: []embyPersonRef{
			{ID: "p1", Name: "Tom Hanks", Type: "Actor", Role: "Forrest Gump"},
			{ID: "p2", Name: "Robin Wright", Type: "Actor", Role: "Jenny Curran"},
		},
	}
	// 无 Emby 服务器只验证角色表：豆瓣命中 Forrest Gump，AI 只收到 Jenny Curran
	r.uidLoaded, r.uidErr = true, os.ErrNotExist
	roleMap := r.syncTitleRoles(title)
	if roleMap["Forrest Gump"] != "阿甘" || roleMap["Jenny Curran"] != "珍妮·库兰" {
		t.Fatalf("期望豆瓣+AI 合并译名: %+v", roleMap)
	}
	if strings.Contains(aiInput, "Forrest Gump") {
		t.Fatalf("豆瓣已命中的角色名不应再送 AI 消耗额度: aiInput=%s", aiInput)
	}
}

func TestEnsureNFOLockData(t *testing.T) {
	movie := "<movie>\n  <title>阿甘正传</title>\n</movie>\n"
	got := ensureNFOLockData(movie)
	if !strings.Contains(got, "<lockdata>true</lockdata>") || !strings.HasSuffix(got, "</movie>\n") {
		t.Fatalf("应在 </movie> 前插入 lockdata: %s", got)
	}
	existing := "<tvshow><title>绝命毒师</title><lockdata>false</lockdata></tvshow>"
	got2 := ensureNFOLockData(existing)
	if !strings.Contains(got2, "<lockdata>true</lockdata>") || strings.Contains(got2, "false") {
		t.Fatalf("应把已有 lockdata 替换为 true: %s", got2)
	}
}

// buildMinimalMP4 构造最小合法 MP4 文件（含 avc1 1920x1080 视频轨），用于离线验证本地挂载直探
func buildMinimalMP4() []byte {
	box := func(typ string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], payload)
		return out
	}
	// visual sample entry (avc1): 6 reserved + 2 data_ref_idx + 16 predef/reserved + 2 width + 2 height + 50 tail = 78 bytes
	avc1Body := make([]byte, 78)
	binary.BigEndian.PutUint16(avc1Body[24:26], 1920)
	binary.BigEndian.PutUint16(avc1Body[26:28], 1080)
	avc1 := box("avc1", avc1Body)
	stsdPayload := append(make([]byte, 8), avc1...)
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1) // entry_count = 1
	stsd := box("stsd", stsdPayload)
	stbl := box("stbl", stsd)
	minf := box("minf", stbl)
	// hdlr: version/flags(4) + pre_defined(4) + handler_type("vide", 4) + reserved(12)
	hdlrPayload := make([]byte, 24)
	copy(hdlrPayload[8:12], "vide")
	hdlr := box("hdlr", hdlrPayload)
	mdia := box("mdia", append(hdlr, minf...))
	trak := box("trak", mdia)
	moov := box("moov", trak)
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00isom"))
	return append(ftyp, moov...)
}

func TestResolveMountFileAndProbeLocal(t *testing.T) {
	newTestDB(t, "mount-probe-test.db")

	mountRoot := t.TempDir()
	mp4Bytes := buildMinimalMP4()
	subDir := filepath.Join(mountRoot, "待整理", "电影")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(subDir, "demo.mp4")
	if err := os.WriteFile(localFile, mp4Bytes, 0644); err != nil {
		t.Fatal(err)
	}

	rf := remoteFile{Fid: "f1", Name: "demo.mp4", Path: "电影", Size: int64(len(mp4Bytes)), PickCode: "pc1", Sha1: "MOUNT_SHA1_1"}

	// 1. 按 baseDirs 命中本地挂载文件
	gotPath := resolveMountFile(mountRoot, []string{"/待整理"}, rf)
	if gotPath != localFile {
		t.Fatalf("期望定位到 %q，实际 %q", localFile, gotPath)
	}
	// 2. 防目录穿越
	if bad := resolveMountFile(mountRoot, nil, remoteFile{Name: "demo.mp4", Path: "../../etc"}); bad != "" {
		t.Fatalf("目录穿越应被拦截: %q", bad)
	}
	// 3. 文件大小不匹配应拒绝
	if bad := resolveMountFile(mountRoot, []string{"/待整理"}, remoteFile{Name: "demo.mp4", Path: "电影", Size: 999999}); bad != "" {
		t.Fatalf("文件大小不一致不应命中: %q", bad)
	}

	// 4. 命中挂载文件时直接本地直探，不调用 115 直链 probeFileFn
	oldProbe := probeFileFn
	t.Cleanup(func() { probeFileFn = oldProbe })
	remoteCalled := 0
	probeFileFn = func(ops *pan115Ops, f remoteFile, name string) (*mediaprobe.Info, error) {
		remoteCalled++
		return &mediaprobe.Info{Video: &mediaprobe.Video{Codec: "hevc", Width: 3840, Height: 2160}}, nil
	}

	info, err := probeFileWithMount(nil, rf, "demo.mp4", mountRoot, []string{"/待整理"})
	if err != nil {
		t.Fatalf("本地挂载直探失败: %v", err)
	}
	if remoteCalled != 0 {
		t.Fatalf("命中本地挂载文件时不应调用 115 直链，remoteCalled=%d", remoteCalled)
	}
	if info.Video == nil || info.Video.Codec != "h264" || info.Video.Width != 1920 {
		t.Fatalf("本地直探结果不符: %+v", info.Video)
	}

	// 5. 本地找不到的文件自动回退 115 直链
	missing := remoteFile{Fid: "f2", Name: "notfound.mp4", Path: "电影", Size: 100, PickCode: "pc2", Sha1: "MOUNT_SHA1_2"}
	info2, err := probeFileWithMount(nil, missing, "notfound.mp4", mountRoot, []string{"/待整理"})
	if err != nil || remoteCalled != 1 || info2.Video == nil || info2.Video.Width != 3840 {
		t.Fatalf("未命中挂载文件时应回退 115 直链: err=%v remoteCalled=%d info=%+v", err, remoteCalled, info2)
	}
}
