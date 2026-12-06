package api

import (
	"testing"
)

// TestVicetkDoubanSig 签名与 ETK handler/douban.py 同款算法（HMAC-SHA1 + base64）
func TestVicetkDoubanSig(t *testing.T) {
	sig := vicetkDoubanSig("/movie/1292052/celebrities", "20261127")
	if len(sig) == 0 {
		t.Fatal("空签名")
	}
	// 同输入同输出（确定性）
	if vicetkDoubanSig("/movie/1292052/celebrities", "20261127") != sig {
		t.Error("签名不确定")
	}
	// 路径变化签名变化
	if vicetkDoubanSig("/tv/1292052/celebrities", "20261127") == sig {
		t.Error("路径变化签名未变")
	}
}

// TestVicetkMergeDoubanCast ETK select_best_role 语义：
// 豆瓣中文角色 > 已有中文（不覆盖 AI 译）> 英文原文
func TestVicetkMergeDoubanCast(t *testing.T) {
	actors := []nfoActor{
		{Name: "雷佳音", Role: "Su Jianming"},      // 英文角色 → 换豆瓣中文
		{Name: "于和伟", Role: "李志田"},              // 已有中文（AI 译）→ 保留
		{Name: "孙艺洲", Role: "David"},              // 豆瓣也查不到角色 → 不动
		{Name: "张国立", Role: "郑刚"},               // 豆瓣无此人键 → 不动
	}
	douban := map[string]string{
		"雷佳音": "苏见明",
		"于和伟": "李志田",
		"孙艺洲": "",
	}
	vicetkMergeDoubanCast(actors, douban)
	if actors[0].Role != "苏见明" {
		t.Errorf("英文角色应换豆瓣中文，得到 %q", actors[0].Role)
	}
	if actors[1].Role != "李志田" {
		t.Errorf("已有中文不应被覆盖，得到 %q", actors[1].Role)
	}
	if actors[2].Role != "David" {
		t.Errorf("豆瓣空角色应保持原文，得到 %q", actors[2].Role)
	}
	if actors[3].Role != "郑刚" {
		t.Errorf("豆瓣无此人应不动，得到 %q", actors[3].Role)
	}
}

// TestVicetkMergeDoubanCastEmpty 空数据零改动
func TestVicetkMergeDoubanCastEmpty(t *testing.T) {
	actors := []nfoActor{{Name: "A", Role: "X"}}
	vicetkMergeDoubanCast(actors, nil)
	vicetkMergeDoubanCast(nil, map[string]string{"A": "乙"})
	if actors[0].Role != "X" {
		t.Error("空豆瓣数据不应改动")
	}
}

// TestVicetkCleanDoubanRole 剥「饰 / 配音」前缀
func TestVicetkCleanDoubanRole(t *testing.T) {
	cases := map[string]string{
		"饰 Dastan":   "Dastan",
		"配音 樱桃小丸子": "樱桃小丸子",
		"苏见明":        "苏见明",
		" 饰  李志田 ":   "李志田",
	}
	for in, want := range cases {
		if got := vicetkCleanDoubanRole(in); got != want {
			t.Errorf("clean(%q)=%q 期望 %q", in, got, want)
		}
	}
}
