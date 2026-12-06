package api

import (
	"testing"

	"115-station/internal/config"
)

// TestIncrParamsWithConfig 手动增量只发空对象时，参数必须由「全量同步」配置兜底。
//
// 2026-12-05 现场：任务中心点「增量同步」立刻失败「未配置 115 媒体库目录」，
// 而配置里 cid 明明有值。原因是空 cid 被 normalizeIncrParams 归一成 "0"，
// 紧接着被门禁当成「没配」。空 cid 的语义是「没在请求里指定」，不是「没配」
func TestIncrParamsWithConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{ConfigDir: dir, DataDir: dir}
	h := &Handler{Config: cfg}
	if err := cfg.SaveSetting("full", `{"cid":"3569471820262278439","cid_path":"/ESrtm",`+
		`"video_ext":["mkv","mp4"],"image_ext":["jpg"],"data_ext":["srt"]}`); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}

	// 按钮发出的空对象 → cid 与扩展名全部落到配置上
	p := incrParamsWithConfig(h, &syncJobParams{})
	if p.Cid != "3569471820262278439" {
		t.Fatalf("空 cid 应取配置里的 cid，得到 %q", p.Cid)
	}
	if len(p.VideoExt) != 2 || p.VideoExt[0] != "mkv" {
		t.Fatalf("扩展名应取配置，得到 %v", p.VideoExt)
	}
	// 门禁能过（原来这里必挂）
	if p.Cid == "" || p.Cid == "0" {
		t.Fatal("参数合并后不该再被判成未配置")
	}

	// 请求里明确指定了 cid（附加账号）→ 以请求为准，不被配置覆盖
	p = incrParamsWithConfig(h, &syncJobParams{Cid: "999", VideoExt: []string{"iso"}})
	if p.Cid != "999" {
		t.Fatalf("请求指定的 cid 应保留，得到 %q", p.Cid)
	}
	if len(p.VideoExt) != 1 || p.VideoExt[0] != "iso" {
		t.Fatalf("请求指定的扩展名应保留，得到 %v", p.VideoExt)
	}

	// 配置里也没有 cid：仍然报「未配置」，不能悄悄跑一轮空的
	h2 := &Handler{Config: &config.Config{ConfigDir: t.TempDir(), DataDir: t.TempDir()}}
	if p := incrParamsWithConfig(h2, &syncJobParams{}); p.Cid != "0" {
		t.Fatalf("两边都没配时应保持 \"0\"，得到 %q", p.Cid)
	}
}
