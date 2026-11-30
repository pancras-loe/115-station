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
	"math/rand"
	"image/draw"
	"sort"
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
	margin := fs / 2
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
	// 数字沿 45° 线排（ETK 旋转 45° 的等价实现：逐字符沿对角线放下）
	face := coverFaceFor(float64(fs*7/10), coverWenKai)
	tx, ty := fold+fs/4, fold+fs/4
	dx := 0
	for _, ch := range []rune(text) {
		cw := vicetkBadgeTextWidth(string(ch), face)
		vicetkBadgeText(img, string(ch), face, tx+dx+cw/2, ty+dx, color.RGBA{R: 89, G: 52, B: 2, A: 245})
		dx += cw + fs/8
	}
}

// vicetkDarkenCh ETK _darken_color 通道版
func vicetkDarkenCh(ch uint8, f float64) uint8 {
	return uint8(float64(ch) * (1 - f))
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

// ========== ETK style_single_1 忠实移植（2026-11-30）==========
// 原版：services/cover_generator/styles/style_single_1.py（1920×1080）。
// 结构：背景=原图模糊+主色 blend → 颗粒 → 右侧三张圆角卡（辅卡2 36°、辅卡1 18°、
// 主卡 0°，各带投影）→ 左侧大标题（先画到阴影层模糊后合成）→ badge。

var vicetkEtkRand = rand.New(rand.NewSource(20251130))

func vicetkHslDist(h1, h2 float64) float64 {
	d := math.Abs(h1 - h2)
	if d > 0.5 {
		d = 1 - d
	}
	return d * 5
}

// vicetkDominantMacaron ETK find_dominant_macaron_colors：取 6 个互距 ≥0.15 的马卡龙色
func vicetkDominantMacaron(img image.Image, num int) []color.RGBA {
	// 缩样
	small := image.NewRGBA(image.Rect(0, 0, 150, 150))
	draw.Draw(small, small.Bounds(), img, image.Point{}, draw.Src)
	seen := map[color.RGBA]int{}
	var pixels []color.RGBA
	for y := 0; y < 150; y++ {
		for x := 0; x < 150; x++ {
			r, g, b, _ := small.At(x, y).RGBA()
			c := color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
			pixels = append(pixels, c)
			seen[c]++
		}
	}
	// 按出现频次排序候选
	type cand struct {
		c color.RGBA
		n int
	}
	var cands []cand
	for c, n := range seen {
		rf, gf, bf := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
		if (rf < 20/255.0 && gf < 20/255.0 && bf < 20/255.0) ||
			(rf > 235/255.0 && gf > 235/255.0 && bf > 235/255.0) {
			continue
		}
		if math.Abs(rf-gf) < 10/255.0 && math.Abs(gf-bf) < 10/255.0 {
			continue
		}
		cands = append(cands, cand{c, n})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].n > cands[j].n })
	// ETK 取 most_common(num*5) 后洗牌
	if len(cands) > num*5 {
		cands = cands[:num*5]
	}
	vicetkEtkRand.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
	var out []color.RGBA
	for _, c := range cands {
		adj := vicetkMacaronColor(c.c)
		ok := true
		for _, e := range out {
			h1, _, _ := vicetkHSV(adj)
			h2, _, _ := vicetkHSV(e)
			s1, v1 := vicetkSV(adj)
			s2, v2 := vicetkSV(e)
			if vicetkHslDist(h1, h2)+math.Abs(s1-s2)+math.Abs(v1-v2) < 0.15 {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, adj)
			if len(out) >= num {
				break
			}
		}
	}
	// 补齐用 ETK 的 soft_macaron_colors
	soft := []color.RGBA{{237, 159, 77, 255}, {186, 225, 255, 255}, {255, 223, 186, 255}, {202, 231, 200, 255}}
	for len(out) < num {
		if len(out) == 0 {
			out = append(out, soft[vicetkEtkRand.Intn(len(soft))])
			continue
		}
		best := soft[0]
		bestD := -1.0
		for _, sc := range soft {
			d := 1e9
			hsc, _, _ := vicetkHSV(sc)
			ssc, vsc := vicetkSV(sc)
			for _, e := range out {
				he, _, _ := vicetkHSV(e)
				se, ve := vicetkSV(e)
				if dd := vicetkHslDist(hsc, he) + math.Abs(ssc-se) + math.Abs(vsc-ve); dd < d {
					d = dd
				}
			}
			if d > bestD {
				bestD = d
				best = sc
			}
		}
		out = append(out, best)
	}
	return out
}

func vicetkHSV(c color.RGBA) (float64, float64, float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	d := mx - mn
	var hh float64
	if d > 0 {
		switch mx {
		case r:
			hh = math.Mod((g-b)/d, 6)
		case g:
			hh = (b-r)/d + 2
		default:
			hh = (r-g)/d + 4
		}
		hh /= 6
		if hh < 0 {
			hh += 1
		}
	}
	return hh, mx, d
}

func vicetkSV(c color.RGBA) (float64, float64) {
	_, s, _ := vicetkHSV(c)
	_, _, v := vicetkHSV(c)
	return s, v
}

// vicetkMacaronColor ETK adjust_color_macaron（HSV 版，与 vicetkMacaronize 的 HSL 版不同！）
func vicetkMacaronColor(c color.RGBA) color.RGBA {
	h, s, v := vicetkHSV(c)
	if s < 0.3 {
		s = 0.3
	} else if s > 0.7 {
		s = 0.7
	}
	if v < 0.6 {
		v = 0.6
	} else if v > 0.85 {
		v = 0.85
	}
	// HSV → RGB
	r, g, b := vicetkHSVToRGB(h, s, v)
	return color.RGBA{r, g, b, 255}
}

func vicetkHSVToRGB(h, s, v float64) (uint8, uint8, uint8) {
	i := int(math.Floor(h * 6))
	f := h*6 - float64(i)
	p := v * (1 - s)
	q := v * (1 - f*s)
	t := v * (1 - (1-f)*s)
	var r, g, b float64
	switch i % 6 {
	case 0:
		r, g, b = v, t, p
	case 1:
		r, g, b = q, v, p
	case 2:
		r, g, b = p, v, t
	case 3:
		r, g, b = p, q, v
	case 4:
		r, g, b = t, p, v
	default:
		r, g, b = v, p, q
	}
	return uint8(r * 255), uint8(g * 255), uint8(b * 255)
}

// vicetkRoundedCard 生成圆角卡片（ETK add_rounded_corners：2x 超采样）
func vicetkRoundedCard(src image.Image, size int, radius int) *image.RGBA {
	// 等比中心裁成正方形再缩放到 size
	sq2 := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(sq2, sq2.Bounds(), src, image.Point{}, draw.Src)
	// 圆角 mask（2x 超采样）
	factor := 2
	big := image.NewRGBA(image.Rect(0, 0, size*factor, size*factor))
	draw.Draw(big, big.Bounds(), sq2, image.Point{}, draw.Src)
	mask := image.NewRGBA(big.Bounds())
	r0 := float64(radius * factor)
	cx := float64(size*factor) / 2
	cy := float64(size*factor) / 2
	for y := 0; y < size*factor; y++ {
		for x := 0; x < size*factor; x++ {
			dx := math.Abs(float64(x)+0.5 - cx)
			dy := math.Abs(float64(y)+0.5 - cy)
			hx := math.Max(dx-(cx-r0), 0)
			hy := math.Max(dy-(cy-r0), 0)
			a := uint8(0)
			inRect := dx <= cx && dy <= cy
			inRound := hx*hx+hy*hy <= r0*r0
			if inRect && (math.Max(dx, dy) <= cx-r0 || inRound) {
				a = 255
			}
			mask.SetRGBA(x, y, color.RGBA{255, 255, 255, a})
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(out, out.Bounds(), big, image.Point{}, draw.Src)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			_, _, _, ma := mask.At(x*factor, y*factor).RGBA()
			c := out.RGBAAt(x, y)
			out.SetRGBA(x, y, color.RGBA{c.R, c.G, c.B, uint8(ma >> 8)})
		}
	}
	return out
}

// vicetkShadowRotate ETK add_shadow_and_rotate：投影（高斯模糊半径 blur）+ 旋转贴图
func vicetkShadowRotate(canvas *image.RGBA, card *image.RGBA, angle float64, offX, offY, blur int, opacity float64, center image.Point) {
	// 简化实现：把卡画到放画布上，先画阴影层（黑色同形状 alpha）再画卡。
	// Go 标准库无高斯模糊——用多层偏移描边模拟柔影。
	rot := vicetkRotateCard(card, angle)
	bd := rot.Bounds()
	px := canvas
	// 阴影：同 alpha 轮廓的黑，偏移叠加多层渐弱
	for i := blur; i >= 1; i-- {
		sh := color.RGBA{0, 0, 0, uint8(255 * opacity / float64(blur) * 1.2)}
		for y := 0; y < bd.Dy(); y++ {
			for x := 0; x < bd.Dx(); x++ {
				_, _, _, a := rot.At(x, y).RGBA()
				if a == 0 {
					continue
				}
				tx := center.X - bd.Dx()/2 + x + offX + i
				ty := center.Y - bd.Dy()/2 + y + offY + i
				if tx < 0 || tx >= px.Bounds().Dx() || ty < 0 || ty >= px.Bounds().Dy() {
					continue
				}
				lr, lg, lb, _ := color.RGBA{0, 0, 0, uint8(a >> 8 * uint32(sh.A) / 255)}.RGBA()
				_ = lr
				_ = lg
				_ = lb
				rr, gg, bb, aa := px.At(tx, ty).RGBA()
				na := uint32(uint8(a >> 8)) * uint32(sh.A) / 255
				nr := (rr*(255-na) + 0*na) / 255
				ng := (gg*(255-na) + 0*na) / 255
				nb := (bb*(255-na) + 0*na) / 255
				px.SetRGBA(tx, ty, color.RGBA{uint8(nr), uint8(ng), uint8(nb), uint8(aa >> 8)})
			}
		}
	}
	// 卡本体
	for y := 0; y < bd.Dy(); y++ {
		for x := 0; x < bd.Dx(); x++ {
			c := rot.RGBAAt(x, y)
			if c.A == 0 {
				continue
			}
			tx := center.X - bd.Dx()/2 + x
			ty := center.Y - bd.Dy()/2 + y
			if tx < 0 || tx >= px.Bounds().Dx() || ty < 0 || ty >= px.Bounds().Dy() {
				continue
			}
			lr, lg, lb, la := c.RGBA()
			rr, gg, bb, aa := px.At(tx, ty).RGBA()
			na := la >> 8
			nr := (rr*(255-na) + (lr>>8)*na) / 255
			ng := (gg*(255-na) + (lg>>8)*na) / 255
			nb := (bb*(255-na) + (lb>>8)*na) / 255
			px.SetRGBA(tx, ty, color.RGBA{uint8(nr), uint8(ng), uint8(nb), uint8(aa >> 8)})
		}
	}
}

// vicetkRotateCard 旋转卡（expand 语义：画布够大即可）
func vicetkRotateCard(card *image.RGBA, angle float64) *image.RGBA {
	// 双线性近似：以卡中心旋转采样
	bd := card.Bounds()
	w, h := bd.Dx(), bd.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	rad := angle * math.Pi / 180
	cos, sin := math.Cos(-rad), math.Sin(-rad)
	cx, cy := float64(w)/2, float64(h)/2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			sx := int(cos*dx - sin*dy + cx)
			sy := int(sin*dx + cos*dy + cy)
			if sx >= 0 && sx < w && sy >= 0 && sy < h {
				out.SetRGBA(x, y, card.RGBAAt(sx, sy))
			}
		}
	}
	return out
}

// vicetkBlurish 简易模糊（box blur 三次近似高斯）——背景模糊与辅卡模糊用
func vicetkBlurish(img *image.RGBA, radius int) {
	if radius <= 0 {
		return
	}
	// VICETK：可分离 box blur（先横后纵，滑动窗口求和）——原来的 O(n·r²)
	// 对 1080p 半径 25 是 3 亿次采样/张，渲染 9 个样张要 26s；改后整组 <3s
	bd := img.Bounds()
	w, h := bd.Dx(), bd.Dy()
	tmp := image.NewRGBA(img.Bounds())
	// 横向
	for y := 0; y < h; y++ {
		var rs, gs, bs int
		cnt := 0
		for x := 0; x <= radius && x < w; x++ {
			c := img.RGBAAt(x, y)
			rs += int(c.R); gs += int(c.G); bs += int(c.B); cnt++
		}
		for x := 0; x < w; x++ {
			out := x - radius - 1
			in := x + radius
			if out >= 0 {
				c := img.RGBAAt(out, y)
				rs -= int(c.R); gs -= int(c.G); bs -= int(c.B); cnt--
			}
			if in < w {
				c := img.RGBAAt(in, y)
				rs += int(c.R); gs += int(c.G); bs += int(c.B); cnt++
			}
			if cnt > 0 {
				tmp.SetRGBA(x, y, color.RGBA{uint8(rs / cnt), uint8(gs / cnt), uint8(bs / cnt), 255})
			}
		}
	}
	// 纵向
	for x := 0; x < w; x++ {
		var rs, gs, bs int
		cnt := 0
		for y := 0; y <= radius && y < h; y++ {
			c := tmp.RGBAAt(x, y)
			rs += int(c.R); gs += int(c.G); bs += int(c.B); cnt++
		}
		for y := 0; y < h; y++ {
			out := y - radius - 1
			in := y + radius
			if out >= 0 {
				c := tmp.RGBAAt(x, out)
				rs -= int(c.R); gs -= int(c.G); bs -= int(c.B); cnt--
			}
			if in < h {
				c := tmp.RGBAAt(x, in)
				rs += int(c.R); gs += int(c.G); bs += int(c.B); cnt++
			}
			if cnt > 0 {
				img.SetRGBA(x, y, color.RGBA{uint8(rs / cnt), uint8(gs / cnt), uint8(bs / cnt), 255})
			}
		}
	}
}

// vicetkFilmGrain ETK add_film_grain（intensity 0.03）
func vicetkFilmGrain(img *image.RGBA, intensity float64) {
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			c := img.RGBAAt(x, y)
			n := (vicetkEtkRand.Intn(201) - 100) * int(intensity*255) / 100
			clamp := func(v int) uint8 {
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v)
			}
			img.SetRGBA(x, y, color.RGBA{clamp(int(c.R) + n), clamp(int(c.G) + n), clamp(int(c.B) + n), 255})
		}
	}
}

// coverDesignKaleidoETK ETK style_single_1 忠实移植
func coverDesignKaleidoETK(img *image.RGBA, zh, en string, posters []image.Image) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if len(posters) == 0 {
		ink := color.RGBA{R: 16, G: 14, B: 20, A: 255}
		coverFill(img, img.Bounds(), ink)
		return
	}
	main := posters[0]
	colors := vicetkDominantMacaron(main, 6)
	// ETK：bg_color = darken(colors[0], 0.85)
	bgC := colors[0]
	bgC.R = uint8(float64(bgC.R) * 0.85)
	bgC.G = uint8(float64(bgC.G) * 0.85)
	bgC.B = uint8(float64(bgC.B) * 0.85)
	card1C, card2C := colors[1], colors[2]

	// 背景：原图模糊(blur 50) + bg_color 按 color_ratio 0.8 混合
	bg := image.NewRGBA(img.Bounds())
	coverCrop(bg, main, bg.Bounds())
	vicetkBlurish(bg, 25) // 半径 25×3pass ≈ 高斯 50
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg.RGBAAt(x, y)
			mix := func(cc uint8, bb uint8, ratio float64) uint8 {
				return uint8(float64(cc)*(1-ratio) + float64(bb)*ratio)
			}
			bg.SetRGBA(x, y, color.RGBA{mix(c.R, bgC.R, .8), mix(c.G, bgC.G, .8), mix(c.B, bgC.B, .8), 255})
		}
	}
	coverFill(img, img.Bounds(), color.RGBA{0, 0, 0, 0})
	draw.Draw(img, img.Bounds(), bg, image.Point{}, draw.Src)
	vicetkFilmGrain(img, 0.03)

	// 三张卡：主卡=正方裁切圆角；辅卡=同图模糊+卡色混合
	cardSize := int(float64(h) * 0.7)
	mainCard := vicetkRoundedCard(main, cardSize, cardSize/8)
	mkAux := func(blurR int, mixC color.RGBA, ratio float64) *image.RGBA {
		sq := image.NewRGBA(image.Rect(0, 0, cardSize, cardSize))
		draw.Draw(sq, sq.Bounds(), main, image.Point{}, draw.Src)
		vicetkBlurish(sq, blurR)
		for y := 0; y < cardSize; y++ {
			for x := 0; x < cardSize; x++ {
				c := sq.RGBAAt(x, y)
				sq.SetRGBA(x, y, color.RGBA{
					uint8(float64(c.R)*0.5 + float64(mixC.R)*0.5),
					uint8(float64(c.G)*0.5 + float64(mixC.G)*0.5),
					uint8(float64(c.B)*0.5 + float64(mixC.B)*0.5), 255})
			}
		}
		return vicetkRoundedCard(sq, cardSize, cardSize/8)
	}
	_ = card1C
	aux1 := mkAux(8, card1C, .5)
	aux2 := mkAux(16, card2C, .6)

	// 卡位置：ETK center=(w - h*0.5, h/2)，角度 36/18/0（辅2→辅1→主）
	center := image.Point{X: w - int(float64(h)*0.5), Y: h / 2}
	type cardDraw struct {
		img    *image.RGBA
		angle  float64
		off    [2]int
		blur   int
		opacity float64
	}
	draws := []cardDraw{
		{aux2, 36, [2]int{10, 16}, 12, .4},
		{aux1, 18, [2]int{15, 22}, 15, .5},
		{mainCard, 0, [2]int{20, 26}, 18, .6},
	}
	for _, d := range draws {
		vicetkShadowRotate(img, d.img, d.angle, d.off[0], d.off[1], d.blur, d.opacity, center)
	}

	// 左侧标题：zh = h*0.17、en = h*0.07，左 25% 中心，白字 + 落影
	zhSize := float64(h) * 0.17
	enSize := float64(h) * 0.07
	leftX := int(float64(w) * 0.25)
	zw := coverTextWidthFor(zh, zhSize, coverWenKai)
	zhX := leftX - zw/2
	zhY := h/2 - int(zhSize) - int(enSize)/2 - 5
	// 简化落影：黑字偏移 3~12px 画 5 层
	for off := 3; off <= 12; off += 2 {
		coverDrawTextFor(img, zh, zhSize, zhX+off, zhY+off, color.RGBA{A: 75}, coverWenKai)
	}
	coverDrawTextFor(img, zh, zhSize, zhX, zhY, color.RGBA{R: 255, G: 255, B: 255, A: 229}, coverWenKai)
	if en != "" {
		ew := coverTextWidthFor(en, enSize, coverWenKai)
		enX := leftX - ew/2
		enY := zhY + int(zhSize) + int(enSize)
		for off := 2; off <= 6; off += 2 {
			coverDrawTextFor(img, en, enSize, enX+off, enY+off, color.RGBA{A: 75}, coverWenKai)
		}
		coverDrawTextFor(img, en, enSize, enX, enY, color.RGBA{R: 255, G: 255, B: 255, A: 229}, coverWenKai)
	}
}
