package api

// 播放日志格式测试（playbacklog.go）
//
// 目标格式（对齐 ETK web115）：
//   ➜ 获取直连成功 - a7q3d13kay64chhoe - 超感神探(2014).S07E14.1080P.英语.中字.WEB-DL.H264-BlackTV.mkv - Emby的请求-Lavf/59.27.100 - 172.17.0.1

import (
	"path/filepath"
	"strings"
	"testing"

	"115-station/internal/model"
)

func playLogTestDB(t *testing.T) {
	t.Helper()
	prev := model.DB
	t.Cleanup(func() { model.DB = prev })
	db, err := model.InitDB(filepath.Join(t.TempDir(), "playlog.db"))
	if err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	model.DB = db
	t.Cleanup(func() {
		if sqlDB, e := db.DB(); e == nil {
			sqlDB.Close()
		}
	})
}

func TestPlayClientLabel(t *testing.T) {
	cases := []struct {
		name, ip, ua, want string
	}{
		{"Emby 调 ffprobe", "172.17.0.1", "Lavf/59.27.100", "Emby的请求-Lavf/59.27.100"},
		{"ffmpeg 取流", "10.0.0.2", "ffmpeg/6.1", "Emby的请求-ffmpeg/6.1"},
		{"Infuse", "10.0.0.3", "Infuse/7.8 (iPhone; iOS 17.0)", "Infuse-Infuse/7.8 (iPhone; iOS 17.0)"},
		{"VLC", "10.0.0.4", "VLC/3.0.20 LibVLC/3.0.20", "VLC-VLC/3.0.20 LibVLC/3.0.20"},
		{"浏览器", "10.0.0.5", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Safari/605.1.15", "浏览器-"},
		{"空 UA", "10.0.0.6", "", "未知客户端"},
		{"长 UA 截断", "10.0.0.7", strings.Repeat("A", 100), "其它客户端-" + strings.Repeat("A", 69) + "..."},
	}
	for _, c := range cases {
		got := playClientLabel(c.ip, c.ua)
		if c.name == "浏览器" {
			if !strings.HasPrefix(got, "浏览器-") {
				t.Errorf("%s: 期望「浏览器-…」，得到 %q", c.name, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s: 期望 %q，得到 %q", c.name, c.want, got)
		}
	}
}

func TestPlayLogLineUsesLedgerName(t *testing.T) {
	playLogTestDB(t)
	const pc = "a7q3d13kay64chhoe"
	name := "超感神探(2014).S07E14.1080P.英语.中字.WEB-DL.H264-BlackTV"
	model.DB.Create(&model.SyncedFile{RelPath: "剧集/" + name + ".strm", PickCode: pc})

	line := playLogLine(model.DB, pc, "", "172.17.0.1", "Lavf/59.27.100", "")
	want := pc + " - " + name + " - Emby的请求-Lavf/59.27.100 - 172.17.0.1"
	if line != want {
		t.Errorf("期望\n%s\n得到\n%s", want, line)
	}
}

func TestPlayLogLinePrefersURLFilename(t *testing.T) {
	playLogTestDB(t)
	// /d/<pc>/<原名>：地址里带的名字优先于台账（分享 STRM 台账里未必有名字）
	line := playLogLine(model.DB, "pc1", "/%E6%B5%8B%E8%AF%95%20Movie.mkv", "10.0.0.2", "Infuse/7.8", "取链 12ms")
	if !strings.Contains(line, " - 测试 Movie.mkv - ") {
		t.Errorf("应从 URL 里解码出文件名，得到 %s", line)
	}
	if !strings.HasSuffix(line, "（取链 12ms）") {
		t.Errorf("附加信息应放在末尾括号里，得到 %s", line)
	}
}

func TestPlayLogLineStripsPort(t *testing.T) {
	playLogTestDB(t)
	line := playLogLine(model.DB, "pc2", "", "10.0.0.9:54321", "", "")
	// 台账里没有这条：名字段整段省略，不出现「pc2 - pc2」
	if line != "pc2 - 未知客户端 - 10.0.0.9" {
		t.Errorf("查不到片名时应省掉名字段，得到 %s", line)
	}
}

func TestPlayLogFirstWindow(t *testing.T) {
	pc := "dedup" + t.Name()
	if !playLogFirst(pc, "10.1.1.1") {
		t.Fatal("窗口内第一次应返回 true")
	}
	if playLogFirst(pc, "10.1.1.1") {
		t.Error("同一 pickcode+IP 窗口内第二次应返回 false")
	}
	if !playLogFirst(pc, "10.1.1.2") {
		t.Error("不同 IP 应各自算第一次")
	}
	// 带端口的同一个 IP 仍算同一台机器
	if playLogFirst(pc, "10.1.1.1:5000") {
		t.Error("ip:port 应归并到同一 IP")
	}
}

func TestPlayFileLabelStripsExt(t *testing.T) {
	playLogTestDB(t)
	const pc = "evl5f4n95n5rqzzgi"
	model.DB.Create(&model.SyncedFile{RelPath: "剧集/伟大的长征/伟大的长征.S01E01.strm", PickCode: pc})
	// 直链里带扩展名（STRM 用 pick_code_name 格式），台账存纯 pickcode
	if got := playFileLabel(model.DB, pc+".mkv", ""); got != "伟大的长征.S01E01" {
		t.Errorf("应剥扩展名后查台账，得到 %q", got)
	}
	if got := playFileLabel(model.DB, pc+".mkv", ""); got == pc+".mkv" {
		t.Error("不该把 pickcode 当文件名")
	}
}
