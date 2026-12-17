package api

import (
	"crypto/sha1"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
)

// ==================== 刮削核心 ====================
//
// 一个片目：TMDB 详情 → NFO（影片 / 剧 / 季 / 集）→ 图片（海报、背景、logo、季海报、集剧照）。
// 产物交给 metaWriter，写到哪里、覆不覆盖由 writer 决定。
//
// 日志口径（2026-09-28 起）：每个产物一行，写清从哪下的、多大、多久、落在哪 ——
// 此前一个片目只有一行汇总，图床配错、某几集剧照 404、探测失败都要翻代码才知道。
// 逐个产物的行走 vlog（跟「详细日志」开关），片目开头与结尾的汇总走 log。
// 已存在跳过的不逐个打：重刮一部两百集的剧就是四百行「已存在」，汇总里给个数足够。

// scrapeImgWorkers 一个片目内同时拉几张图。
// 此前逐张串行，一部两百集的综艺光集剧照就要几分钟。图床是 TMDB 的 CDN（或用户配的反代），
// 不碰 115，没有风控顾虑；参考项目都没对图床限速（qmediasync 是 5 个片目并行、片目内串行）。
// 不开更多：走代理时一窝蜂打出去容易被限流，反而更慢（imgcache.go 同一个考虑，上限 6）。
// 只在片目内并行，片目之间仍一个一个来：事后收拾（scrapeCompensate）与进度都按片目算
const scrapeImgWorkers = 4

// sharedStillMin 同一季里至少几集共用一张剧照才算占位图。
// 上下集共用一张（前后篇）是正常的，三集起才像是上传者拿同一张图糊弄过去
const sharedStillMin = 3

// scrapeSession 一次刮削任务：跨片目共享的依赖与图片缓存
type scrapeSession struct {
	localeOnce sync.Once
	localeLibs []embyMediaFolder
	localeCfg  embyRefreshCfg
	tc         *TmdbClient
	opts       fileScrapeOpts
	w          metaWriter
	rep        scrapeReporter
	// imgs 这次任务已下载过的图（尺寸 + 路径 → 内容）：季海报与主海报撞图、
	// 关掉占位剧照判定时几十集共用一张剧照，都只下一次
	imgs   map[string]*fetchedImage
	imgsMu sync.Mutex // 片目内并发拉图时护着 imgs
	// fetch 拉图的实现（测试换成桩）；会被并发调用
	fetch func(imgPath, size string) ([]byte, string, error)
}

type fetchedImage struct {
	data []byte
	url  string
	err  error
}

func newScrapeSession(tc *TmdbClient, opts fileScrapeOpts, w metaWriter, rep scrapeReporter) *scrapeSession {
	return &scrapeSession{tc: tc, opts: opts, w: w, rep: rep, imgs: map[string]*fetchedImage{},
		fetch: tmdbFetchImageSized}
}

// titleScrapeStat 一个片目的账单
type titleScrapeStat struct {
	Wrote       []string // 写入的文件名（汇总日志用）
	written     []string // 写入的本地绝对路径（片目被移走时回收，见 scrapeCompensate）
	Skipped     int      // 已存在、按「只补缺失」跳过
	Reused      int      // 复用本次任务已下载的图
	Placeholder int      // 判为占位剧照、没写的集
	Failed      int
	Gone        bool // 写入时发现目录已不在（片目刚被移走 / 删掉）
}

// summary 写入的文件名：集 NFO / 集剧照成批出现，按类归并成计数，免得一部剧刷一整屏
func (st *titleScrapeStat) summary() string {
	var fixed []string
	epNFO, epThumb := 0, 0
	for _, n := range st.Wrote {
		switch {
		case strings.HasSuffix(n, "-thumb.jpg"):
			epThumb++
		case strings.HasSuffix(n, ".nfo") && n != "tvshow.nfo" && n != "season.nfo" && n != "movie.nfo":
			epNFO++
		default:
			fixed = append(fixed, n)
		}
	}
	if epNFO > 0 {
		fixed = append(fixed, fmt.Sprintf("视频 NFO×%d", epNFO))
	}
	if epThumb > 0 {
		fixed = append(fixed, fmt.Sprintf("集剧照×%d", epThumb))
	}
	return strings.Join(fixed, " ")
}

// titleRun 刮一个片目时的状态
type titleRun struct {
	locale scrapeLocale
	s      *scrapeSession
	t      scrapeTitle
	st     *titleScrapeStat
	// tmdbID 自愈后的编号（目录名标记的查无条目时按标题搜到的那个）
	tmdbID  int
	eps     []scrapeEp
	seasons map[int]map[int]tmdbEpisodeInfo
}

// scrapeEp 片目里一个能解析出季集号的视频
type scrapeEp struct {
	v           scrapeVideo
	season, ep  int
	end         int  // 双集文件的结束集号，单集为 0（剧照只取开始那集）
	placeholder bool // 占位剧照：不写 -thumb.jpg
}

// scrapeTitleMeta 刮一个片目，返回账单
func (s *scrapeSession) scrapeTitleMeta(t scrapeTitle) *titleScrapeStat {
	r := &titleRun{s: s, t: t, st: &titleScrapeStat{}, tmdbID: t.TmdbID, seasons: map[int]map[int]tmdbEpisodeInfo{}}
	if t.Kind == "tv" {
		for _, v := range t.Videos {
			if season, ep, end := scrapeEpisodeSpan(v.Name); ep > 0 {
				r.eps = append(r.eps, scrapeEp{v: v, season: season, ep: ep, end: end})
			}
		}
	}
	s.localeOnce.Do(func() {
		if cfg, ok := loadEmbyRefreshCfg(); ok {
			s.localeCfg = cfg
			if err := embyGetJSON(cfg.ServerURL, cfg.APIKey, "/Library/VirtualFolders", nil, &s.localeLibs); err != nil {
				log.Printf("[影视刮削] 读取 Emby 媒体库语言设置失败，沿用默认配置: %v", err)
			}
		}
	})
	r.locale = selectScrapeLocale(embyPathOf(s.localeCfg, t.localPath()), s.localeLibs)
	if r.locale.Library != "" {
		log.Printf("[影视刮削] 《%s》采用 Emby 库《%s》：元数据语言 %s、认证地区 %s、图片语言 %s", t.Title, r.locale.Library, r.locale.Metadata, r.locale.Country, r.locale.Image)
	}
	r.run()
	s.rep.sub("", 0, 0, "")
	return r.st
}

func (r *titleRun) logv(format string, args ...any) {
	vlog("[影视刮削]   "+format, args...)
}

// fail 记一处错误：进任务结果，也打日志
func (r *titleRun) fail(format string, args ...any) {
	r.st.Failed++
	r.s.rep.errf("%s: "+format, append([]any{r.t.Title}, args...)...)
}

// skip 这个产物按「只补缺失」会被跳过吗（跳过就计数，调用方不再拉图 / 探测）
func (r *titleRun) skip(d metaDest, name string) bool {
	if sk, ok := r.s.w.(metaSkipper); ok && sk.skip(d, name) {
		r.st.Skipped++
		return true
	}
	return false
}

// movieArtNames 电影片目级的几张图。多版本时改按视频名写（<视频名>-poster.jpg，见 multiVersion）
var movieArtNames = map[string]bool{"poster.jpg": true, "fanart.jpg": true, "clearlogo.png": true, "landscape.jpg": true}

// multiVersion 电影片目里有两个及以上视频。
// 视频名不以目录名开头时（我们的重命名模板正是如此），Emby 把同目录的几个视频当成几部独立的电影，
// 目录级的 poster.jpg / fanart.jpg 不知道归谁、一律不用，只认按视频名配对的 <视频名>-poster.jpg。
// 2026-09-30《夏洛特烦恼》两个版本现场：NFO 按视频名写所以生效，图全是目录级的，Emby 里一张都没有
//
// 平铺片目（视频直接放在分类目录里）同样按视频名写：目录里放着几十部电影，目录级的图归谁都不对
func (r *titleRun) multiVersion() bool {
	return r.t.Kind != "tv" && (len(r.t.Videos) >= 2 || r.t.Solo)
}

// skipPerVideo 电影的片目级图：Emby 已按视频名另存了一份（<视频名>-poster.jpg）就算有。
// 多版本电影 Emby 存图用这个名字并删掉我们的 poster.jpg（见 perVideoImage），
// 不认的话每次刮削补一张、Emby 刷新删一张，来回折腾；
// 多版本变回单版本（洗版删掉一个）时，留下那个视频的按名图同样算数，不必再下一张目录级的
func (r *titleRun) skipPerVideo(name string) bool {
	if r.t.Kind == "tv" || !movieArtNames[name] {
		return false
	}
	kind := strings.TrimSuffix(name, filepath.Ext(name))
	for _, v := range r.t.Videos {
		for _, ext := range []string{".jpg", ".png"} {
			if r.skip(v.Dir, v.Name+"-"+kind+ext) {
				return true
			}
		}
	}
	return false
}

// localArt 多版本要按视频名补的图，本地有没有现成的一份可以直接拿来：
// 目录级的那张（单版本时刮的，后来又进了一个版本），或别的版本已有的按名图（Emby 自己存的也算）。
// 有就不去图床再下一遍。强制覆盖时不用：用户要的就是重新拉
func (r *titleRun) localArt(name string) (data []byte, from string) {
	if r.s.opts.Force {
		return nil, ""
	}
	kind, ext := strings.TrimSuffix(name, filepath.Ext(name)), filepath.Ext(name)
	type cand struct{ dir, name string }
	var cands []cand
	if !r.t.Solo { // 平铺片目的「目录级」是整个分类目录的，不是这一部的图
		cands = append(cands, cand{r.t.Dir.Local, name})
	}
	for _, v := range r.t.Videos {
		cands = append(cands, cand{v.Dir.Local, v.Name + "-" + kind + ext})
	}
	for _, c := range cands {
		if c.dir == "" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(c.dir, c.name)); err == nil && len(b) > 0 {
			return b, c.name
		}
	}
	return nil, ""
}

// retireDirArt 多版本的每个视频都有了自己的那张之后，目录级的同一张就没用了（Emby 不认，
// 还会把它当成「已刮过」挡住只补缺失）。交给 writer 收掉：它知道哪些是网盘镜像、不能删
func (r *titleRun) retireDirArt(name string) {
	rt, ok := r.s.w.(metaRetirer)
	if !ok || r.t.Dir.Local == "" || r.t.Solo { // 平铺片目：分类目录里的图不归它管
		return
	}
	kind, ext := strings.TrimSuffix(name, filepath.Ext(name)), filepath.Ext(name)
	for _, v := range r.t.Videos {
		if v.Dir.Local == "" || !localMetaExists(v.Dir.Local, v.Name+"-"+kind+ext) {
			return
		}
	}
	if rt.retire(r.t.Dir, name) {
		r.logv("✂ %s：各版本都有按视频名的一份了，收掉目录级的这张 → %s", name, r.t.Dir.Local)
	}
}

// put 写一个产物；how 是日志里「怎么来的」那一截
func (r *titleRun) put(d metaDest, name string, data []byte, how string) bool {
	wrote, err := r.s.w.put(d, name, data)
	switch {
	case errors.Is(err, errMetaDirGone):
		if !r.st.Gone {
			r.logv("○ %s 所在目录已不在（片目可能刚被整理 / 删除挪走），本部后续产物都会跳过", name)
		}
		r.st.Gone = true
		return false
	case err != nil:
		r.fail("写 %s 失败 %v", name, err)
		return false
	case !wrote:
		r.st.Skipped++
		return false
	}
	r.st.Wrote = append(r.st.Wrote, name)
	if d.Local != "" {
		r.st.written = append(r.st.written, filepath.Join(d.Local, name))
	}
	// VICETK: 图片类产物用中文类别标签的简洁日志（用户要求：去 URL/大小/耗时，
	// 一眼看出拉了哪类图到哪部片）。非图片产物（NFO/字幕等）保留原明细格式
	if kind, ok := scrapeImageKindLabel(name); ok {
		switch kind {
		case "季图像":
			r.logv("【季图像】拉取完成 -%s → %s", name, destShort(d))
		case "集图像":
			base := strings.TrimSuffix(name, filepath.Ext(name))
			base = strings.TrimSuffix(base, "-thumb")
			r.logv("【集图像】拉取完成 ✎ %s → %s", base, destShort(d))
		default:
			r.logv("【%s】拉取完成 ✎ → %s", kind, destShort(d))
		}
	} else {
		r.logv("✎ %s%s → %s", name, how, metaDestText(d))
	}
	return true
}

// scrapeImageKindLabel 图片产物文件名 → 中文类别（真图才算；NFO 等返回 false）
func scrapeImageKindLabel(name string) (string, bool) {
	n := strings.ToLower(name)
	switch {
	case n == "poster.jpg" || n == "poster.png":
		return "海报", true
	case n == "fanart.jpg" || n == "fanart.png":
		return "背景图", true
	case n == "landscape.jpg" || n == "landscape.png":
		return "缩略图", true
	case n == "clearlogo.png" || n == "clearlogo.jpg" || n == "logo.png" || n == "logo.jpg":
		return "徽标", true
	case strings.HasPrefix(n, "season") && strings.HasSuffix(n, "-poster.jpg") || strings.HasSuffix(n, "-poster.png"):
		return "季图像", true
	case strings.HasSuffix(n, "-thumb.jpg") || strings.HasSuffix(n, "-thumb.png"):
		return "集图像", true
	case n == "backdrop.jpg" || n == "backdrop.png":
		return "背景图", true
	}
	// -poster / -fanart 等按视频名的横幅变体
	base := filepath.Base(n)
	if strings.HasSuffix(base, "-poster.jpg") || strings.HasSuffix(base, "-poster.png") {
		return "海报", true
	}
	if strings.HasSuffix(base, "-fanart.jpg") || strings.HasSuffix(base, "-fanart.png") {
		return "背景图", true
	}
	return "", false
}

// destShort 日志里的目标短路径（片目层级：分类/片目，去掉媒体根前缀长路径）
func destShort(d metaDest) string {
	s := metaDestText(d)
	if root := strings.TrimRight(localMediaRoot(), "/"); root != "" && strings.HasPrefix(s, root+"/") {
		return s[len(root)+1:]
	}
	return s
}

func metaDestText(d metaDest) string {
	if d.Local != "" {
		return d.Local
	}
	return "网盘 " + d.CloudRel
}

// imgReq 要拉的一张图（TMDB 路径 + 尺寸档）
type imgReq struct{ path, size string }

func (q imgReq) key() string { return q.size + q.path }

// imgGot 一张图的拉取结果。img 为 nil 表示任务被停、没去拉
type imgGot struct {
	img    *fetchedImage
	reused bool
	took   time.Duration
}

// fetchImages 并发拉一批图（至多 scrapeImgWorkers 张同时），结果与 reqs 一一对应。
// 同一次任务里同尺寸同路径只下一次：本任务早先下过的直接复用，这一批里重复的只下第一张。
// 只管下载，不写文件、不记错 —— 写入与日志由调用方按原顺序串行做，writer 与账单都不是并发安全的，
// 日志顺序也跟着稳定
func (r *titleRun) fetchImages(phase string, reqs []imgReq, labels []string) []imgGot {
	out := make([]imgGot, len(reqs))
	first := map[string]int{} // key → 这一批里第一次出现的下标
	var jobs []int
	var dups [][2]int // {重复的下标, 第一次出现的下标}
	r.s.imgsMu.Lock()
	for i, q := range reqs {
		if img, ok := r.s.imgs[q.key()]; ok {
			out[i] = imgGot{img: img, reused: true}
			continue
		}
		if j, ok := first[q.key()]; ok {
			dups = append(dups, [2]int{i, j})
			continue
		}
		first[q.key()] = i
		jobs = append(jobs, i)
	}
	r.s.imgsMu.Unlock()

	done := len(reqs) - len(jobs)
	var progMu sync.Mutex
	if len(jobs) > 0 {
		r.s.rep.sub(phase, done, len(reqs), "")
	}
	ch := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(scrapeImgWorkers, len(jobs)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				if r.s.rep.stopped() {
					continue // 排空队列，不再发请求
				}
				q := reqs[i]
				start := time.Now()
				data, url, err := r.s.fetch(q.path, q.size)
				if imgFetchTimedOut(err) && !r.s.rep.stopped() {
					// 图床偶尔整批卡住几秒（2026-10-04 现场：一千多张剧照里 4 张超时，任务就成了「部分失败」），超时的再试一次
					data, url, err = r.s.fetch(q.path, q.size)
				}
				img := &fetchedImage{data: data, url: url, err: err}
				if err == nil {
					// 只缓存成功的：失败多半是图床临时不通，下一个片目遇到同一张图该再试
					r.s.imgsMu.Lock()
					r.s.imgs[q.key()] = img
					r.s.imgsMu.Unlock()
				}
				out[i] = imgGot{img: img, took: time.Since(start)}
				progMu.Lock()
				done++
				r.s.rep.sub(phase, done, len(reqs), labels[i])
				progMu.Unlock()
			}
		}()
	}
	for _, i := range jobs {
		ch <- i
	}
	close(ch)
	wg.Wait()

	for _, d := range dups {
		if g := out[d[1]]; g.img != nil {
			// 第一张拉失败的，重复的那几张跟着算失败（各记一处错），不算复用
			out[d[0]] = imgGot{img: g.img, reused: g.img.err == nil}
		}
	}
	return out
}

// settleImage 一张图拉完之后：失败记一处错误；成功返回日志里「怎么来的」那一截
func (r *titleRun) settleImage(name string, g imgGot) (how string, ok bool) {
	switch {
	case g.img == nil:
		return "", false
	case g.img.err != nil:
		r.fail("拉图失败 %s ← %s：%v", name, g.img.url, g.img.err)
		return "", false
	case g.reused:
		r.st.Reused++
		return fmt.Sprintf(" ← 复用本次已下载的 %s", g.img.url), true
	}
	return fmt.Sprintf(" ← %s（%s，%s）", g.img.url, humanBytes(len(g.img.data)), g.took.Round(100*time.Millisecond)), true
}

// season 某季的集信息（每个片目每季只打一次 TMDB，结果带日志）
func (r *titleRun) season(n int) map[int]tmdbEpisodeInfo {
	if m, ok := r.seasons[n]; ok {
		return m
	}
	start := time.Now()
	m, cached, err := r.s.tc.tmdbSeasonEpisodesLang(r.tmdbID, n, firstNonEmpty(r.locale.Metadata, "zh-CN"))
	switch {
	case err != nil:
		r.fail("TMDB 第 %d 季集信息失败 %v（集 NFO 只有季集号，没有集剧照）", n, err)
	case cached:
		r.logv("GET /tv/%d/season/%d：%d 集（缓存）", r.tmdbID, n, len(m))
	default:
		r.logv("GET /tv/%d/season/%d：%d 集（%s）", r.tmdbID, n, len(m), time.Since(start).Round(100*time.Millisecond))
	}
	r.seasons[n] = m
	return m
}

func otherKind(kind string) string {
	if kind == "tv" {
		return "movie"
	}
	return "tv"
}

// tmdbBodyNames 详情里的片名与原名（电影 title / original_title，剧集 name / original_name）
func tmdbBodyNames(body []byte) []string {
	var d struct {
		Title         string `json:"title"`
		OriginalTitle string `json:"original_title"`
		Name          string `json:"name"`
		OriginalName  string `json:"original_name"`
	}
	_ = json.Unmarshal(body, &d)
	return []string{d.Title, d.OriginalTitle, d.Name, d.OriginalName}
}

func (r *titleRun) run() {
	t, s := r.t, r.s
	kind := t.Kind
	// images 随详情一次带回（clearlogo / landscape 从这里挑），不多打一次 TMDB。
	// 不写 include_image_language 时 TMDB 只回 zh 与无语言的图，英文 logo 就挑不到了
	imageLangs := r.locale.imageLanguages()
	params := map[string]string{"language": firstNonEmpty(r.locale.Metadata, "zh-CN"), "append_to_response": "credits,images,release_dates",
		"include_image_language": strings.Join(imageLangs[:len(imageLangs)-1], ",") + ",null"}
	if kind == "tv" {
		// 剧集的 credits 只是最新一季的常驻演员，老季的主演一个都不在；aggregate_credits 汇总所有季，
		// 与演职人员补全（fetchTitleCredits）同一份名单。credits 留着兜底
		params["append_to_response"] = "credits,aggregate_credits,images,content_ratings"
	}
	s.rep.sub("详情", 0, 0, "")
	start := time.Now()
	body, err := s.tc.get("/"+kind+"/"+strconv.Itoa(r.tmdbID), params)
	if err != nil {
		// 编号是另一种类型的（剧集分类里放着电影，或反过来）：按标题搜只会串到同名的别的条目上，
		// 2026-10-30 现场「何以当归」（电影 1263063）按剧集搜到了 294730。说清楚，让用户挪目录
		if other := otherKind(kind); isTmdbNotFound(err) && t.Title != "" {
			if ob, oerr := s.tc.get("/"+other+"/"+strconv.Itoa(r.tmdbID), map[string]string{"language": "zh-CN"}); oerr == nil &&
				titleLevelOf(t.Title, tmdbBodyNames(ob)...) == titleExact {
				r.fail("TMDB 编号 %d 是%s，不是%s：片目放错了分类，在网盘上挪到%s分类后再刮",
					r.tmdbID, mediaLabel(other), mediaLabel(kind), mediaLabel(other))
				return
			}
		}
		// 详情 404 = 目录名标记的 tmdb id 查无条目（整理时匹配错/条目已删）：
		// 回退按标题+年份搜一次，自愈错误 ID。只认片名完全相同的：搜索按别名、译名也会命中，
		// 名字不一样的条目拿来写 NFO 就是悄悄串号
		var alt *TmdbMedia
		if kind == "tv" {
			alt, _ = s.tc.SearchTV(t.Title, t.Year)
		} else {
			alt, _ = s.tc.SearchMovie(t.Title, t.Year)
		}
		if alt == nil || alt.TmdbID == 0 {
			r.fail("TMDB 详情失败 %v（id=%d，按标题搜索也未命中）", err, r.tmdbID)
			return
		}
		if titleLevelOf(t.Title, alt.Title, alt.OriginalTitle) != titleExact {
			r.fail("TMDB 详情失败 %v（id=%d）；按标题搜到的是《%s》(id=%d)，片名不同，不替换：请在详情里指定正确的编号",
				err, r.tmdbID, alt.Title, alt.TmdbID)
			return
		}
		log.Printf("[影视刮削] ⚠ %s: 标记 id=%d 查无详情，按标题匹配到同名的 id=%d，改用它（目录名里的编号没改）", t.Title, r.tmdbID, alt.TmdbID)
		body, err = s.tc.get("/"+kind+"/"+strconv.Itoa(alt.TmdbID), params)
		if err != nil {
			r.fail("TMDB 详情失败 %v", err)
			return
		}
		// NFO 的 uniqueid 与逐集信息都要用自愈后的 id：沿用旧 id 的话 NFO 里写的仍是
		// 查无条目的那个，剧集每季的集信息也会全部拉空
		r.tmdbID = alt.TmdbID
	}
	r.logv("GET /%s/%d 详情（%s）", kind, r.tmdbID, time.Since(start).Round(100*time.Millisecond))

	if s.opts.WriteNFO {
		if kind == "movie" {
			r.movieNFO(body)
		} else {
			r.tvNFO(body)
		}
	}
	if s.opts.WriteImages && !s.rep.stopped() && !r.st.Gone {
		r.images(body)
	}
}

// ---- NFO ----

func (r *titleRun) movieNFO(body []byte) {
	t := r.t
	var d struct {
		Title         string  `json:"title"`
		OriginalTitle string  `json:"original_title"`
		Overview      string  `json:"overview"`
		VoteAverage   float64 `json:"vote_average"`
		ReleaseDate   string  `json:"release_date"`
		Runtime       int     `json:"runtime"`
		IMDbID        string  `json:"imdb_id"`
		Genres        []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Credits struct {
			Cast []tmdbCastMember `json:"cast"`
			Crew []tmdbCrewMember `json:"crew"`
		} `json:"credits"`
		ProductionCompanies []struct {
			Name string `json:"name"`
		} `json:"production_companies"`
	}
	if json.Unmarshal(body, &d) != nil {
		r.fail("详情解析失败")
		return
	}
	regionID, countries := regionNFO(r.s.tc, body, r.tmdbID, "movie")
	if regionID != "" {
		d.IMDbID = regionID
	}
	nfo := nfoMovie{
		Countries: countries,
		MPAA:      scrapeCertification(body, r.locale.Country, "movie"),
		LockData:  true,
		Title:     d.Title, OriginalTitle: d.OriginalTitle, Plot: d.Overview,
		Ratings: []nfoRating{{Name: "tmdb", Max: 10, Default: true, Value: d.VoteAverage}},
		Year:    dateYear(d.ReleaseDate), Premiered: d.ReleaseDate,
		Runtime: d.Runtime,
		UniqueIDs: []nfoUniqueID{
			{Type: "tmdb", Default: true, Value: strconv.Itoa(r.tmdbID)},
			{Type: "imdb", Value: d.IMDbID},
		},
		TmdbID: strconv.Itoa(r.tmdbID), IMDbID: d.IMDbID,
	}
	for _, g := range d.Genres {
		nfo.Genres = append(nfo.Genres, g.Name)
	}
	// VICETK：omit_director_emby 开（默认）→ NFO 不写导演/编剧元素。
	// Emby NFO 导入器固定把导演插到 People 最前（演员顺序被压）；导演信息
	// 由演职人员补全写进 Emby，不丢。Kodi 等播放器需要时在刮削设置里关掉。
	if !loadScrapeCfg().OmitDirectorEmby {
		nfo.Directors = r.localizedCrew(d.Credits.Crew, crewIsDirector, d.Title, nfo.Year, "movie")
		nfo.Writers = r.localizedCrew(d.Credits.Crew, crewIsWriter, d.Title, nfo.Year, "movie")
	}
	nfo.Actors = r.localizedActors(d.Credits.Cast, d.Title, nfo.Year, "movie")
	for _, pc := range d.ProductionCompanies {
		nfo.Studios = append(nfo.Studios, pc.Name)
	}
	names := videoNFONames(t.Videos)
	for i, name := range names {
		if r.s.rep.stopped() || r.st.Gone {
			return
		}
		r.s.rep.sub("影片 NFO", i, len(names), name)
		// 与视频同名的 NFO 放在视频旁边；没有视频时兜底的 movie.nfo 放标题目录
		dest := t.Dir
		if i < len(t.Videos) {
			dest = t.Videos[i].Dir
		}
		if r.skip(dest, name) {
			continue
		}
		if b, err := marshalNFO(nfo); err == nil {
			if r.put(dest, name, b, "") {
				// VICETK：缓存这份 NFO（Emby FullRefresh 覆写后回写用，见 vicetktransmark.go）
				vicetkCacheScrapedNFO("movie", r.tmdbID, filepath.Join(dest.Local, name), b)
			}
		}
	}
}

func (r *titleRun) tvNFO(body []byte) {
	t := r.t
	var d struct {
		Name         string  `json:"name"`
		OriginalName string  `json:"original_name"`
		Overview     string  `json:"overview"`
		VoteAverage  float64 `json:"vote_average"`
		FirstAirDate string  `json:"first_air_date"`
		Genres       []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Networks []struct {
			Name string `json:"name"`
		} `json:"networks"`
		IMDbID  string `json:"imdb_id"`
		Credits struct {
			Cast []tmdbCastMember `json:"cast"`
		} `json:"credits"`
		AggregateCredits struct {
			Cast []tmdbAggregateCast `json:"cast"`
		} `json:"aggregate_credits"`
		Seasons []struct {
			SeasonNumber int    `json:"season_number"`
			Name         string `json:"name"`
			Overview     string `json:"overview"`
			AirDate      string `json:"air_date"`
		} `json:"seasons"`
	}
	if json.Unmarshal(body, &d) != nil {
		r.fail("详情解析失败")
		return
	}
	regionID, countries := regionNFO(r.s.tc, body, r.tmdbID, "tv")
	if regionID != "" {
		d.IMDbID = regionID
	}
	nfo := nfoTVShow{
		Countries: countries,
		MPAA:      scrapeCertification(body, r.locale.Country, "tv"),
		LockData:  true,
		Title:     d.Name, OriginalTitle: d.OriginalName, Plot: d.Overview,
		Ratings: []nfoRating{{Name: "tmdb", Max: 10, Default: true, Value: d.VoteAverage}},
		Year:    dateYear(d.FirstAirDate), Premiered: d.FirstAirDate,
		UniqueIDs: []nfoUniqueID{{Type: "tmdb", Default: true, Value: strconv.Itoa(r.tmdbID)}},
		TmdbID:    strconv.Itoa(r.tmdbID),
	}
	for _, g := range d.Genres {
		nfo.Genres = append(nfo.Genres, g.Name)
	}
	for _, nw := range d.Networks {
		nfo.Studios = append(nfo.Studios, nw.Name)
	}
	// 演员取 aggregate_credits（所有季），拿不到再退回 credits（最新一季）。
	// 此前取的是 created_by（主创）当演员写，剧的演员表基本是空的
	cast := aggregateCastOf(d.AggregateCredits.Cast)
	if len(cast) == 0 {
		cast = d.Credits.Cast
	}
	nfo.Actors = r.localizedActors(cast, d.Name, nfo.Year, "tv")
	r.s.rep.sub("剧 / 季 NFO", 0, 0, "tvshow.nfo")
	if !r.skip(t.Dir, "tvshow.nfo") {
		if b, err := marshalNFO(nfo); err == nil {
			if r.put(t.Dir, "tvshow.nfo", b, "") {
				vicetkCacheScrapedNFO("tv", r.tmdbID, filepath.Join(t.Dir.Local, "tvshow.nfo"), b)
			}
		}
	}
	// 季级 NFO：季名 / 简介 / 首播都在详情的 seasons 里，不用再按季请求
	seasonDirs := scrapeSeasonDirs(t.Videos, t.Dir)
	for _, sn := range d.Seasons {
		dest, ok := seasonDirs[sn.SeasonNumber]
		if !ok || r.skip(dest, "season.nfo") {
			continue
		}
		b, err := marshalNFO(nfoSeason{
			Title: sn.Name, Plot: sn.Overview, Premiered: sn.AirDate,
			Year: dateYear(sn.AirDate), SeasonNumber: sn.SeasonNumber,
		})
		if err == nil {
			r.put(dest, "season.nfo", b, fmt.Sprintf("（第 %d 季）", sn.SeasonNumber))
		}
	}
	// 集级 NFO：每集与 STRM 同基名（xxx.strm → xxx.nfo）落在集文件旁，
	// TMDB 集信息（标题/首播/简介/剧照）。
	// 解析不出集号的集文件跳过（tvshow.nfo 与海报仍正常生成）
	for i, e := range r.eps {
		if r.s.rep.stopped() || r.st.Gone {
			return
		}
		name := e.v.Name + ".nfo"
		r.s.rep.sub("集 NFO", i, len(r.eps), name)
		r.dropPlaceholderEpNFO(e.v.Dir, name)
		if r.skip(e.v.Dir, name) {
			continue
		}
		var nfos []nfoEpisode
		var titles []string
		for n := e.ep; n == e.ep || n <= e.end; n++ {
			ep := r.season(e.season)[n]
			epNFO := nfoEpisode{
				Season: e.season, Episode: n, Title: ep.Name, Aired: ep.AirDate, Plot: ep.Overview,
				UniqueIDs: []nfoUniqueID{{Type: "tmdb", Default: true, Value: strconv.Itoa(r.tmdbID)}},
			}
			if ep.VoteAverage > 0 {
				epNFO.Ratings = []nfoRating{{Name: "tmdb", Max: 10, Default: true, Value: ep.VoteAverage}}
			}
			if ep.StillPath != "" {
				// 走 tmdbImageURL：图床地址填成 …/t/p/w500 时直接拼会变成 …/t/p/w500/t/p/w500/xx.jpg
				epNFO.Thumb = tmdbImageURL(tmdbImageBase(), "w500", ep.StillPath)
			}
			nfos = append(nfos, epNFO)
			if ep.Name != "" {
				titles = append(titles, ep.Name)
			}
		}
		tag := fmt.Sprintf("E%02d", e.ep)
		if e.end > e.ep {
			tag += fmt.Sprintf("-E%02d", e.end)
		}
		how := fmt.Sprintf("（S%02d%s %s）", e.season, tag, strings.Join(titles, " / "))
		if b, err := marshalEpisodeNFO(nfos); err == nil {
			r.put(e.v.Dir, name, b, how)
		}
	}
}

// dropPlaceholderEpNFO 「只补缺失」时，本地那份集 NFO 是 Emby 替认不出的集写的空壳就删掉、照常重写。
// 整理落盘到刮削之间隔着几十秒（同一轮还在整理别的条目），这期间 Emby 扫库扫到新 STRM、
// 又开着 NFO 保存器，会按文件名先写一份：没有 uniqueid、没有简介，集名是文件名里 SxxExx 之后那段
// （2026-10-17 凡人修仙传 E195，Emby 里集名成了「.WEB-DL.HDR.H265.AAC」）。
// 只认「既没有 uniqueid 也没有简介」：本站写的集 NFO 一定带 uniqueid，Emby 自己刮到的也带，
// 都不会被当成空壳
func (r *titleRun) dropPlaceholderEpNFO(d metaDest, name string) {
	if r.s.opts.Force || d.Local == "" {
		return
	}
	p := filepath.Join(d.Local, name)
	b, err := os.ReadFile(p)
	if err != nil || !placeholderEpisodeNFO(b) {
		return
	}
	if os.Remove(p) == nil {
		r.logv("○ %s 是 Emby 按文件名写的空壳（没有 TMDB 信息），重写", name)
	}
}

// placeholderEpisodeNFO 集 NFO 里既没有 uniqueid 也没有简介
func placeholderEpisodeNFO(b []byte) bool {
	var d struct {
		XMLName   xml.Name
		Plot      string   `xml:"plot"`
		UniqueIDs []string `xml:"uniqueid"`
		TmdbID    string   `xml:"tmdbid"`
	}
	if xml.Unmarshal(b, &d) != nil || d.XMLName.Local != "episodedetails" {
		return false // 读不懂的不动：可能是用户自己写的
	}
	for _, u := range d.UniqueIDs {
		if strings.TrimSpace(u) != "" {
			return false
		}
	}
	return strings.TrimSpace(d.Plot) == "" && strings.TrimSpace(d.TmdbID) == ""
}

// ---- 图片 ----

func (r *titleRun) images(body []byte) {
	t := r.t
	var d struct {
		PosterPath   string `json:"poster_path"`
		BackdropPath string `json:"backdrop_path"`
		Seasons      []struct {
			SeasonNumber int    `json:"season_number"`
			PosterPath   string `json:"poster_path"`
		} `json:"seasons"`
		Images struct {
			Posters   []tmdbImage `json:"posters"`
			Logos     []tmdbImage `json:"logos"`
			Backdrops []tmdbImage `json:"backdrops"`
		} `json:"images"`
	}
	if json.Unmarshal(body, &d) != nil {
		return
	}
	langs := r.locale.imageLanguages()
	if p := pickTMDBImage(d.Images.Posters, langs, ""); p != "" {
		d.PosterPath = p
	}
	backdrop := d.BackdropPath
	if backdrop == "" {
		// 详情没给主背景时从 images 里挑一张（MoviePilot scraper.py 同款兜底），无语言的优先：
		// 带字的那种是 landscape 的料。images 已随详情带回，不多发请求
		backdrop = pickTMDBImage(d.Images.Backdrops, append([]string{""}, langs[:len(langs)-1]...), "")
		if backdrop != "" {
			r.logv("○ 详情没有主背景图，从 TMDB 图片列表里挑了一张")
		}
	}
	r.noteArtGap(backdrop == "")
	landscape := pickTMDBImage(d.Images.Backdrops, langs[:len(langs)-1], "")
	if landscape == backdrop {
		landscape = "" // 兜底挑中的就是带字的那张：别复制一份 fanart 充数
	}
	images := [][2]string{
		{d.PosterPath, "poster.jpg"},
		{backdrop, "fanart.jpg"},
		// clearlogo 只要 PNG：TMDB 的 logo 有一部分是 SVG，Emby 不认
		{pickTMDBImage(d.Images.Logos, langs, ".png"), "clearlogo.png"},
		// landscape 是带片名字样的横图，只从有语言的背景里挑；
		// 无语言的背景就是 fanart 那张，挑不到宁可不写，别复制一份 fanart 充数
		{landscape, "landscape.jpg"},
	}
	if t.Kind == "tv" {
		have := map[int]bool{}
		for _, e := range r.eps {
			have[e.season] = true
		}
		for _, sn := range d.Seasons {
			if r.locale.Library != "" && r.locale.Image != r.locale.Metadata && (len(have) == 0 || have[sn.SeasonNumber]) {
				b, err := r.s.tc.get(fmt.Sprintf("/tv/%d/season/%d/images", r.tmdbID, sn.SeasonNumber), map[string]string{"include_image_language": strings.Join(langs[:len(langs)-1], ",") + ",null"})
				if err != nil {
					r.fail("季 %d 图片语言查询失败: %v", sn.SeasonNumber, err)
					continue
				}
				var imgs struct {
					Posters []tmdbImage `json:"posters"`
				}
				if err := json.Unmarshal(b, &imgs); err != nil {
					r.fail("季 %d 图片列表解析失败: %v", sn.SeasonNumber, err)
					continue
				}
				if p := pickTMDBImage(imgs.Posters, langs, ""); p != "" {
					sn.PosterPath = p
				}
			}
			// 只写本地有的季：TMDB 上 20 季的剧库里只有 1 季，没必要把 20 张季海报都拉下来
			if sn.PosterPath == "" || (len(have) > 0 && !have[sn.SeasonNumber]) {
				continue
			}
			images = append(images, [2]string{sn.PosterPath, fmt.Sprintf("season%02d-poster.jpg", sn.SeasonNumber)})
		}
	}
	// 先问 writer 要不要（已有的不拉），要的一起并发拉，再按原顺序写
	var reqs []imgReq
	var names []string
	var dests []metaDest
	multi := r.multiVersion()
	var retire []string
	for _, img := range images {
		if img[0] == "" {
			r.logv("○ %s：TMDB 上没有这张图", img[1])
			continue
		}
		if multi && movieArtNames[img[1]] {
			// 多版本：每个视频一张 <视频名>-poster.jpg。本地已有的（目录级那张、别的版本那张）
			// 直接拷过去，都没有才下载 —— 几个版本要下的是同一张图，fetchImages 按路径合并，只下一次
			kind, ext := strings.TrimSuffix(img[1], filepath.Ext(img[1])), filepath.Ext(img[1])
			for _, v := range t.Videos {
				name := v.Name + "-" + kind + ext
				if r.skip(v.Dir, name) {
					continue
				}
				if data, from := r.localArt(img[1]); data != nil {
					if r.put(v.Dir, name, data, " ← 沿用本地 "+from+"（不重新下载）") {
						r.st.Reused++
					}
					continue
				}
				reqs = append(reqs, imgReq{path: img[0], size: "original"})
				names = append(names, name)
				dests = append(dests, v.Dir)
			}
			retire = append(retire, img[1])
			continue
		}
		if r.skip(t.Dir, img[1]) || r.skipPerVideo(img[1]) {
			continue
		}
		reqs = append(reqs, imgReq{path: img[0], size: "original"})
		names = append(names, img[1])
		dests = append(dests, t.Dir)
	}
	got := r.fetchImages("图片", reqs, names)
	for i, g := range got {
		if r.s.rep.stopped() || r.st.Gone {
			return
		}
		if how, ok := r.settleImage(names[i], g); ok {
			r.put(dests[i], names[i], g.img.data, how)
		}
	}
	if r.s.rep.stopped() || r.st.Gone {
		return
	}
	for _, name := range retire {
		r.retireDirArt(name)
	}
	if t.Kind == "tv" {
		r.episodeStills()
	}
}

// noteArtGap 记下这一部 TMDB 有没有背景图（ScrapeArtGap）：没有的话海报墙把背景图降成提示，不算缺失。
// 只在拿到详情之后调：下载失败不走这里，照常算缺、下次再补。有图了就删行（TMDB 后来补了图）
func (r *titleRun) noteArtGap(noBackdrop bool) {
	if r.t.Key == "" || model.DB == nil {
		return
	}
	if !noBackdrop {
		model.DB.Delete(&model.ScrapeArtGap{}, "key = ?", r.t.Key)
		return
	}
	model.DB.Save(&model.ScrapeArtGap{Key: r.t.Key, TmdbID: r.tmdbID, NoBackdrop: true, CheckedAt: time.Now()})
}

// episodeStills 集剧照：xxx.strm → xxx-thumb.jpg 落在集文件旁，Emby 按这个名字配对成集缩略图。
//
// 占位剧照（opts.SkipSharedStills）：综艺在 TMDB 上常见几十集挂同一张图，或者每集各传一份
// 内容相同的图。两道判定都**只在同一季内**比 —— 不同季共用一张定妆照不稀奇，
// 而一季里三集以上撞图基本就是占位：
//  1. TMDB 同一季里 still_path 被 ≥ sharedStillMin 集共用 → 这些集连下载都省了；
//  2. 下载下来内容 sha1 相同的 ≥ sharedStillMin 张 → 不写（路径不同、内容一样，只能下完才知道）。
//
// 参考项目（LitePan strmscrape/write_tv.go、MoviePilot themoviedb/scraper.py）都是有 still_path 就下，
// 没有这层判定；这里是自己加的
func (r *titleRun) episodeStills() {
	skipShared := r.s.opts.SkipSharedStills
	// 先判已有再请求季信息，已刮过的剧整季零请求
	var todo []*scrapeEp
	for i := range r.eps {
		e := &r.eps[i]
		if r.skip(e.v.Dir, e.v.Name+"-thumb.jpg") {
			continue
		}
		todo = append(todo, e)
	}
	if len(todo) == 0 {
		return
	}
	stillOf := func(e *scrapeEp) string { return r.season(e.season)[e.ep].StillPath }

	// 判定一：同一季 TMDB 上的 still_path 共用计数（按 TMDB 全季算，不只算本地缺图的这几集）
	if skipShared {
		shared := map[int]map[string]bool{}
		for _, e := range todo {
			if _, done := shared[e.season]; done {
				continue
			}
			count := map[string]int{}
			for _, info := range r.season(e.season) {
				if info.StillPath != "" {
					count[info.StillPath]++
				}
			}
			shared[e.season] = map[string]bool{}
			for p, n := range count {
				if n >= sharedStillMin {
					shared[e.season][p] = true
					r.logv("○ 第 %d 季有 %d 集共用同一张剧照（TMDB %s），按占位图处理，这些集不写集剧照",
						e.season, n, p)
				}
			}
		}
		for _, e := range todo {
			if shared[e.season][stillOf(e)] {
				e.placeholder = true
			}
		}
	}

	// 先把要写的都下下来（并发），判定二要看内容；一季几百张 w780 剧照几十 MB，放得下
	type got struct {
		e    *scrapeEp
		img  *fetchedImage
		how  string
		hash string
	}
	var want []*scrapeEp
	var reqs []imgReq
	var names []string
	// TMDB 上没剧照的集汇总成一行：一部上千集的番剧几百集没剧照，「只补缺失」每刮一次都会再碰到它们，
	// 逐集打一行就是几百行刷屏（2026-10-04 现场，蜡笔小新改一集季集，刮削日志刷了几百行）
	var noStill []string
	for _, e := range todo {
		name := e.v.Name + "-thumb.jpg"
		if e.placeholder {
			r.st.Placeholder++
			continue
		}
		still := stillOf(e)
		if still == "" {
			noStill = append(noStill, fmt.Sprintf("S%02dE%02d", e.season, e.ep))
			continue
		}
		want = append(want, e)
		reqs = append(reqs, imgReq{path: still, size: "w780"})
		names = append(names, name)
	}
	if n := len(noStill); n > 0 {
		const show = 5
		eg := strings.Join(noStill[:min(n, show)], "、")
		if n > show {
			eg += " …"
		}
		r.logv("○ %d 集 TMDB 上没有剧照，不写集剧照（%s）", n, eg)
	}
	res := r.fetchImages("集剧照", reqs, names)
	if r.s.rep.stopped() || r.st.Gone {
		return
	}
	var fetched []got
	for i, g := range res {
		how, ok := r.settleImage(names[i], g)
		if !ok {
			continue
		}
		fetched = append(fetched, got{e: want[i], img: g.img, how: how, hash: fmt.Sprintf("%x", sha1.Sum(g.img.data))})
	}

	// 判定二：同一季内容相同的
	dup := map[string]bool{} // 季号 + hash
	if skipShared {
		count := map[string]int{}
		for _, g := range fetched {
			count[fmt.Sprintf("%d/%s", g.e.season, g.hash)]++
		}
		logged := map[string]bool{}
		for _, g := range fetched {
			k := fmt.Sprintf("%d/%s", g.e.season, g.hash)
			if count[k] >= sharedStillMin {
				dup[k] = true
				if !logged[k] {
					logged[k] = true
					r.logv("○ 第 %d 季有 %d 集的剧照内容完全相同（如 %s），按占位图处理，不写",
						g.e.season, count[k], g.img.url)
				}
			}
		}
	}
	for _, g := range fetched {
		if r.st.Gone {
			return
		}
		if dup[fmt.Sprintf("%d/%s", g.e.season, g.hash)] {
			r.st.Placeholder++
			continue
		}
		r.put(g.e.v.Dir, g.e.v.Name+"-thumb.jpg", g.img.data, g.how)
	}
	r.s.rep.sub("集剧照", len(todo), len(todo), "")
}

// humanBytes 1234567 → 1.2MB
func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%dKB", n>>10)
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// imgFetchTimedOut 拉图超时（连接 / 等响应头）。只有超时值得当场重试：404 之类再拉也一样
func imgFetchTimedOut(err error) bool {
	var ne net.Error
	return err != nil && errors.As(err, &ne) && ne.Timeout()
}
