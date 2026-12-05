package api

import (
	"image/color"
	"image"
	"image/png"
	"os"
	"testing"
)

// TestVicetkCoverRender 生成一张幻彩叠影 + 数字角标的封面，像素级验证结构。
func TestVicetkCoverRender(t *testing.T) {
	poster := fakePoster(color.RGBA{R: 210, G: 55, B: 40, A: 255})
	cfg := defaultCoverGenCfg()
	cfg.Style = "vicetk_kaleido"
	cfg.ShowCount = true
	cfg.BadgeStyle = "badge"
	cfg.BadgeSize = 0.12
	img := coverCompose(cfg, "电影", []image.Image{poster}, 128)
	if img.Bounds().Dx() == 0 {
		t.Fatal("空图")
	}
	// 数字角标：徽章底色 = 海报主色(210,55,40) 调暗 30% ≈ (147,38,28)。
	// 检测左上角有没有这块红棕色（区别于底/叠影的杂色）
	bd := img.Bounds()
	var rsum, gsum, bsum, n int
	for y := 0; y < 50; y++ {
		for x := 0; x < 100; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			rsum += int(r >> 8)
			gsum += int(g >> 8)
			bsum += int(b >> 8)
			n++
		}
	}
	ra, ga, ba := rsum/n, gsum/n, bsum/n
	// 红棕底：R 明显大于 G/B
	if ra-ga < 40 || ra-ba < 40 {
		t.Errorf("左上角无徽章红棕底（均值 RGB=%d,%d,%d）", ra, ga, ba)
	}
	// 缎带样式也画一遍
	cfg.BadgeStyle = "ribbon"
	img2 := coverCompose(cfg, "电影", []image.Image{poster}, 45)
	if img2.Bounds() != bd {
		t.Errorf("缎带尺寸异常")
	}
	// 存盘供人工查看
	f, _ := os.CreateTemp("", "kaleido-*.png")
	png.Encode(f, img2)
	t.Logf("样本: %s", f.Name())
}
