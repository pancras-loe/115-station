package api

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

func TestShortLogName(t *testing.T) {
	in := "【高清影视之家发布 www.BBQDDQ.com】玩具总动员5[国英多音轨+简繁英字幕].Toy.Story.5.2026.1080p.iTunes.WEB-DL.DDP.7.1.Atmos.H.264-DreamHD/"
	got := shortLogName(in)
	if got != "玩具总动员5[国英多音轨+简繁英字幕].Toy.Story.5.2026.1080p.iTunes.WEB-DL.DDP.7.1.Atmos.H.264-DreamHD/" &&
	   len([]rune(got)) > 49 {
		t.Errorf("shortLogName = %q (len %d)", got, len([]rune(got)))
	}
	want := "玩具总动员5[国英多音轨+简繁英字幕].Toy.Story.5.2026.1080p.iTu…"
	if got != want {
		t.Errorf("shortLogName = %q, want %q", got, want)
	}
}

// 日志分档：跳过回声这类「本来就该跳过」的记录只在 debug 档输出
func TestLogTraceOnlyInDebugLevel(t *testing.T) {
	var buf bytes.Buffer
	prevWriter := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevWriter)

	setLevelForTest := func(lv string) {
		logVerboseMu.Lock()
		logVerboseVal = lv
		logVerboseAt = time.Now() // 落进 30 秒缓存窗口，避免去读配置
		logVerboseMu.Unlock()
	}
	defer setLevelForTest("verbose")

	setLevelForTest("verbose")
	logTrace("[通知] ○ 跳过入库回声: x")
	if buf.Len() != 0 {
		t.Fatalf("verbose 档不该输出调试日志，实际: %q", buf.String())
	}

	setLevelForTest("debug")
	logTrace("[通知] ○ 跳过入库回声: x")
	if !strings.Contains(buf.String(), "跳过入库回声") {
		t.Fatalf("debug 档应输出调试日志，实际: %q", buf.String())
	}
}
