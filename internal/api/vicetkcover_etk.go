package api

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"time"

	xdraw "golang.org/x/image/draw"
)

// ========== ETK style_single_1 忠实移植（对齐原版 2026-12-01）==========
// 原版：services/cover_generator/styles/style_single_1.py（1920×1080）。
// 本轮逐项对齐原版：标准 HSV 主色提取（此前 s/v 语义颠倒，主色全错）、
// 中心裁方 + CatmullRom 缩放、3×box blur 逼近高斯、卡片真实柔影
// （阴影层高斯模糊后与卡片分别旋转 expand 再贴）、文字独立阴影层整层模糊（发光感）。

var vicetkEtkRand = rand.New(rand.NewSource(time.Now().UnixNano()))

// vicetkGrainIntensity 胶片颗粒强度（原版 0.03；预览 480p 下可调低）
var vicetkGrainIntensity = 0.012

// ---- 标准 HSV（对齐 colorsys.rgb_to_hsv：s=d/max, v=max）----

func vicetkHSV(c color.RGBA) (h, s, v float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx := max(r, max(g, b))
	mn := min(r, min(g, b))
	d := mx - mn
	if d > 0 {
		switch mx {
		case r:
			h = math.Mod((g-b)/d, 6)
		case g:
			h = (b-r)/d + 2
		default:
			h = (r-g)/d + 4
		}
		h /= 6
		if h < 0 {
			h += 1
		}
	}
	if mx > 0 {
		s = d / mx
	}
	v = mx
	return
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

func vicetkClampF(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

// vicetkMacaronColor ETK adjust_color_macaron
func vicetkMacaronColor(c color.RGBA) color.RGBA {
	h, s, v := vicetkHSV(c)
	s = vicetkClampF(s, 0.3, 0.7)
	v = vicetkClampF(v, 0.6, 0.85)
	r, g, b := vicetkHSVToRGB(h, s, v)
	return color.RGBA{r, g, b, 255}
}

// vicetkColorDist ETK color_distance
func vicetkColorDist(c1, c2 color.RGBA) float64 {
	h1, s1, v1 := vicetkHSV(c1)
	h2, s2, v2 := vicetkHSV(c2)
	hd := math.Abs(h1 - h2)
	if hd > 0.5 {
		hd = 1 - hd
	}
	return hd*5 + math.Abs(s1-s2) + math.Abs(v1-v2)
}

// vicetkIsNotBW ETK is_not_black_white_gray_near
func vicetkIsNotBW(c color.RGBA) bool {
	r, g, b := float64(c.R), float64(c.G), float64(c.B)
	if (r < 20 && g < 20 && b < 20) || (r > 235 && g > 235 && b > 235) {
		return false
	}
	if math.Abs(r-g) < 10 && math.Abs(g-b) < 10 && math.Abs(r-b) < 10 {
		return false
	}
	return true
}

// vicetkDominantMacaron ETK find_dominant_macaron_colors（频次降序取候选，
// 不洗牌——洗牌由调用方 coverDesignKaleidoETK 执行，与原版主函数一致）
func vicetkDominantMacaron(img image.Image, num int) []color.RGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := 150.0 / float64(max(w, h))
	sw, sh := max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
	small := image.NewRGBA(image.Rect(0, 0, sw, sh))
	xdraw.CatmullRom.Scale(small, small.Bounds(), img, b, draw.Src, nil)

	seen := map[color.RGBA]int{}
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			c := small.RGBAAt(x, y)
			c.A = 255
			if vicetkIsNotBW(c) {
				seen[c]++
			}
		}
	}
	type kv struct {
		c color.RGBA
		n int
	}
	var cands []kv
	for c, n := range seen {
		cands = append(cands, kv{c, n})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].n > cands[j].n })
	if len(cands) > num*5 {
		cands = cands[:num*5]
	}

	var out []color.RGBA
	for _, k := range cands {
		adj := vicetkMacaronColor(k.c)
		dup := false
		for _, e := range out {
			if vicetkColorDist(adj, e) < 0.15 {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, adj)
			if len(out) >= num {
				break
			}
		}
	}
	soft := []color.RGBA{{237, 159, 77, 255}, {186, 225, 255, 255}, {255, 223, 186, 255}, {202, 231, 200, 255}}
	for len(out) < num {
		if len(out) == 0 {
			out = append(out, soft[vicetkEtkRand.Intn(len(soft))])
			continue
		}
		best, bestD := soft[0], -1.0
		for _, sc := range soft {
			d := math.MaxFloat64
			for _, e := range out {
				if dd := vicetkColorDist(sc, e); dd < d {
					d = dd
				}
			}
			if d > bestD {
				bestD, best = d, sc
			}
		}
		out = append(out, best)
	}
	return out
}

// ---- 高斯模糊（3 次可分离 box blur ≈ Pillow GaussianBlur），RGBA 四通道都模糊 ----

func vicetkBoxBlur(img *image.RGBA, radius int) {
	if radius <= 0 {
		return
	}
	bd := img.Bounds()
	w, h := bd.Dx(), bd.Dy()
	tmp := image.NewRGBA(bd)
	for y := 0; y < h; y++ {
		var rs, gs, bs, as, cnt int
		for x := 0; x <= radius && x < w; x++ {
			c := img.RGBAAt(x, y)
			rs += int(c.R)
			gs += int(c.G)
			bs += int(c.B)
			as += int(c.A)
			cnt++
		}
		for x := 0; x < w; x++ {
			if o := x - radius - 1; o >= 0 {
				c := img.RGBAAt(o, y)
				rs -= int(c.R)
				gs -= int(c.G)
				bs -= int(c.B)
				as -= int(c.A)
				cnt--
			}
			if in := x + radius; in < w {
				c := img.RGBAAt(in, y)
				rs += int(c.R)
				gs += int(c.G)
				bs += int(c.B)
				as += int(c.A)
				cnt++
			}
			if cnt > 0 {
				tmp.SetRGBA(x, y, color.RGBA{uint8(rs / cnt), uint8(gs / cnt), uint8(bs / cnt), uint8(as / cnt)})
			}
		}
	}
	for x := 0; x < w; x++ {
		var rs, gs, bs, as, cnt int
		for y := 0; y <= radius && y < h; y++ {
			c := tmp.RGBAAt(x, y)
			rs += int(c.R)
			gs += int(c.G)
			bs += int(c.B)
			as += int(c.A)
			cnt++
		}
		for y := 0; y < h; y++ {
			if o := y - radius - 1; o >= 0 {
				c := tmp.RGBAAt(x, o)
				rs -= int(c.R)
				gs -= int(c.G)
				bs -= int(c.B)
				as -= int(c.A)
				cnt--
			}
			if in := y + radius; in < h {
				c := tmp.RGBAAt(x, in)
				rs += int(c.R)
				gs += int(c.G)
				bs += int(c.B)
				as += int(c.A)
				cnt++
			}
			if cnt > 0 {
				img.SetRGBA(x, y, color.RGBA{uint8(rs / cnt), uint8(gs / cnt), uint8(bs / cnt), uint8(as / cnt)})
			}
		}
	}
}

// vicetkGaussian 3 次 box blur 逼近高斯（Pillow GaussianBlur 同思路）
func vicetkGaussian(img *image.RGBA, radius int) {
	for i := 0; i < 3; i++ {
		vicetkBoxBlur(img, radius)
	}
}

// ---- 缩放 / 裁切 ----

func vicetkScale(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	return dst
}

func vicetkCropSquare(src image.Image) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	s := min(w, h)
	out := image.NewRGBA(image.Rect(0, 0, s, s))
	draw.Draw(out, out.Bounds(), src, image.Pt((w-s)/2, (h-s)/2), draw.Src)
	return out
}

// vicetkRoundedCard ETK add_rounded_corners（2×超采样圆角）
func vicetkRoundedCard(src image.Image, size, radius int) *image.RGBA {
	sq := vicetkCropSquare(src)
	scaled := vicetkScale(sq, size, size)
	f := 2
	big := vicetkScale(scaled, size*f, size*f)
	r0 := float64(radius * f)
	cx := float64(size*f) / 2
	cy := float64(size*f) / 2
	for y := 0; y < size*f; y++ {
		for x := 0; x < size*f; x++ {
			dx := math.Abs(float64(x)+0.5 - cx)
			dy := math.Abs(float64(y)+0.5 - cy)
			hx := math.Max(dx-(cx-r0), 0)
			hy := math.Max(dy-(cy-r0), 0)
			keep := dx <= cx && dy <= cy && (math.Max(dx, dy) <= cx-r0 || hx*hx+hy*hy <= r0*r0)
			if !keep {
				big.SetRGBA(x, y, color.RGBA{})
			}
		}
	}
	return vicetkScale(big, size, size)
}

// ---- 旋转（BICUBIC 近似：双线性采样，expand） ----

func vicetkBilinear(img *image.RGBA, x, y float64) color.RGBA {
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	fx, fy := x-float64(x0), y-float64(y0)
	lerp := func(a, b color.RGBA, t float64) color.RGBA {
		return color.RGBA{
			uint8(float64(a.R)*(1-t) + float64(b.R)*t),
			uint8(float64(a.G)*(1-t) + float64(b.G)*t),
			uint8(float64(a.B)*(1-t) + float64(b.B)*t),
			uint8(float64(a.A)*(1-t) + float64(b.A)*t),
		}
	}
	c00 := img.RGBAAt(x0, y0)
	c10 := img.RGBAAt(x0+1, y0)
	c01 := img.RGBAAt(x0, y0+1)
	c11 := img.RGBAAt(x0+1, y0+1)
	return lerp(lerp(c00, c10, fx), lerp(c01, c11, fx), fy)
}

// vicetkRotateExpand 逆时针旋转 expand（PIL rotate expand=True 语义）
func vicetkRotateExpand(card *image.RGBA, angle float64) *image.RGBA {
	b := card.Bounds()
	w, h := b.Dx(), b.Dy()
	rad := angle * math.Pi / 180
	cos, sin := math.Cos(rad), math.Sin(rad)
	nw := int(math.Abs(float64(w)*cos)+math.Abs(float64(h)*sin)) + 1
	nh := int(math.Abs(float64(w)*sin)+math.Abs(float64(h)*cos)) + 1
	out := image.NewRGBA(image.Rect(0, 0, nw, nh))
	cx, cy := float64(w)/2, float64(h)/2
	nx, ny := float64(nw)/2, float64(nh)/2
	for y := 0; y < nh; y++ {
		for x := 0; x < nw; x++ {
			dx, dy := float64(x)-nx, float64(y)-ny
			// 逆时针 angle（对齐 PIL Image.rotate：正角度逆时针、→ 变 ↗）。
			// 此前 sin 符号反了，成了顺时针（→ 变 ↘），缎带数字方向错。
			sx := cos*dx - sin*dy + cx
			sy := sin*dx + cos*dy + cy
			if sx >= 0 && sx < float64(w)-1 && sy >= 0 && sy < float64(h)-1 {
				out.SetRGBA(x, y, vicetkBilinear(card, sx, sy))
			}
		}
	}
	return out
}

// ---- 贴图（alpha over 混合） ----

func vicetkComposite(dst, src *image.RGBA, ox, oy int) {
	sb := src.Bounds()
	dl, dt := dst.Bounds().Dx(), dst.Bounds().Dy()
	for y := 0; y < sb.Dy(); y++ {
		dy := oy + y
		if dy < 0 || dy >= dt {
			continue
		}
		for x := 0; x < sb.Dx(); x++ {
			dx := ox + x
			if dx < 0 || dx >= dl {
				continue
			}
			sr, sg, sbv, sa := src.At(x, y).RGBA()
			a := uint32(sa >> 8)
			if a == 0 {
				continue
			}
			dr, dg, db, _ := dst.At(dx, dy).RGBA()
			na := 255 - a
			dst.SetRGBA(dx, dy, color.RGBA{
				uint8((dr*na + (sr>>8)*a) / 255),
				uint8((dg*na + (sg>>8)*a) / 255),
				uint8((db*na + (sbv>>8)*a) / 255),
				255,
			})
		}
	}
}

// vicetkShadowRotate ETK add_shadow_and_rotate：阴影层高斯模糊后与卡分别旋转 expand 再贴
func vicetkShadowRotate(canvas *image.RGBA, card *image.RGBA, angle float64, offX, offY, blur int, opacity float64, center image.Point) {
	b := card.Bounds()
	w, h := b.Dx(), b.Dy()
	padding := max(blur*4, 100)
	shadow := image.NewRGBA(image.Rect(0, 0, w+padding*2, h+padding*2))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			_, _, _, a := card.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			shadow.SetRGBA(x+padding, y+padding, color.RGBA{0, 0, 0, uint8(float64(a>>8) * opacity)})
		}
	}
	vicetkGaussian(shadow, blur)
	rotShadow := vicetkRotateExpand(shadow, angle)
	rotCard := vicetkRotateExpand(card, angle)
	vicetkComposite(canvas, rotShadow, center.X-rotShadow.Bounds().Dx()/2+offX, center.Y-rotShadow.Bounds().Dy()/2+offY)
	vicetkComposite(canvas, rotCard, center.X-rotCard.Bounds().Dx()/2, center.Y-rotCard.Bounds().Dy()/2)
}

// ---- 颗粒（Box-Muller 高斯噪声） ----

func vicetkGaussRand() float64 {
	u1 := vicetkEtkRand.Float64()
	if u1 < 1e-12 {
		u1 = 1e-12
	}
	u2 := vicetkEtkRand.Float64()
	return math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
}

func vicetkFilmGrain(img *image.RGBA, intensity float64) {
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			c := img.RGBAAt(x, y)
			// 每通道独立高斯噪声（原版 np.random.normal shape(h,w,3)）
			nr := int(vicetkGaussRand() * intensity * 255)
			ng := int(vicetkGaussRand() * intensity * 255)
			nb := int(vicetkGaussRand() * intensity * 255)
			clamp := func(v int) uint8 {
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v)
			}
			img.SetRGBA(x, y, color.RGBA{clamp(int(c.R) + nr), clamp(int(c.G) + ng), clamp(int(c.B) + nb), 255})
		}
	}
}

func vicetkMix(a, b uint8, ratio float64) uint8 {
	return uint8(float64(a)*(1-ratio) + float64(b)*ratio)
}

func vicetkAuxCard(square *image.RGBA, size, blur int, mixC color.RGBA, colorRatio float64) *image.RGBA {
	sq := image.NewRGBA(square.Bounds())
	draw.Draw(sq, sq.Bounds(), square, image.Point{}, draw.Src)
	vicetkGaussian(sq, blur)
	for y := 0; y < sq.Bounds().Dy(); y++ {
		for x := 0; x < sq.Bounds().Dx(); x++ {
			c := sq.RGBAAt(x, y)
			sq.SetRGBA(x, y, color.RGBA{
				vicetkMix(c.R, mixC.R, colorRatio),
				vicetkMix(c.G, mixC.G, colorRatio),
				vicetkMix(c.B, mixC.B, colorRatio), 255})
		}
	}
	return vicetkRoundedCard(sq, size, size/8)
}

func vicetkTextMetrics(size float64, family coverFont) (ascent, height int) {
	face := coverFaceFor(size, family)
	if face == nil {
		return int(size * 0.8), int(size * 1.2)
	}
	return face.Metrics().Ascent.Ceil(), face.Metrics().Height.Ceil()
}

// coverKaleidoFallback Go 移植版（Python 渲染器不可用时的兜底，本地测试也走这里）
func coverKaleidoFallback(img *image.RGBA, zh, en string, posters []image.Image) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if len(posters) == 0 {
		coverFill(img, img.Bounds(), color.RGBA{16, 14, 20, 255})
		return
	}
	main := posters[0]
	// 绝对像素值按 1080p 基准缩放（预览 480p / 生成 1080p 视觉一致）
	s := float64(h) / 1080.0

	colors := vicetkDominantMacaron(main, 6)
	vicetkEtkRand.Shuffle(len(colors), func(i, j int) { colors[i], colors[j] = colors[j], colors[i] })

	bgC := color.RGBA{uint8(float64(colors[0].R) * 0.85), uint8(float64(colors[0].G) * 0.85), uint8(float64(colors[0].B) * 0.85), 255}
	card1C, card2C := colors[1], colors[2]

	// 背景：原图 fit → 高斯模糊 50 → 与 bgC 按 0.8 混合
	bg := image.NewRGBA(img.Bounds())
	coverCrop(bg, main, bg.Bounds())
	vicetkGaussian(bg, max(1, int(50*s)))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg.RGBAAt(x, y)
			bg.SetRGBA(x, y, color.RGBA{vicetkMix(c.R, bgC.R, .8), vicetkMix(c.G, bgC.G, .8), vicetkMix(c.B, bgC.B, .8), 255})
		}
	}
	draw.Draw(img, img.Bounds(), bg, image.Point{}, draw.Src)
	vicetkFilmGrain(img, vicetkGrainIntensity)

	// 三卡：中心裁方 + CatmullRom 缩放；辅卡模糊后与卡色混合（0.5 / 0.6）
	cardSize := int(float64(h) * 0.7)
	square := vicetkScale(vicetkCropSquare(main), cardSize, cardSize)
	mainCard := vicetkRoundedCard(square, cardSize, cardSize/8)
	aux1 := vicetkAuxCard(square, cardSize, max(1, int(8*s)), card1C, 0.5)
	aux2 := vicetkAuxCard(square, cardSize, max(1, int(16*s)), card2C, 0.6)

	center := image.Point{X: w - int(float64(h)*0.5), Y: h / 2}
	vicetkShadowRotate(img, aux2, 36, int(10*s), int(16*s), max(1, int(12*s)), 0.4, center)
	vicetkShadowRotate(img, aux1, 18, int(15*s), int(22*s), max(1, int(15*s)), 0.5, center)
	vicetkShadowRotate(img, mainCard, 0, int(20*s), int(26*s), max(1, int(18*s)), 0.6, center)

	// 标题：独立阴影层（基于 bg 色深色）多层偏移 → 整层模糊 12 → 白字层
	zhSize := float64(h) * 0.17
	enSize := float64(h) * 0.07
	leftX := int(float64(w) * 0.25)
	leftY := h / 2
	shC := color.RGBA{uint8(float64(bgC.R) * 0.8), uint8(float64(bgC.G) * 0.8), uint8(float64(bgC.B) * 0.8), 75}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 229}

	textLayer := image.NewRGBA(img.Bounds())
	shadowLayer := image.NewRGBA(img.Bounds())

	zhAsc, zhH := vicetkTextMetrics(zhSize, coverWenKai)
	enAsc, _ := vicetkTextMetrics(enSize, coverWenKai)
	zhW := coverTextWidthFor(zh, zhSize, coverWenKai)
	zhX := leftX - zhW/2
	zhTop := leftY - zhH - int(enSize)/2 - int(5*s)
	zhBase := zhTop + zhAsc
	for _, off := range []int{3, 5, 7, 9, 11} {
		coverDrawTextFor(shadowLayer, zh, zhSize, zhX+off, zhBase+off, shC, coverWenKai)
	}
	coverDrawTextFor(textLayer, zh, zhSize, zhX, zhBase, white, coverWenKai)

	if en != "" {
		enW := coverTextWidthFor(en, enSize, coverWenKai)
		enX := leftX - enW/2
		enTop := zhTop + zhH + int(enSize)
		enBase := enTop + enAsc
		for off := 2; off <= 6; off++ {
			coverDrawTextFor(shadowLayer, en, enSize, enX+off, enBase+off, shC, coverWenKai)
		}
		coverDrawTextFor(textLayer, en, enSize, enX, enBase, white, coverWenKai)
	}

	vicetkGaussian(shadowLayer, max(1, int(12*s)))
	vicetkComposite(img, shadowLayer, 0, 0)
	vicetkComposite(img, textLayer, 0, 0)
}

// coverDesignKaleidoETK 幻彩叠影（ETK 单图1）——直接调用 ETK 原版 Python/PIL 渲染器，
// 100% 复现原版效果（不再用 Go 手写翻译，规避 HSV/高斯模糊/旋转/字体的细节偏差）。
// Python 输出固定 1920×1080 PNG，缩放到 img 尺寸；Python 不可用时回退 Go 实现。
func coverDesignKaleidoETK(img *image.RGBA, zh, en string, posters []image.Image) {
	if len(posters) == 0 {
		coverFill(img, img.Bounds(), color.RGBA{16, 14, 20, 255})
		return
	}
	main := posters[0]

	// 海报写临时文件（Python 侧按路径读）
	f, err := os.CreateTemp("", "kaleido_poster_*.png")
	if err != nil {
		coverKaleidoFallback(img, zh, en, posters)
		return
	}
	defer os.Remove(f.Name())
	if err := png.Encode(f, main); err != nil {
		f.Close()
		coverKaleidoFallback(img, zh, en, posters)
		return
	}
	f.Close()

	// 调 ETK 原版渲染器，按目标分辨率直接渲染（省 1080p 高斯模糊 + 缩放）
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	cmd := exec.Command("python3", "/app/kaleido/render.py", f.Name(), zh, en, strconv.Itoa(w), strconv.Itoa(h))
	out, err := cmd.Output()
	if err != nil {
		coverKaleidoFallback(img, zh, en, posters)
		return
	}
	rendered, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		coverKaleidoFallback(img, zh, en, posters)
		return
	}
	draw.Draw(img, img.Bounds(), rendered, image.Point{}, draw.Src)
}
