package api

// ==================== 入库通知：一部影视一张卡片 ====================
//
// 一次入库有两个来源：
//   第一级：整理完成（115-Station 移库成功）——TMDB 封面、画质、文件数、集数
//   第二级：Emby 扫描入库完成（Webhook library.new）——Emby 封面、评分、详情链接
// **两级合成同一张卡片**：按媒体键合并（mergeKey），谁先到谁建卡，后到的补字段。
// 各发各的时候一次入库要推两条几乎一样的消息，这是最招人烦的地方。
//
// 15 秒防抖（上限 120 秒强制发送）：同一轮的多部影视合并成一条，
// 企微 news 多卡片（每部一张封面），TG 一图 + 汇总列表。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"

	xdraw "golang.org/x/image/draw"
	_ "image/gif"
	_ "image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// mediaNotifEntry 一部影视的入库卡片。
// 字段是结构化的而不是拼好的文本：两级来源各填各的那几项，
// 合并时按字段取舍，渲染统一在 lines() 里做
type mediaNotifEntry struct {
	Title    string
	Year     string
	Kind     string  // 电影 / 剧集
	Source   string  // organize / emby；已发送后的延迟 webhook 去重用
	Category string  // 二级分类（整理侧）
	Rating   float64 // 评分（Emby 侧）
	Quality  string  // 画质：2160P HDR BLURAY（整理侧）
	Files    string  // 1 个文件 · 27.4 GB（整理侧）
	Episodes string  // E01-E12（全）（整理侧）/ 集号文本（Emby 侧）
	// Season 剧集季号，队列先按「剧+季」累积 library.new 集号，
	// 发送前再把同剧同批的所有季合成一张卡（见 notifseries.go）。
	Season      int
	Seasons     seriesEpisodes
	WholeSeries bool
	Countries   []string
	// Eps 这一季已经通知过的集号。同一季的多条事件并进来时累加，
	// 渲染成 S01E01-E27（连续区间合并）
	Eps         []int
	Notes       []string
	PosterURL   string   // 公网封面 URL（TMDB）
	BackdropURL string   // TMDB 第一张背景图（fanart）——TG 入库卡片首图用
	Overview    string   // 剧情简介（TG 入库卡片「剧情」行；Emby 侧或整理侧）
	Actors      []string // 主演（Emby People 的 Actor / 整理侧 TMDB Cast）——「主演」行
	Genres      []string // 类型（Emby Genres，刮削后是中文）——「类型」行
	PosterAlt   string   // Emby 直链封面（内网，企微 picurl 可尝试）
	PosterData  []byte   // 封面字节（Emby 下载，TG 上传用）
	Link        string

	// Paths 这张卡涉及的本地路径（片目目录或 strm，已归一）。
	// 仅内存用（不带 json tag，不参与任何序列化）：卡片发出后写进
	// 「已发送」路径台账（medianotifsent.go），长期拦截 Emby 重启后的整批重推。
	// 收事件时只攒不记（防抖窗口内同片几十条事件），发出时统一落台账
	Paths []string
 VerifyAttempts int

	// 整理侧的原始数据：同一部剧一轮里可能分几个条目整理（散文件一集一个、多季合集一季一个），
	// 每个条目各排一张卡片，合并时要累加，Files / Episodes 在冲刷时按累加后的重算。
	// 只取第一张的话，8 个散文件的分享通知成「S01E01（缺 E02-E08）· 1 个文件」（2026-10-31 现场）
	orgMedia  *TmdbMedia
	orgVideos []remoteFile
	orgCount  int
	orgBytes  int64
}

// mergeKey 同一部影视的合并键。
//
// 剧集：不带年份（整理侧拿的是首播年，Emby 单集事件给的是这一集的年份，
// 带上年份反而合不到一起）。队列内保留季号以正确累计各季集数，
// 冲刷时再按同一部剧合并本批多季。季号未知（0）的 Series 事件按剧名入队。
func (e mediaNotifEntry) mergeKey() string {
	t := strings.ToLower(strings.TrimSpace(e.Title))
	if t == "" {
		return ""
	}
	if e.Kind == "剧集" {
		if e.Season > 0 {
			return fmt.Sprintf("tv:%s|s%d", t, e.Season)
		}
		return "tv:" + t
	}
	return "mv:" + t + "|" + e.Year
}

// looseKey 只看片名、不看年份的键（电影专用）。
//
// Emby 同一条目可能推两条 library.new：NFO 还没解析完时那条没有 ProductionYear，
// 之后那条才带上年份。两条的 mergeKey 不同，只按 mergeKey 去重就会一部片两张卡
// （2026-12-05 现场：星河战队：入侵）。剧集返回空串 —— 剧集的键本来就按季分，
// 没有「缺字段」这个问题
func (e mediaNotifEntry) looseKey() string {
	t := strings.ToLower(strings.TrimSpace(e.Title))
	if t == "" || e.Kind != "电影" {
		return ""
	}
	return "mv:" + t
}

// seasonKeyPrefix 这部剧所有季卡的键前缀（判「某剧已经有季卡了」用）
func (e mediaNotifEntry) seasonKeyPrefix() string {
	t := strings.ToLower(strings.TrimSpace(e.Title))
	if t == "" || e.Kind != "剧集" {
		return ""
	}
	return "tv:" + t + "|s"
}

// headline 首次整剧显示剧名与年份，单季追加显示本批季名。
func (e mediaNotifEntry) headline() string {
	if e.Kind == "剧集" && e.Season > 0 && !e.WholeSeries {
		t := e.Title
		if e.Year != "" {
			t += "（" + e.Year + "）"
		}
		return t + "，" + seasonLabelCN(e.Season)
	}
	if e.Year != "" {
		return e.Title + "（" + e.Year + "）"
	}
	return e.Title
}

// addEpisodes 累加这一季的集号（去重由渲染时做）
func (e *mediaNotifEntry) addEpisodes(eps ...int) {
	for _, x := range eps {
		if x > 0 {
			e.Eps = append(e.Eps, x)
		}
	}
}

// mergeSeriesInfo 把「剧级」条目的信息补进季卡。
//
// 与 mergeFrom 的区别：这里是**覆盖**而不是补空 —— 单集事件自带的 Overview 是
// 这一集的剧情、评分是这一集的评分、封面是这一集的剧照，拿它当整季的说明是错的；
// 剧级条目（Emby 的 Series 事件 / 整理侧的 TMDB 详情）才是整部剧的口径
func (e *mediaNotifEntry) mergeSeriesInfo(o mediaNotifEntry) {
	if len(o.Countries) > 0 {
		e.Countries = o.Countries
	}
	if o.Overview != "" {
		e.Overview = o.Overview
	}
	if o.Rating > 0 {
		e.Rating = o.Rating
	}
	if len(o.Actors) > 0 {
		e.Actors = o.Actors
	}
	if len(o.Genres) > 0 {
		e.Genres = o.Genres
	}
	if len(o.PosterData) > 0 {
		e.PosterData = o.PosterData
	}
	if o.PosterAlt != "" {
		e.PosterAlt = o.PosterAlt
	}
	if o.PosterURL != "" {
		e.PosterURL = o.PosterURL
	}
	if o.BackdropURL != "" {
		e.BackdropURL = o.BackdropURL
	}
	if o.Link != "" {
		e.Link = o.Link
	}
	if e.Year == "" {
		e.Year = o.Year
	}
	if e.Quality == "" {
		e.Quality = o.Quality
	}
	if e.Files == "" {
		e.Files = o.Files
	}
}

// lines 卡片正文。空字段不占行，别让卡片里留一堆「未知」
func (e mediaNotifEntry) lines() []string {
	var out []string
	head := []string{}
	if e.Kind != "" {
		icon := "🎬"
		if e.Kind == "剧集" {
			icon = "📺"
		}
		head = append(head, icon+" "+e.Kind)
	}
	if e.Category != "" && e.Category != e.Kind {
		head = append(head, e.Category)
	}
	if e.Rating > 0 {
		head = append(head, fmt.Sprintf("⭐ %.1f", e.Rating))
	}
	if len(head) > 0 {
		out = append(out, strings.Join(head, " · "))
	}
	if e.Quality != "" {
		out = append(out, "📀 "+e.Quality)
	}
	if e.Episodes != "" {
		out = append(out, "🎞 "+e.Episodes)
	}
	if e.Files != "" {
		out = append(out, "📦 "+e.Files)
	}
	return append(out, e.Notes...)
}

// body 正文文本
func (e mediaNotifEntry) body() string { return strings.Join(e.lines(), "\n") }

// summary 聚合列表里的一行简述
func (e mediaNotifEntry) summary() string {
	parts := []string{}
	if e.Kind != "" {
		parts = append(parts, e.Kind)
	}
	if e.Quality != "" {
		parts = append(parts, e.Quality)
	}
	if e.Episodes != "" {
		parts = append(parts, e.Episodes)
	}
	if e.Rating > 0 {
		parts = append(parts, fmt.Sprintf("⭐ %.1f", e.Rating))
	}
	return strings.Join(parts, " · ")
}

// mergeFrom 把另一条来源补进这张卡片：已有的字段不覆盖，
// 封面与详情链接偏向 Emby（评分、海报都是刮削完的成品）
func (e *mediaNotifEntry) mergeFrom(o mediaNotifEntry) {
	if e.Seasons == nil {
		e.Seasons = seriesEpisodes{}
	}
	if len(e.Seasons) == 0 {
		e.Seasons.merge(e.Season, e.Eps, nil)
	}
	if len(o.Seasons) > 0 {
		e.Seasons.merge(0, nil, o.Seasons)
	} else {
		e.Seasons.merge(o.Season, o.Eps, nil)
	}
	e.WholeSeries = e.WholeSeries || o.WholeSeries
	if len(e.Countries) == 0 {
		e.Countries = o.Countries
	}
	if e.Year == "" {
		e.Year = o.Year
	}
	if e.Kind == "" {
		e.Kind = o.Kind
	}
	if e.Category == "" {
		e.Category = o.Category
	}
	if e.Rating == 0 {
		e.Rating = o.Rating
	}
	if e.Quality == "" {
		e.Quality = o.Quality
	}
	if e.Files == "" {
		e.Files = o.Files
	}
	if e.Episodes == "" {
		e.Episodes = o.Episodes
	}
	// 季号与集号累加：Emby 一季几十条事件并进同一张卡，集数行才能拼成 E01-E27
	if e.Season == 0 {
		e.Season = o.Season
	}
	e.addEpisodes(o.Eps...)
	if len(o.PosterData) > 0 {
		e.PosterData = o.PosterData
	}
	if o.PosterAlt != "" {
		e.PosterAlt = o.PosterAlt
	}
	if e.PosterURL == "" {
		e.PosterURL = o.PosterURL
	}
	if e.BackdropURL == "" {
		e.BackdropURL = o.BackdropURL
	}
	if e.Overview == "" {
		e.Overview = o.Overview
	}
	if len(e.Actors) == 0 {
		e.Actors = o.Actors
	}
	if len(e.Genres) == 0 {
		e.Genres = o.Genres
	}
	if o.Link != "" {
		e.Link = o.Link
	}
	for _, n := range o.Notes {
		if !containsStr(e.Notes, n) {
			e.Notes = append(e.Notes, n)
		}
	}
	// 路径并集：同片两条来源（整理 / Emby）各带各的路径，台账两条都要有
	for _, p := range o.Paths {
		if !containsStr(e.Paths, p) {
			e.Paths = append(e.Paths, p)
		}
	}
	if o.orgMedia != nil {
		if e.orgMedia == nil {
			e.orgMedia = o.orgMedia
		}
		e.orgVideos = append(e.orgVideos, o.orgVideos...)
		e.orgCount += o.orgCount
		e.orgBytes += o.orgBytes
	}
}

// finalizeOrg 按累加后的整理数据重算文件数与集数（缺集要拿整批算，见 orgMedia 的注释）
func (e *mediaNotifEntry) finalizeOrg() {
	if e.orgMedia == nil {
		return
	}
	if e.orgCount > 0 {
		e.Files = fmt.Sprintf("%d 个文件 · %s", e.orgCount, humanSizeBytes(e.orgBytes))
	}
	if ep, miss := episodeRangeWithMissing(e.orgVideos, e.orgMedia); ep != "" {
		e.Episodes = ep + "（全）"
		if miss != "" {
			e.Episodes = ep + "（缺 " + miss + "）"
		}
	}
}

// mediaNotifQueued 这个合并键是否已经在待发队列里。
//
// Emby 一整季入库会为每一集推一条 library.new：第一集把卡片建起来（顺带取封面/
// 剧情/主演），后面几十条只需要把集号并进去。没有这个判断时，每条事件都会回查
// Emby、下载封面、查 TMDB —— 一季 40 集就是 40 次（现场日志的「卡片首图」42 行）
func mediaNotifQueued(key string) bool {
	if key == "" {
		return false
	}
	mediaNotif.mu.Lock()
	defer mediaNotif.mu.Unlock()
	for i := range mediaNotif.items {
		if mediaNotif.items[i].mergeKey() == key {
			return true
		}
	}
	return false
}

var mediaNotif struct {
	mu      sync.Mutex
	items   []mediaNotifEntry
	timer   *time.Timer
	firstAt time.Time
	sent    map[string]time.Time // 已经发出的媒体键；只拦截随后迟到的 Emby 回声
	holds   int                  // 正在跑的整理轮数，见 holdMediaNotif
}

// collapseSeriesCards 冲刷前的收口：一部剧有季卡时，把它的「剧卡」
// （Emby 的 Series 事件，季号未知）当成补充信息并进去，自己不再单独发。
//
// 顺序不保证：Series 事件可能先到（那时队列里还没有季卡），也可能后到。
// 这里在处理阶段统一收口，所以两种顺序结果一致
func collapseSeriesCards(items []mediaNotifEntry) []mediaNotifEntry {
	var out []mediaNotifEntry
	indices := map[string]int{}
	for _, e := range items {
		if e.Kind != "剧集" {
			out = append(out, e)
			continue
		}
		key := strings.ToLower(strings.TrimSpace(e.Title))
		if e.Seasons == nil {
			e.Seasons = seriesEpisodes{}
		}
		if len(e.Seasons) == 0 {
			e.Seasons.merge(e.Season, e.Eps, nil)
		}
		for _, vf := range e.orgVideos {
			p := parseVideoInDir(vf, nil, nil)
			s := p.Season
			if s <= 0 {
				s = 1
			}
			if e.orgMedia != nil && e.orgMedia.SeasonNum > 0 {
				s = e.orgMedia.SeasonNum
			}
			e.Seasons.merge(s, []int{p.Episode}, nil)
		}
		if i, ok := indices[key]; ok {
			out[i].mergeFrom(e)
			if e.WholeSeries {
				out[i].mergeSeriesInfo(e)
			}
		} else {
			indices[key] = len(out)
			out = append(out, e)
		}
	}
	for i := range out {
		if out[i].Kind != "剧集" {
			continue
		}
		if out[i].WholeSeries || len(out[i].Seasons) > 1 {
			out[i].Season = 0
		} else {
			for s := range out[i].Seasons {
				out[i].Season = s
			}
		}
	}
	return out
}

const mediaNotifSentWindow = 10 * time.Minute

// QueueMediaNotif 入队入库通知（15 秒防抖；累计超 105 秒立即冲刷）
func QueueMediaNotif(e mediaNotifEntry) {
	e.fillMediaTypes()
	if e.Title == "" {
		return
	}
	mediaNotif.mu.Lock()
	defer mediaNotif.mu.Unlock()
	now := time.Now()
	for key, at := range mediaNotif.sent {
		if now.Sub(at) > mediaNotifSentWindow {
			delete(mediaNotif.sent, key)
		}
	}
	key := e.mergeKey()
	// 剧集按本批实际集号去重，同季后续新增集数仍应通知。
	echoKeys := e.notificationEchoKeys()
	// 整理卡片通常先发，Emby 扫描完成可能几十秒乃至几分钟后才回 webhook。
	// 队列内合并管不到已经发出的卡片，因此只把迟到的 Emby 回声拦掉；新的整理动作
	// 仍允许再次通知，避免同一部剧稍后追加新集时被十分钟窗口误吞。
	if e.Source == "emby" && key != "" {
		allSent := len(echoKeys) > 0
		for _, k := range echoKeys {
			at, ok := mediaNotif.sent[k]
			if !ok || now.Sub(at) > mediaNotifSentWindow {
				allSent = false
				break
			}
		}
		if allSent {
			logTrace("[通知] ○ 跳过已发送片目的延迟 Emby 入库事件: %s", e.headline())
			return
		}
		// 迟到的那条没带年份（Emby 还没解析完 NFO）时键对不上，按片名再拦一次：
		// 已发出去的那张卡已经写着这部片，再推一张就是同一部片两条消息
		if e.Kind == "电影" && e.Year == "" {
			if at, ok := mediaNotif.sent[e.looseKey()]; ok && now.Sub(at) <= mediaNotifSentWindow {
				logTrace("[通知] ○ 跳过已发送片目的延迟 Emby 入库事件（卡片缺年份）: %s", e.headline())
				return
			}
		}
	}
	// 同一部影视的第二个来源（整理 / Emby 扫描）并进已有卡片，不新开一条
	merged := false
	if key != "" {
		for i := range mediaNotif.items {
			if mediaNotif.items[i].mergeKey() == key {
				mediaNotif.items[i].mergeFrom(e)
				merged = true
				break
			}
		}
	}
	// 同名电影一次带年份、一次不带，键就不一样了：Emby 在 NFO 还没解析完时先推一条
	// 没有 ProductionYear 的 library.new，NFO 写完后（或另一个条目）再推一条带年份的，
	// 一部片于是收两张卡（2026-12-05 现场：星河战队：入侵 连推两张，一张带（2012））。
	// 年份缺失的一侧按「同一部」处理：并进已有卡片，缺的那一半补上
	if !merged && e.Kind == "电影" {
		for i := range mediaNotif.items {
			o := mediaNotif.items[i]
			if o.Kind != "电影" || o.Season != 0 {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(o.Title), strings.TrimSpace(e.Title)) {
				continue
			}
			if o.Year != "" && e.Year != "" && o.Year != e.Year {
				continue // 同名不同年：翻拍片，各发一张
			}
			if mediaNotif.items[i].Year == "" {
				mediaNotif.items[i].Year = e.Year
			}
			mediaNotif.items[i].mergeFrom(e)
			merged = true
			break
		}
	}
	if !merged {
		mediaNotif.items = append(mediaNotif.items, e)
	}
	if mediaNotif.timer != nil {
		mediaNotif.timer.Stop()
	}
	if mediaNotif.firstAt.IsZero() {
		mediaNotif.firstAt = time.Now()
	}
	if mediaNotif.holds > 0 && time.Since(mediaNotif.firstAt) < mediaNotifHoldMax {
		mediaNotif.timer = nil // 整理还在跑：等它收尾再排冲刷，见 holdMediaNotif
		return
	}
	wait := 15 * time.Second
	if mediaNotif.holds == 0 && time.Since(mediaNotif.firstAt) > 105*time.Second {
		wait = 0
	}
	mediaNotif.timer = time.AfterFunc(wait, FlushMediaNotif)
}

// mediaNotifHoldMax 整理一轮再长，攒着的通知也最多压这么久
const mediaNotifHoldMax = 10 * time.Minute

// holdMediaNotif 整理一轮开始时调用，返回的函数在这一轮结束时调用。
// 期间入队的通知只攒着不冲刷：多季合集每一季是一个条目、处理一季要几十秒，
// 15 秒防抖兜不住，同一部剧就是一季一条（2026-10-04 现场：蜡笔小新 4 季 4 条）。
// 收尾后照常 15 秒防抖，给 Emby 的入库回声留出合并的时间
func holdMediaNotif() func() {
	mediaNotif.mu.Lock()
	mediaNotif.holds++
	mediaNotif.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mediaNotif.mu.Lock()
			defer mediaNotif.mu.Unlock()
			if mediaNotif.holds > 0 {
				mediaNotif.holds--
			}
			if mediaNotif.holds == 0 && len(mediaNotif.items) > 0 && mediaNotif.timer == nil {
				mediaNotif.timer = time.AfterFunc(15*time.Second, FlushMediaNotif)
			}
		})
	}
}

// FlushMediaNotif 冲刷并发送（单条富格式 / 多条合并）
func FlushMediaNotif() {
	mediaNotif.mu.Lock()
	items := mediaNotif.items
	mediaNotif.items = nil
	mediaNotif.firstAt = time.Time{}
	mediaNotif.timer = nil
	mediaNotif.mu.Unlock()
	if len(items) == 0 {
		return
	}
	// 同一部剧既有「剧卡」（Emby 的 Series 事件，季号未知）又有「季卡」时，
	// 把剧卡当成这一季的补充信息并进季卡，本身不再单独发 —— 否则一部剧
	// 会先收一张「异人之下（2023）」再收「异人之下 第一季」
    items=confirmedIngestNotifications(items)
    if len(items)==0{return}
	items = collapseSeriesCards(items)
	// 「已发送」路径台账在**冲刷一开始**就记（发不出去也一样记）：这批卡已经
	// 走完了全部回声检查，后面的重推（Emby 重启整批回扫，间隔远超 10 分钟窗口）
	// 该拦的就是它们。放在 loadMessageConfig 之前还有个实际原因——未配置通知
	// 渠道的分支会提前 return，放后面的话 webhook-live 环境下台账永远写不上
	sentLedger := make([]string, 0, len(items))
	for _, e := range items {
		sentLedger = append(sentLedger, e.Paths...)
	}
	markSentPaths(sentLedger)
	cfg, err := loadMessageConfig()
	if err != nil {
		if errors.Is(err, errNoMessageConfig) {
			// 从未配置任何通知渠道：主动选择，静默丢弃（与 NotifyMessage 同口径）。
			// 不能回灌重试——配置不会凭空出现，回灌 = 每 60 秒白刷一次错误日志
			// VICETK: Emby Webhook 已生效（token 已配置且 Emby 推过事件）时，
			// 媒体事件实际已由 webhook 通道送达——不刷「未配置」的误导消息
			if embyWebhookLive() {
				log.Printf("[通知] ○ %d 条媒体通知走 Emby Webhook 送达（消息渠道未配置，无需启用）", len(items))
				return
			}
			log.Printf("[通知] ○ 未配置消息渠道，%d 条媒体通知不再发送（到「消息配置」启用渠道后生效）", len(items))
			return
		}
		// 真正的读取/解析失败不能静默吞掉整批：回灌队列并 60 秒后重试（此前直接
		// return，整理 100 部片恰逢读取失败 = 100 条通知无声消失）。
		// 台账刚记过这批：回灌重试的仍是同一批卡，重试成功不会重复发、
		// 重试期间同片的新事件会被台账拦——这正是想要的行为
		log.Printf("[通知] ✗ 消息配置读取失败，%d 条通知延迟 60 秒重试: %v", len(items), err)
		mediaNotif.mu.Lock()
		mediaNotif.items = append(items, mediaNotif.items...)
		mediaNotif.firstAt = time.Now()
		mediaNotif.timer = time.AfterFunc(60*time.Second, FlushMediaNotif)
		mediaNotif.mu.Unlock()
		return
	}
	// 配置读取成功才算进入发送阶段。先登记再发，避免发送期间又到一条相同 webhook
	// 穿过窗口；各通知通道沿用既有的异步发送与失败日志。
	mediaNotif.mu.Lock()
	if mediaNotif.sent == nil {
		mediaNotif.sent = map[string]time.Time{}
	}
	now := time.Now()
	for _, e := range items {
		for _, key := range e.notificationEchoKeys() {
			mediaNotif.sent[key] = now
		}
		// 电影再记一条不含年份的键：之后迟到的那条 library.new 常缺 ProductionYear
		// （见 looseKey），只按 mergeKey 记的话它会再推一张卡
		if lk := e.looseKey(); lk != "" && e.Year != "" {
			mediaNotif.sent[lk] = now
		}
	}
	mediaNotif.mu.Unlock()
	for i := range items {
		items[i].finalizeOrg()
	}
	if len(items) == 1 {
		e := items[0]
		sendMediaNotifSingle(cfg, e)
		return
	}
	sendMediaNotifBatch(cfg, items)
}

func sendMediaNotifSingle(cfg *MessageConfig, e mediaNotifEntry) {
	// 标题就是片名：正文第一行已经带了类型图标，再加一个只是重复
	title := e.headline()
	body := e.body()
	// 企微 news 卡片（封面转存企微图床，失败退回原 URL）
	if cfg.Wecom.isEnabled() && cfg.Wecom.CorpID != "" && cfg.Wecom.Secret != "" {
		go func() {
			pic := wecomPickPic(cfg.Wecom, e)
			_ = sendWecomNews(cfg.Wecom, e.headline(), body, pic, e.Link)
		}()
	}
	// TG：有字节直接上传（内网 Emby 图 TG 服务器拉不到），否则 URL，再退文本
	// VICETK: 入库卡片按用户模板——首图 fanart（TMDB 第一张背景图），
	// caption 六行富格式（HTML 模式：粗体+彩色标题）
	if cfg.TG.isEnabled() && cfg.TG.Token != "" && cfg.TG.ChatID != "" {
		caption := tgIngestCaptionHTML(e)
		via := "text"
		switch {
		case e.BackdropURL != "":
			via = "fanart"
			go sendTelegramPhotoHTML(cfg.TG, caption, e.BackdropURL)
		case len(e.PosterData) > 0:
			via = "poster-bytes"
			go sendTelegramPhotoData(cfg.TG, caption, e.PosterData)
		case e.PosterURL != "":
			via = "poster-url"
			go sendTelegramPhotoHTML(cfg.TG, caption, e.PosterURL)
		default:
			go sendTelegramHTML(cfg.TG, caption)
		}
		log.Printf("[通知] ○ TG 卡片《%s》图源=%s", e.headline(), via)
	}
	// 飞书 / QQ OneBot / QQ 官方：文本推送（标题+详情）
	sendExtraChannels(cfg, notifyMsg{Kind: kindIngest, Title: title, Content: body, Image: e.PosterURL, Link: e.Link})
	log.Printf("[通知] 入库通知已发送: %s", e.headline())
}

func sendMediaNotifBatch(cfg *MessageConfig, items []mediaNotifEntry) {
	title := fmt.Sprintf("🎬 本轮入库 %d 部", len(items))
	lines := make([]string, 0, len(items))
	for i, e := range items {
		l := fmt.Sprintf("%d. %s", i+1, e.headline())
		if s := e.summary(); s != "" {
			l += " — " + s
		}
		lines = append(lines, truncateStr(l, 120))
	}
	// 企微：news 多卡片（每部一张封面，最多 8 张）
	if cfg.Wecom.isEnabled() && cfg.Wecom.CorpID != "" && cfg.Wecom.Secret != "" {
		go sendWecomNewsMulti(cfg.Wecom, title, items)
	}
	// TG：首图 + 汇总列表（caption 截到 3800：sendMessage/caption 上限 4096，
	// 超限 TG 直接 400 整条丢失，此前无截断）
	if cfg.TG.isEnabled() && cfg.TG.Token != "" && cfg.TG.ChatID != "" {
		// VICETK：逐部发六行模版卡片（fanart+剧情，与单条同款）——一部一张。
		// 串行 1.2s 间隔（TG 限流）；每部独立失败日志——一部卡死不拖垮整轮
		go func() {
			defer func() {
				if v := recover(); v != nil {
					log.Printf("[通知] ✗ TG 逐部通知循环异常退出: %v", v)
				}
			}()
			sent, failed := 0, 0
			for i, e := range items {
				if i > 0 {
					time.Sleep(1200 * time.Millisecond)
				}
				caption := tgIngestCaptionHTML(e)
				var err error
				var via string
				switch {
				case e.BackdropURL != "":
					via = "fanart"
					err = sendTelegramPhotoHTML(cfg.TG, caption, e.BackdropURL)
				case len(e.PosterData) > 0:
					via = "poster-bytes"
					err = sendTelegramPhotoData(cfg.TG, caption, e.PosterData)
				case e.PosterURL != "":
					via = "poster-url"
					err = sendTelegramPhotoHTML(cfg.TG, caption, e.PosterURL)
				default:
					via = "text"
					err = sendTelegramHTML(cfg.TG, caption)
				}
				log.Printf("[通知] ○ TG 卡片《%s》图源=%s", e.headline(), via)
				if err != nil {
					failed++
					log.Printf("[通知] ○ TG 卡片《%s》发送失败: %v", e.headline(), err)
				} else {
					sent++
				}
			}
			log.Printf("[通知] ○ TG 逐部通知完成：成功 %d / 失败 %d（共 %d 部）", sent, failed, len(items))
		}()
	}
	// 飞书 / QQ OneBot / QQ 官方：文本汇总
	sendExtraChannels(cfg, notifyMsg{Kind: kindIngest, Title: title, Content: strings.Join(lines, "\n"), Image: items[0].PosterURL})
	// 逐条列出卡片标题：聚合之后「几部、分别是哪几季」是排查时最需要的一行
	names := make([]string, 0, len(items))
	for _, e := range items {
		names = append(names, e.headline())
	}
	log.Printf("[通知] 聚合入库通知已发送: %d 部 —— %s", len(items), strings.Join(names, " / "))
}

// pickPicURL 选企微 news 卡片的封面图。PosterAlt 是 Emby 内网封面直链，
// 通常带 ?api_key=… 鉴权参数——picurl 会被企微/Telegram 的服务器抓取，
// 带密钥的 URL 等于把 Emby api_key 交给第三方（密钥泄露），必须剥掉
// 查询串再给（无密钥的内网地址对方拉不到图会自然回退纯文本，无害）
func pickPicURL(e mediaNotifEntry) string {
	if e.PosterURL != "" {
		return e.PosterURL
	}
	if e.PosterAlt != "" {
		if i := strings.Index(e.PosterAlt, "?"); i > 0 {
			return e.PosterAlt[:i]
		}
		return e.PosterAlt
	}
	return ""
}

// wecomUploadImg 图片转存企微图床（uploadimg 接口）：源站封面常有防盗链，
// 企微服务器直接拉 picurl 会失败；先传到企微图床拿公网 URL 再上卡片必然显示
func wecomUploadImg(cfg WecomConfig, data []byte) (string, error) {
	token, err := wecomAccessToken(cfg)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile("media", "cover.jpg")
	if err == nil {
		_, err = fw.Write(data)
	}
	if err2 := w.Close(); err == nil {
		err = err2
	}
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(fmt.Sprintf("%s/cgi-bin/media/uploadimg?access_token=%s",
		cfg.apiBase(), token), w.FormDataContentType(), &buf)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var r struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
		URL     string `json:"url"`
	}
	_ = json.Unmarshal(body, &r)
	if r.ErrCode != 0 || r.URL == "" {
		return "", fmt.Errorf("uploadimg 失败: %d %s", r.ErrCode, r.ErrMsg)
	}
	return r.URL, nil
}

// wecomPickPic 封面优先转存企微图床（有字节时），失败退回原 URL
func wecomPickPic(cfg WecomConfig, e mediaNotifEntry) string {
	if len(e.PosterData) > 0 {
		if u, err := wecomUploadImg(cfg, e.PosterData); err == nil {
			return u
		}
	}
	return pickPicURL(e)
}

// sendWecomNewsMulti 企微多卡片图文（每部一张封面，news 最多 8 条 article）
func sendWecomNewsMulti(cfg WecomConfig, title string, items []mediaNotifEntry) error {
	token, err := wecomAccessToken(cfg)
	if err != nil {
		return err
	}
	articles := []map[string]string{}
	for _, e := range items[:min(len(items), 8)] {
		link := e.Link
		if link == "" {
			link = wecomCardFallbackLink()
		}
		articles = append(articles, map[string]string{
			"title":       truncateStr(e.headline(), 90),
			"description": truncateStr(e.body(), 200),
			"picurl":      wecomPickPic(cfg, e),
			"url":         link,
		})
	}
	payload := map[string]interface{}{
		"touser":  "@all",
		"msgtype": "news",
		"agentid": cfg.AgentID,
		"news":    map[string]interface{}{"articles": articles},
	}
	payloadBytes, _ := json.Marshal(payload)
	client := &http.Client{Timeout: 10 * time.Second}
	sendURL := fmt.Sprintf("%s/cgi-bin/message/send?access_token=%s", cfg.apiBase(), token)
	req, _ := http.NewRequest("POST", sendURL, strings.NewReader(string(payloadBytes)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return sendWecom(cfg, title+"\n"+strings.Join(lineListOf(items), "\n"))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var r struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	_ = json.Unmarshal(body, &r)
	if r.ErrCode != 0 {
		log.Printf("企业微信多卡片发送失败: %d %s（退回纯文本）", r.ErrCode, r.ErrMsg)
		return sendWecom(cfg, title+"\n"+strings.Join(lineListOf(items), "\n"))
	}
	log.Printf("企业微信多卡片发送成功: %d 部", len(items))
	return nil
}

func lineListOf(items []mediaNotifEntry) []string {
	lines := make([]string, 0, len(items))
	for _, e := range items {
		lines = append(lines, e.headline())
	}
	return lines
}

// sendTelegramPhotoData 以文件上传方式发 TG 图片（内网图片字节直传，
// 解决 TG 服务器拉不到内网 URL 的问题）；失败退回纯文本
func sendTelegramPhotoData(cfg TGConfig, caption string, photo []byte) error {
	photo = scaleToTelegramCard(photo)
	if len(photo) == 0 {
		return sendTelegramHTML(cfg, caption)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	if proxyURL := getProxyURL(); proxyURL != "" {
		if pu, err := parseProxyURL(proxyURL); err == nil {
			client.Transport = &http.Transport{Proxy: pu}
		}
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("chat_id", cfg.ChatID)
	_ = w.WriteField("caption", truncateStr(caption, 1000))
	_ = w.WriteField("parse_mode", "HTML") // VICETK: 入库 caption 是 HTML 富格式
	fw, err := w.CreateFormFile("photo", "poster.jpg")
	if err == nil {
		_, err = fw.Write(photo)
	}
	w.Close()
	if err != nil {
		return sendTelegramHTML(cfg, caption)
	}
	resp, err := client.Post(fmt.Sprintf("https://api.telegram.org/bot%s/sendPhoto", cfg.Token), w.FormDataContentType(), &buf)
	if err != nil {
		log.Printf("Telegram 图片上传失败（退回文本）: %v", err)
		return sendTelegramHTML(cfg, caption)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("Telegram 图片上传失败: HTTP %d %s（退回文本）", resp.StatusCode, truncateStr(string(body), 120))
		return sendTelegramHTML(cfg, caption)
	}
	log.Printf("Telegram 图片上传成功")
	return nil
}

// fetchHTTPBytes 下载图片字节（用于把 Emby 内网封面直传 TG）
func fetchHTTPBytes(url string, timeout time.Duration) ([]byte, error) {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20)) // 封面最多 8MB
	if err != nil {
		return nil, err
	}
	return data, nil
}

// tgIngestCaptionHTML VICETK 入库卡片 caption（TG HTML 模式，ETK 排版）：
//
//	🎬 <b>片名(年份)</b> ✨ 入库成功
//	🎞️ <b>集数</b>: <code>S01E01-E03</code>（剧集才有）
//	⏰ <b>时间</b>: <code>2026/12/05 16:57:45</code>
//	📝 <b>剧情</b>: 200 字截断
//
// 排版与 emoji 对齐 ETK handler/telegram.py 的 send_media_notification（2026-12-05 参照落地）。
// 格式用 HTML 模式（<b> 粗体 / <code> 等宽）而非 MarkdownV2——HTML 转义只 &lt;&gt;&amp; 三字符，
// 对外部元数据（片名/剧情里的标点）远比 MarkdownV2 的 18 字符转义稳。
func tgIngestCaptionHTML(e mediaNotifEntry) string {
	e.fillMediaTypes()
	head := e.headline()
	icon := "🎬"
	if e.Kind == "剧集" {
		icon = "📺"
	}
	var b strings.Builder
	// 第 1 行：图标 + 粗体标题 + 粗体入库成功（用户要求：入库成功也粗体）
	b.WriteString(icon + " <b>" + tgEscape(head) + " ✨ 入库成功</b>\n")
	if e.Kind == "剧集" {
		b.WriteString("🏷 <b>类型</b>: " + tgEscape(seriesTypeLine(e.Countries, e.Genres)) + "\n")
	}
	// 集数行：本批次实际季集范围。
	if e.Kind == "剧集" {
		if s := e.seasonRange(); s != "" {
			b.WriteString("🎞️ <b>集数</b>: <code>" + tgEscape(s) + "</code>\n")
		}
	}
	// 时间行（ETK：⏰ *时间*）
	b.WriteString("⏰ <b>时间</b>: <code>" + time.Now().Format("2006/01/02 15:04:05") + "</code>\n")
	// 主演行（用户 2026-12-05 要求：片名/入库状态/时间/主演/类型/剧情 六段）
	if s := e.actorLine(); s != "" && e.Kind != "剧集" {
		b.WriteString("🌟 <b>主演</b>: " + tgEscape(s) + "\n")
	}
	// 类型行
	if s := e.genreLine(); (s != "" || len(e.Countries) > 0) && e.Kind != "剧集" {
		parts := append([]string(nil), e.Countries...)
		if e.Kind != "" {
			parts = append(parts, e.Kind)
		}
		if s != "" {
			parts = append(parts, s)
		}
		b.WriteString("🏷 <b>类型</b>: " + tgEscape(strings.Join(parts, "，")) + "\n")
	}
	// 剧情行（ETK：📝 *剧情*，200 字）。与上面几行之间空一行（用户 2026-12-05 要求）：
	// 剧情是一段长文本，紧贴「类型」会读成一整块
	ov := e.Overview
	if ov == "" && e.orgMedia != nil {
		ov = e.orgMedia.Overview
	}
	if ov != "" && (e.Kind != "剧集" || e.WholeSeries || (e.Season == 0 && len(e.Seasons) == 0)) {
		r := []rune(ov)
		if len(r) > 200 {
			r = r[:200]
		}
		b.WriteString("\n📝 <b>剧情</b>: " + tgEscape(string(r)))
	}
	return truncateStr(b.String(), 1000)
}

// actorLine 「主演」行：取前 3 位，斜杠分隔（ETK 卡片里主演位就是这个密度）
func (e mediaNotifEntry) actorLine() string {
	names := e.Actors
	if len(names) == 0 && e.orgMedia != nil {
		names = e.orgMedia.Cast
	}
	out := make([]string, 0, 3)
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || containsStr(out, n) {
			continue
		}
		out = append(out, n)
		if len(out) == 3 {
			break
		}
	}
	return strings.Join(out, " / ")
}

// genreLine 「类型」行：Emby Genres（刮削后中文）；整理侧没有类型时退回二级分类
func (e mediaNotifEntry) genreLine() string {
	if len(e.Genres) > 0 {
		return strings.Join(e.Genres, " / ")
	}
	if e.Category != "" && e.Category != e.Kind {
		return e.Category
	}
	return ""
}

// seasonRange 季集显示：S01E01-E60 / S01E01-E03,E07 / S01-S05（TG 卡片集数行）。
//
// 优先用 Emby 事件累积出来的集号（Eps）：一整季 40 条 library.new 并进一张卡后，
// 这里给出的是这一季真正的集范围，而不是某一集的集号
func (e mediaNotifEntry) seasonRange() string {
	if len(e.Seasons) > 0 {
		return e.Seasons.label()
	}
	if e.Season > 0 && len(e.Eps) > 0 {
		return fmt.Sprintf("S%02d%s", e.Season, epSpanLabel(e.Eps))
	}
	// 整理侧：从文件名解析季号集合（与 episodeRangeWithMissing 同款解析）
	if len(e.orgVideos) > 0 && e.orgMedia != nil && e.orgMedia.MediaType == "tv" {
		seasons := map[int]bool{}
		for _, vf := range e.orgVideos {
			p := parseVideoInDir(vf, nil, nil)
			s := p.Season
			if s == 0 {
				s = 1
			}
			if e.orgMedia.SeasonNum > 0 {
				s = e.orgMedia.SeasonNum
			}
			seasons[s] = true
		}
		if len(seasons) > 1 {
			mn, mx := 1<<30, -1
			for s := range seasons {
				if s < mn {
					mn = s
				}
				if s > mx {
					mx = s
				}
			}
			return fmt.Sprintf("S%02d-S%02d", mn, mx)
		}
	}
	// 单季：季号来自 orgMedia.SeasonNum（缺省 1）
	n := 1
	if e.orgMedia != nil && e.orgMedia.SeasonNum > 0 {
		n = e.orgMedia.SeasonNum
	}
	// 集范围（剥离（全）/（缺 …）尾巴）
	ep := e.Episodes
	if i := strings.Index(ep, "（"); i > 0 {
		ep = ep[:i]
	}
	if ep == "" {
		return fmt.Sprintf("S%02d", n)
	}
	// ETK 形态：S01E01-E12（季号与集范围连写，无空格）
	return fmt.Sprintf("S%02d%s", n, ep)
}

// tgEscape TG HTML 转义
func tgEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

// sendTelegramHTML TG 卡片纯文本模式：caption 已是 HTML 片段（内部已 tgEscape），
// 不能再套一层转义（sendTelegram 会整体转义，标签会被打成字面量）
func sendTelegramHTML(cfg TGConfig, caption string) error {
	client := &http.Client{Timeout: 20 * time.Second}
	if proxyURL := getProxyURL(); proxyURL != "" {
		if pu, err := parseProxyURL(proxyURL); err == nil {
			client.Transport = &http.Transport{Proxy: pu}
		}
	}
	form := url.Values{
		"chat_id":                  {cfg.ChatID},
		"text":                     {truncateStr(caption, 3900)},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}
	resp, err := client.PostForm(fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", cfg.Token), form)
	if err != nil {
		log.Printf("Telegram 发送卡片失败: %v", err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("Telegram 发送卡片失败: HTTP %d: %s", resp.StatusCode, truncateStr(string(body), 200))
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// sendTelegramPhotoHTML TG 入库卡片发送：拉图→缩放 431x242（用户模版规格）→
// 字节直传；拉取/缩放失败退 URL 直发（TG 服务器自己拉）；再退文本
func sendTelegramPhotoHTML(cfg TGConfig, caption, photoURL string) error {
	// TMDB 图片复用现有代理与镜像回退；普通下载只认环境代理，会绕过系统配置。
	fetchPhoto := func() ([]byte, error) {
		if u, err := url.Parse(photoURL); err == nil {
			if i := strings.LastIndex(u.Path, "/t/p/"); i >= 0 {
				parts := strings.SplitN(u.Path[i+5:], "/", 2)
				if len(parts) == 2 && tmdbImageSizes[parts[0]] && validTMDBPath("/"+parts[1]) {
					return fetchTMDBImage(parts[0], "/"+parts[1])
				}
			}
		}
		return fetchHTTPBytes(photoURL, 12*time.Second)
	}
	if data, err := fetchPhoto(); err == nil && len(data) > 0 {
		// 字节发送入口统一处理缩放，避免两次 JPEG 编码。
		return sendTelegramPhotoData(cfg, caption, data)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	if proxyURL := getProxyURL(); proxyURL != "" {
		if pu, err := parseProxyURL(proxyURL); err == nil {
			client.Transport = &http.Transport{Proxy: pu}
		}
	}
	form := url.Values{
		"chat_id":    {cfg.ChatID},
		"photo":      {photoURL},
		"caption":    {truncateStr(caption, 1000)},
		"parse_mode": {"HTML"},
	}
	resp, err := client.PostForm(fmt.Sprintf("https://api.telegram.org/bot%s/sendPhoto", cfg.Token), form)
	if err != nil {
		return sendTelegramHTML(cfg, caption)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return sendTelegramHTML(cfg, caption)
	}
	return nil
}

// scaleToTelegramCard 入库卡片首图：431x242（VICETK 用户模版规格）。
// 原图等比完整缩放（contain），居中留黑边，不裁切；JPEG 输出
func scaleToTelegramCard(data []byte) []byte {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	const w, h = 431, 242
	bounds := src.Bounds()
	sw, sh := bounds.Dx(), bounds.Dy()
	if sw <= 0 || sh <= 0 {
		return nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	scale := float64(w) / float64(sw)
	if hs := float64(h) / float64(sh); hs < scale {
		scale = hs
	}
	fitW := max(1, min(w, int(float64(sw)*scale+0.5)))
	fitH := max(1, min(h, int(float64(sh)*scale+0.5)))
	x0 := (w - fitW) / 2
	y0 := (h - fitH) / 2
	xdraw.CatmullRom.Scale(dst, image.Rect(x0, y0, x0+fitW, y0+fitH), src, bounds, xdraw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 88}); err != nil {
		return nil
	}
	return out.Bytes()
}
