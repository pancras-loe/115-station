package api

import (
	"testing"
	"time"
)

// resetEmbyMetaMark 清掉元数据回声标记（各用例互不干扰）
func resetEmbyMetaMark() {
	embyChangeMu.Lock()
	embyMetaAt = map[string]time.Time{}
	embyChangeMu.Unlock()
}

// TestEmbyMetaEcho 演职人员中文化写过元数据后，Emby 回推的 library.new 必须被认成回声。
//
// 2026-12-05 现场：40 部片同步中文角色，十几秒后 Emby 连推 40 条入库事件，
// TG 把整库又从头发了一遍卡片 —— 用户看到的就是「相同影片重复入库」。
func TestEmbyMetaEcho(t *testing.T) {
	resetEmbyMetaMark()
	defer resetEmbyMetaMark()

	dir := "/media/ESrtm/电影/恐怖-惊悚/国际机场(1970){tmdb=10671}"
	if embyMetaEcho(dir) {
		t.Fatal("没标记过就不该算回声")
	}
	markEmbyMetaRewrite(dir)

	// Emby 报影片目录本身（Movie / Series 条目）
	if !embyMetaEcho(dir) {
		t.Fatal("影片目录本身应命中回声")
	}
	// Emby 报目录里的 .strm（文件型条目）
	if !embyMetaEcho(dir + "/国际机场(1970) - 1080P.strm") {
		t.Fatal("目录下的 strm 应命中回声")
	}
	// 剧集：季目录里的单集也要命中（标记记的是剧集目录）
	series := "/media/ESrtm/中文电视剧/大陆TV/异人之下(2023){tmdb=225941}"
	markEmbyMetaRewrite(series)
	if !embyMetaEcho(series + "/Season 1/异人之下.S01E01.strm") {
		t.Fatal("剧集目录下的单集应命中回声")
	}

	// 同一分类下的别的片：不能命中（真要来新片还得推）
	if embyMetaEcho("/media/ESrtm/电影/恐怖-惊悚/士卒(2026){tmdb=1705729}") {
		t.Fatal("不相干的片目不该命中回声")
	}
	// 更浅的上级（分类目录 / 媒体库根）：不命中 —— 反过来匹配会吞掉同分类的新片
	if embyMetaEcho("/media/ESrtm/电影/恐怖-惊悚") {
		t.Fatal("分类目录不该命中回声（会吞掉同分类的新片入库）")
	}
	if embyMetaEcho("/media/ESrtm/电影") {
		t.Fatal("媒体库根不该命中回声")
	}
}

// TestEmbyMetaEchoExpires 窗口过期后不再算回声：Emby 拖到很久以后才扫到的
// library.new 无法与新写入区分，放过比永久吞掉安全
func TestEmbyMetaEchoExpires(t *testing.T) {
	resetEmbyMetaMark()
	defer resetEmbyMetaMark()

	dir := "/media/ESrtm/电影/动作-惊险/入侵华尔街 (2013)"
	embyChangeMu.Lock()
	embyMetaAt[embyDelKey(dir)] = time.Now().Add(-embySelfRenameTTL - time.Minute)
	embyChangeMu.Unlock()

	if embyMetaEcho(dir + "/入侵华尔街.strm") {
		t.Fatal("超出时间窗的标记应已失效")
	}
	// 过期条目应被 pruneEmbyChanges 顺手清掉
	embyChangeMu.Lock()
	n := len(embyMetaAt)
	embyChangeMu.Unlock()
	if n != 0 {
		t.Fatalf("过期标记未被清理：还剩 %d 条", n)
	}
}
