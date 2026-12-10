package api

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

// TestVicetkCoverRender 生成一张幻彩叠影 + 数字角标的封面，像素级验证结构。
//
// 渲染带三处随机（辅助卡主色 Shuffle、胶片颗粒高斯噪声、柔影偏移），种子默认
// 取时间——断言之前必须先固定种子，否则左上角的均值会在几种叠影主色之间跳
// （实测 R-G 从 20 到 103 都出过），硬阈值必然抖。
// 固定种子后左上角均值就由「徽章底(海报主色调暗) + 背景叠影」决定，稳定可断言。
func TestVicetkCoverRender(t *testing.T) {
	vicetkResetEtkRand(20261206)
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
	// 红棕底：R 明显大于 G/B。种子固定后该值稳定（实测 R-G=73 R-B=118）；
	// 阈值留一半余量（40），防字号/字体度量在环境间的微小差异挪动徽章占比
	if ra-ga < 40 || ra-ba < 40 {
		t.Errorf("左上角无徽章红棕底（均值 RGB=%d,%d,%d）", ra, ga, ba)
	}
	// 缎带样式也画一遍（同样先固定种子，缎带旋转带随机偏移）
	vicetkResetEtkRand(20261206)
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
