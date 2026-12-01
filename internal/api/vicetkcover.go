package api

// VICETK: ETK「媒体库封面」的能力并入 covergen（需求 2026-11-26）
//
// 移植三样（对照 emby-toolkit）：
//  1. 数字显示（badge_drawer.py）：show_item_count + badge_style 徽章/缎带
//     + badge_size_ratio（0.08–0.20）
//  2. 「单图1」风格（style_single_1.py）→ 取名「幻彩叠影」（vicetk_kaleido）：
//     单张主海报 + 马卡龙调色（adjust_color_macaron）+ 移位叠影 + 柔光模糊
//  3. 标题英文自动生成：coverTitle 已有「英文按库名推断」，保持
//
// ETK 的「选择要【忽略】的媒体库」勾选框（exclude_libraries）并入
// coverAllowed：排除名单从多行文本升级为 []string（前端勾选库列表）。

import (
	"image"
	"image/color"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// ---- 配置扩展（coverGenCfg 加的字段，JSON 持久化与 ETK 同名键）----

// vicetkCoverBadgeStyles 合法的数字样式
var vicetkCoverBadgeStyles = map[string]bool{"badge": true, "ribbon": true}

// vicetkNormalizeCountCfg 数字/风格相关字段规整（normalizeCoverGenCfg 调用）
func vicetkNormalizeCountCfg(c *coverGenCfg) {
	if !vicetkCoverBadgeStyles[c.BadgeStyle] {
		c.BadgeStyle = "badge"
	}
	if c.BadgeSize < 0.08 || c.BadgeSize > 0.20 {
		c.BadgeSize = 0.12
	}
	if len(c.ExcludeLibs) == 0 && c.Blacklist != "" {
		// 老配置迁移：Blacklist 多行文本 → ExcludeLibs 勾选列表
		for name := range coverLines(c.Blacklist) {
			c.ExcludeLibs = append(c.ExcludeLibs, name)
		}
	}
}

// ---- 徽章绘制（badge_drawer.py 移植）----

// vicetkDrawCount 画媒体数量角标。ETK 同款两样式：
//   - badge：圆角矩形底 + 白字（底色按封面主色调暗，无主色用深灰半透明）
//   - ribbon：左上角金色缎带三角 + 深棕字（45° 旋转）
func vicetkDrawCount(img *image.RGBA, count int, style string, sizeRatio float64, base color.RGBA, hasBase bool) {
	if count < 0 {
		return
	}
	h := img.Bounds().Dy()
	fs := int(float64(h) * sizeRatio)
	if fs < 10 {
		fs = 10
	}
	countText := vicetkCountText(count)

	if style == "ribbon" {
		vicetkDrawRibbon(img, countText, fs)
		return
	}
	vicetkDrawBadge(img, countText, fs, base, hasBase)
}

// vicetkCountText ETK 同款：>999 显示 999+（角标空间有限）
func vicetkCountText(n int) string {
	if n > 999 {
		return "999+"
	}
	switch n {
	case 0:
		return "0"
	default:
		s := ""
		for n > 0 {
			s = string(rune('0'+n%10)) + s
			n /= 10
		}
		return s
	}
}

// vicetkDrawBadge 徽章样式（rounded_rectangle + 白字 + 轻阴影）
func vicetkDrawBadge(img *image.RGBA, text string, fs int, base color.RGBA, hasBase bool) {
	face := coverFaceFor(float64(fs), coverWenKai)
	tw := vicetkBadgeTextWidth(text, face)
	th := fs
	padH := fs * 2 / 5
	padV := fs / 5
	margin := img.Bounds().Dy() * 4 / 100 // ETK canvas_height * 0.04
	bw := tw + padH*2
	bh := th + padV*2

	// 底色：主色调暗 30% + 190 alpha（ETK _darken_color）；无主色深灰
	fill := color.RGBA{R: 40, G: 40, B: 40, A: 180}
	if hasBase {
		fill = color.RGBA{R: vicetkDarkenCh(base.R, .3), G: vicetkDarkenCh(base.G, .3), B: vicetkDarkenCh(base.B, .3), A: 190}
	}
	vicetkRoundedRect(img, margin, margin, margin+bw, margin+bh, bh*3/10, fill)

	cx := margin + bw/2
	cy := margin + bh/2 + fs/12
	// 轻阴影（offset 2px）+ 白字
	vicetkBadgeText(img, text, face, cx+2, cy+2, color.RGBA{A: 100})
	vicetkBadgeText(img, text, face, cx, cy, color.RGBA{R: 255, G: 255, B: 255, A: 240})
}

// vicetkDrawRibbon 缎带样式（左上三角金缎带 + 深棕 45° 数字）
func vicetkDrawRibbon(img *image.RGBA, text string, fs int) {
	rw := fs * 3
	fold := rw / 2
	// 金缎带主体三角（ETK (250,222,135)）
	for y := 0; y < rw && y < img.Bounds().Dy(); y++ {
		for x := 0; x < rw-y && x < img.Bounds().Dx(); x++ {
			img.Set(x, y, color.RGBA{R: 250, G: 222, B: 135, A: 250})
		}
	}
	// 折角缺口（透明）
	for y := 0; y < fold; y++ {
		for x := 0; x < fold-y; x++ {
			img.Set(x, y, color.RGBA{})
		}
	}
	// 数字：独立层画深棕字 + 阴影，旋转 45° 贴到 position_factor 位置（ETK 同款）
	face := coverFaceFor(float64(fs*7/10), coverWenKai)
	tw := vicetkBadgeTextWidth(text, face)
	th := fs
	pad := fs
	layer := image.NewRGBA(image.Rect(0, 0, tw+pad*2, th+pad*2))
	lx := layer.Bounds().Dx() / 2
	ly := layer.Bounds().Dy() / 2
	vicetkBadgeText(layer, text, face, lx+2, ly+2, color.RGBA{A: 80})                   // 阴影 (0,0,0,80)
	vicetkBadgeText(layer, text, face, lx, ly, color.RGBA{R: 89, G: 52, B: 2, A: 245}) // 深棕
	rot := vicetkRotateExpand(layer, 45)
	px := rw * 38 / 100 // ETK position_factor 0.38
	py := rw * 38 / 100
	vicetkComposite(img, rot, px-rot.Bounds().Dx()/2, py-rot.Bounds().Dy()/2)
}

// vicetkDarkenCh ETK _darken_color：color × factor（factor 越小越暗；ETK badge 底色用 0.3）
func vicetkDarkenCh(ch uint8, f float64) uint8 {
	return uint8(float64(ch) * f)
}

// vicetkRoundedRect 圆角矩形（ETK rounded_rectangle；角半径 > 边长一半时钳到一半）
func vicetkRoundedRect(img *image.RGBA, x0, y0, x1, y1, r int, c color.RGBA) {
	if r > (x1-x0)/2 {
		r = (x1 - x0) / 2
	}
	if r > (y1-y0)/2 {
		r = (y1 - y0) / 2
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if x < x0+r && y < y0+r {
				dx, dy := x0+r-x, y0+r-y
				if dx*dx+dy*dy <= r*r {
					img.Set(x, y, c)
				}
			} else if x >= x1-r && y < y0+r {
				dx, dy := x-(x1-r-1), y0+r-y
				if dx*dx+dy*dy <= r*r {
					img.Set(x, y, c)
				}
			} else if x < x0+r && y >= y1-r {
				dx, dy := x0+r-x, y-(y1-r-1)
				if dx*dx+dy*dy <= r*r {
					img.Set(x, y, c)
				}
			} else if x >= x1-r && y >= y1-r {
				dx, dy := x-(x1-r-1), y-(y1-r-1)
				if dx*dx+dy*dy <= r*r {
					img.Set(x, y, c)
				}
			} else {
				img.Set(x, y, c)
			}
		}
	}
}

// vicetkBadgeText 用 face 画字（居中锚点近似：x,y 是中心）
func vicetkBadgeText(img *image.RGBA, s string, face font.Face, cx, cy int, c color.RGBA) {
	d := &font.Drawer{
		Dst: img,
		Src: image.NewUniform(c),
		Face: face,
	}
	adv := vicetkBadgeTextWidth(s, face)
	d.Dot = fixed.P(cx-adv/2, cy+face.Metrics().Height.Ceil()/4)
	d.DrawString(s)
}

func vicetkBadgeTextWidth(s string, face font.Face) int {
	w := 0
	for _, r := range s {
		aw, _ := face.GlyphAdvance(rune(r))
		w += aw.Ceil()
	}
	return w
}

// ---- 「幻彩叠影」（style_single_1.py 移植，编排编号 B 之后插入）----

// coverDesignKaleido 单图1 → 幻彩叠影：
//   单张主海报放大铺底 → 马卡龙调色叠影（adjust_color_macaron：饱和 0.3–0.7、
//   明度 0.6–0.85）→ 右移错位二次叠影（半透明）→ 中央主图带描边 → 底部标题区
func coverDesignKaleido(img *image.RGBA, zh, en string, posters []image.Image) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	px, py, s := coverUnits(img)

	// 无图兜底：深底 + 强调色文字
	ink := color.RGBA{R: 16, G: 14, B: 20, A: 255}
	coverFill(img, img.Bounds(), ink)
	if len(posters) == 0 {
		cream := color.RGBA{R: 250, G: 246, B: 240, A: 255}
		size := coverFitSizeFor(zh, 120*s, float64(w-px(160)), coverXiaoWei)
		coverDrawTextFor(img, zh, size, px(80), py(470), cream, coverXiaoWei)
		return
	}

	main := posters[0]
	// 叠影 1：主图左移铺满（模糊感用低分辨率缩放模拟）
	// VICETK（对照设计稿）：透明度降档，两翼更暗更含蓄
	vicetkKaleidoLayer(img, main, -px(90), 0, w+px(180), h, .35)
	// 叠影 2：马卡龙调色 + 右移
	vicetkKaleidoLayer(img, main, px(90), 0, w+px(180), h, .28)
	// 中央主图：带细描边（海报 2:3 竖版，占高 82%）
	pw := int(float64(h) * .82 * 2 / 3)
	ph := int(float64(h) * .82)
	mx := (w - pw) / 2
	my := (h - ph) / 2
	// VICETK（对照设计稿）：去掉奶白垫层，主图压在叠影上；
	// 主图轻压 0.85（设计稿中央比两翼更暗，44 vs 65/42）
	coverCrop(img, main, image.Rect(mx, my, mx+pw, my+ph))
	vicetkDarkenRect(img, image.Rect(mx, my, mx+pw, my+ph), 0.85)

	// 标题区：底部深色渐变 + 白字
	coverShade(img, image.Rect(0, h*3/4, w, h), color.RGBA{A: 255}, 0, .6, false)
	zhSize := coverFitSizeFor(zh, 88*s, float64(w-px(140)), coverWenKai)
	coverDrawTextFor(img, zh, zhSize, (w-coverTextWidthFor(zh, zhSize, coverWenKai))/2, py(790), color.RGBA{R: 255, G: 253, B: 248, A: 255}, coverWenKai)
	if en != "" {
		enSize := coverFitSizeFor(en, 22*s, float64(w-px(200)), coverWenKai)
		ew := coverTextWidthFor(en, enSize, coverWenKai)
		coverDrawTextFor(img, en, enSize, (w-ew)/2, py(930), color.RGBA{R: 232, G: 224, B: 210, A: 220}, coverWenKai)
	}
	coverGrain(img, 4)
}

// vicetkKaleidoLayer 叠影层：海报放大裁切铺进偏移矩形，alpha 混合 + 马卡龙调色
func vicetkKaleidoLayer(img *image.RGBA, poster image.Image, dx, dy, dw, dh int, alpha float64) {
	if poster == nil || dw <= 0 || dh <= 0 {
		return
	}
	// 先画到离屏层（复用 coverCrop 的等比裁切）
	layer := image.NewRGBA(image.Rect(0, 0, dw, dh))
	coverCrop(layer, poster, image.Rect(0, 0, dw, dh))
	// 马卡龙调色（ETK adjust_color_macaron：饱和/明度钳到中间带，色相保持）
	vicetkMacaronize(layer)
	// VICETK（对照设计稿）：两翼叠影整体压暗——设计稿的叠影是暗调背景，
	// 不压的话两翼亮部占比 23~35%（设计稿全图 6.4%）
	vicetkDarkenLayer(layer, 0.62)
	// alpha 混合进主画布
	a := uint8(alpha * 255)
	for y := 0; y < dh; y++ {
		ty := dy + y
		if ty < 0 || ty >= img.Bounds().Dy() {
			continue
		}
		for x := 0; x < dw; x++ {
			tx := dx + x
			if tx < 0 || tx >= img.Bounds().Dx() {
				continue
			}
			lr, lg, lb, _ := layer.At(x, y).RGBA()
			rr, gg, bb, _ := img.At(tx, ty).RGBA()
			na := uint32(a)
			nr := (rr*(255-na) + (lr>>8)*na) / 255
			ng := (gg*(255-na) + (lg>>8)*na) / 255
			nb := (bb*(255-na) + (lb>>8)*na) / 255
			img.SetRGBA(tx, ty, color.RGBA{uint8(nr), uint8(ng), uint8(nb), 255})
		}
	}
}



// vicetkDarkenRect 矩形区域压暗（factor 0–1）。与 vicetkDarkenLayer 同法但限区域。
func vicetkDarkenRect(img *image.RGBA, r image.Rectangle, factor float64) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := img.RGBAAt(x, y)
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(float64(c.R) * factor),
				G: uint8(float64(c.G) * factor),
				B: uint8(float64(c.B) * factor),
				A: c.A,
			})
		}
	}
}

// vicetkDarkenLayer 叠影层整体压暗（factor 0–1，1 为不变）。RGB 直乘。
func vicetkDarkenLayer(img *image.RGBA, factor float64) {
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(float64(r>>8) * factor),
				G: uint8(float64(g>>8) * factor),
				B: uint8(float64(b>>8) * factor),
				A: 255,
			})
		}
	}
}

// vicetkMacaronize ETK adjust_color_macaron 的 Go 版：全图 RGB → HSL，
// 饱和钳 [0.3, 0.7]、明度钳 [0.6, 0.85]，再回写。低饱和区（黑白灰）跳过。
func vicetkMacaronize(img *image.RGBA) {
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			rf, gf, bf := float64(r>>8)/255, float64(g>>8)/255, float64(b>>8)/255
			hh, ss, ll := coverHSL(rf, gf, bf)
			// ETK is_not_black_white_gray_near：黑白灰附近不动（阈值 20/10）
			if (rf < 20/255.0 && gf < 20/255.0 && bf < 20/255.0) ||
				(rf > 235/255.0 && gf > 235/255.0 && bf > 235/255.0) {
				continue
			}
			if math.Abs(rf-gf) < 10/255.0 && math.Abs(gf-bf) < 10/255.0 {
				continue
			}
			ss = math.Max(.3, math.Min(.7, ss))
			// VICETK（对照设计稿 2026-11-30）：原 .6–.85 把整体提得太亮。
			// 下限不能高——高下限会把暗部抬亮（v1 20.4%→v2 .45 反而 46.1%）。
			// 设计稿亮部 6.4% = 暗部保持暗、亮部压下：铌 .25–.7
			ll = math.Max(.25, math.Min(.7, ll))
			img.Set(x, y, coverFromHSL(hh, ss, ll))
		}
	}
}

// vicetkCoverBase 从封面/海报提一个主色给徽章底色（coverAccent 同思路但取原色不调亮）
func vicetkCoverBase(img *image.RGBA, posters []image.Image) (color.RGBA, bool) {
	src := posters
	if len(src) == 0 || src[0] == nil {
		return color.RGBA{}, false
	}
	p := src[0]
	bd := p.Bounds()
	var r, g, b, wsum float64
	step := max(1, min(bd.Dx(), bd.Dy())/40)
	for y := bd.Min.Y; y < bd.Max.Y; y += step {
		for x := bd.Min.X; x < bd.Max.X; x += step {
			rr, gg, bb, _ := p.At(x, y).RGBA()
			_, sat, l := coverHSL(float64(rr>>8)/255, float64(gg>>8)/255, float64(bb>>8)/255)
			wt := sat * sat * (1 - math.Abs(2*l-1))
			r += float64(rr>>8) * wt
			g += float64(gg>>8) * wt
			b += float64(bb>>8) * wt
			wsum += wt
		}
	}
	if wsum < 1 {
		return color.RGBA{}, false
	}
	return color.RGBA{uint8(r / wsum), uint8(g / wsum), uint8(b / wsum), 255}, true
}