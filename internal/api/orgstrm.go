package api

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
	"gorm.io/gorm"
)

// ==================== 整理落盘（一条龙） ====================
//
// 整理在 115 上搬完文件时，targetDir / fid / pickcode / 重命名后的新名全都在手里。
// 此前这些信息被丢弃，STRM 交给增量同步从生活事件里反推——绕一圈要付 3 秒沉淀、
// 风控敏感的事件轮询、逐层爬目录链算路径、事件不带 pickcode 时整目录重遍历的代价，
// 大批量入库还可能被事件窗口冲掉导致 STRM 静默缺失。
//
// 现在整理自己落盘：识别 → 改名 → 移动 → 写 STRM / 下附属 → 刮削 → 刷 Emby 是一条单向链。
// 增量同步收缩回它本来的职责：只管 115 端的外部变更（手机上传、离线下载、网页端删改）。
//
// 刮削与 Emby 刷新不在每个条目里做，而是整轮跑完统一 flush——一部 52 集的剧
// 只刮一次、只刷一次（MoviePilot 的 scrape_batch 同款思路）。

// scrapeJob 一个待刮削的片目（标题目录粒度）
type scrapeJob struct {
	Key    string // 标题目录相对路径：库名/电影|剧集/分类/标题目录
	Kind   string // movie / tv
	Title  string
	Year   string
	TmdbID int
}

// orgSink 整理产出的落盘出口：整理引擎是一组自由函数（没有 *Handler），
// 落盘所需的配置与本轮累积的刮削/刷新目标都挂在这里逐层传下去
type orgSink struct {
	h         *Handler
	localRoot string // 本地媒体库根（full 配置的 local_path）
	domain    string
	format    string
	keepExt   bool
	skipExist bool
	batchID   string

	scrapeOn  bool
	scrapeCfg scrapeCfg

	// libCid/libName 懒解析：取库名要打一次 115 接口，而绝大多数轮次
	// 待整理目录是空的、根本走不到落盘。别为空转付这次调用
	libCid      string
	libName     string
	libResolved bool
	// cur 当前条目落进的媒体库（分类规则的 library，libroots.go）；空 = 主库（libCid）。
	// 整理逐条串行，每个条目识别前 useLib("") 复位、分类后 useLib(目标库)。
	// 附加库的名字按需解析，同样一轮只解析一次
	cur      string
	curNames map[string]string
	// bySource 当前条目的库是按来源（绑定了库的转存子目录）定的，记进整理记录的 LibBySource
	bySource bool
	// libID / acct 这一轮整理的媒体库（V2 一个库一套，orgconfigv2.go）：记进整理记录；
	// acct 也决定写出的 STRM 直链带不带账号段、台账行记在哪个账号（applySyncResults）
	libID uint
	acct  uint
	// heldSkips 本轮因为等确认跳过的顶层条目（dropHeld 记），整理结果里要说出来
	heldSkips []heldSkip

	mu          sync.Mutex
	jobs        map[string]scrapeJob // key 去重：一部剧的多个条目只刮一次
	refreshDirs []string             // 本轮动过的库内目录（含库名前缀）
	landed      []string             // 本轮真正写出的 .strm 本地绝对路径（抽样，回查用）
	// refreshHandedOff 本轮的 Emby 刷新已经交给整理后刮削任务（flushScrape），flushRefresh 不再刷
	refreshHandedOff bool
	records          []*model.OrganizeRecord
	// recog 当前条目的识别信息，写记录时顺手带上（识别记忆的键、AI 判定的标注）。
	// 整理是逐条串行的：每个条目开始识别时重设
	recog recogMeta

	// reuse 下一条记录写回这条待确认记录（人工确认 / 开关关掉后自动接手），
	// 而不是另起一行：记录页里同一个条目从「待确认」变成结果，不会一分为二
	reuse *awaitingRef
}

// embyVerifySample 一轮整理最多拿几个落盘文件去回查 Emby。
// 回查是 3 个时间点各查一遍，一部 40 集的剧全查就是 120 次请求；
// 抽查几个足够回答「这一轮到底进没进库」
const embyVerifySample = 3

// newOrgSink 构建落盘出口。libCid 是媒体库根 cid（落盘时才拿它去解析库名）
func (h *Handler) newOrgSink(libCid string) *orgSink {
	domain, format, keepExt, skipExist := h.getStrmConfig()
	sc := loadScrapeCfg()
	return &orgSink{
		h: h, localRoot: localMediaRoot(), libCid: libCid,
		domain: domain, format: format, keepExt: keepExt, skipExist: skipExist,
		batchID: time.Now().Format("20060102150405"),
		// 刮不刮按库（libopts.go）：flushScrape 只把「自动刮新片」的库里的片目入队，
		// 一个都不剩时 Emby 刷新由 flushRefresh 当场做，入库确认与自动探测照常
		scrapeOn:  sc.WriteNFO || sc.WriteImages,
		scrapeCfg: sc,
		jobs:      map[string]scrapeJob{},
	}
}

// newOrgSinkFor 一个库的落盘出口（V2，orgconfigv2.go）：库名就是它的本地目录，不再问 115
func (h *Handler) newOrgSinkFor(cfg *OrgConfig) *orgSink {
	s := h.newOrgSink(cfg.Library)
	if cfg.LibID != 0 {
		s.libName, s.libResolved = cfg.LibLocal, cfg.LibLocal!=""
		s.libID, s.acct = cfg.LibID, cfg.Account
	}
	return s
}

// useLib 切到某个媒体库（空或主库 cid = 主库）。之后的 libRel / 落盘 / 记录都按它
func (s *orgSink) useLib(cid string) {
	if cid == s.libCid {
		cid = ""
	}
	s.cur = cid
	// VICETK: 共享待整理的跨库分流 —— 切库时同步切 libID/acct，整理记录才不会
	// 错记成首个库（vicetkshared.go）。按 cid 反查媒体库表；查不到保持原值。
	if cid != "" {
		for _, l := range loadLibraries() {
			if l.Cid == cid {
				s.libID, s.acct, s.libName, s.libResolved = l.ID, l.Account, l.Local, true
				break
			}
		}
	}
}

// curLib 当前条目的媒体库 cid（主库时是 libCid）
func (s *orgSink) curLib() string {
	if s.cur != "" {
		return s.cur
	}
	return s.libCid
}

// libNameOf 某个媒体库的根目录名（本地第一层）。主库走 resolveLibName（老逻辑与测试都依赖它）
func (s *orgSink) libNameOf(cid string) string {
	if cid == "" || cid == s.libCid {
		return s.resolveLibName()
	}
	if n, ok := s.curNames[cid]; ok {
		return n
	}
	name := libLocalName(cid)
	if name == "" {
		// 媒体库表里的库：本地目录（可以多级）就是它的「库名」（libstore.go）
		for _, l := range loadLibraries() {
			if l.Account == s.acct && l.Cid == cid {
				name = normLibLocal(l.Local)
			}
		}
	}
	if name == "" && s.h != nil {
		if cookie, err := s.h.get115Cookie(); err == nil && cookie != "" {
			name = libDirName(cookie, cid)
		}
	}
	if s.curNames == nil {
		s.curNames = map[string]string{}
	}
	s.curNames[cid] = name
	return name
}

// resolveLibName 取主媒体库根目录名（STRM 路径第一层）。
// 必须与全量/增量同步算出来的一致，否则同一部片会在本地落到两棵目录树下，
// 所以取法与 executeFullSync 完全相同。只解析一次，且只在真要落盘时才解析
func (s *orgSink) resolveLibName() string {
	if s.libResolved {
		return s.libName
	}
	s.libResolved = true
	if s.h == nil || s.libCid == "" {
		return s.libName
	}
	if n := libLocalName(s.libCid); n != "" {
		s.libName = n
		return s.libName
	}
	if cookie, err := s.h.get115Cookie(); err == nil && cookie != "" {
		s.libName = libDirName(cookie, s.libCid)
	}
	return s.libName
}

// libRel 把库内相对路径拼上当前媒体库的库名（STRM 台账里的 RelPath 都带库名前缀）
func (s *orgSink) libRel(rel string) string {
	return path.Join(s.libNameOf(s.cur), strings.Trim(rel, "/"))
}

// libRelIn 同 libRel，但指定媒体库（重新整理要同时拼旧库与新库的路径）
func (s *orgSink) libRelIn(cid, rel string) string {
	return path.Join(s.libNameOf(cid), strings.Trim(rel, "/"))
}

// commit 把本条目移动完成后的文件落到本地：视频写 .strm，附属文件（字幕/NFO/封面）下载。
//
//	rootRel  标题目录的库内相对路径（电影/剧集 → 分类 → 标题目录），刮削与 Emby 刷新的单位
//	mediaRel 视频与附属文件的实际落点（电影同 rootRel，剧集为 rootRel/Season XX）
//	videos / assets 的 Name 必须是**重命名之后的最终文件名**
//
// 附属文件一律落在 mediaRel，与网盘上的位置一致：剧一级的 NFO / 封面由调用方另外以
// mediaRel = rootRel 提交一次。此前这里按文件类型把所有 NFO 都放标题目录，
// 集 NFO 在网盘上跟着视频进了季目录，本地却落在标题目录，两边对不上
func (s *orgSink) commit(ops *pan115Ops, media *TmdbMedia, rootRel, mediaRel string, videos, assets []remoteFile) (strmCreated, downloaded int) {
 if !orgStepEnabled("strm"){
  key:=s.libRel(rootRel)
  s.mu.Lock()
  if s.jobs==nil{s.jobs=map[string]scrapeJob{}}
  if media!=nil&&media.TmdbID>0{s.jobs[key]=scrapeJob{Key:key,Kind:media.MediaType,Title:media.Title,Year:media.Year,TmdbID:media.TmdbID}}
  s.refreshDirs=append(s.refreshDirs,key)
  s.mu.Unlock()
  log.Printf("[整理] ○ 跳过本站 STRM 写入；后续刮削与刷新使用最终目录中的外部 STRM")
  return 0,0
 }
	if len(videos) == 0 && len(assets) == 0 {
		return 0, 0
	}
	vs := make([]remoteFile, 0, len(videos))
	var handover []string // 整理落不了盘、要交回增量同步兜底的 fid
	for _, f := range videos {
		if f.PickCode == "" {
			// 没有 pickcode 写不出直链。必须同时撤销事件抑制，否则这个文件
			// 两头落空：整理没写 STRM，增量又把它的事件跳过了
			log.Printf("[整理] ○ %s 缺 pickcode，STRM 交由增量同步补齐", f.Name)
			handover = append(handover, f.Fid)
			continue
		}
		f.Path = s.libRel(mediaRel)
		f.Acct = s.acct
		vs = append(vs, f)
	}
	as := make([]remoteFile, 0, len(assets))
	for _, f := range assets {
		if f.PickCode == "" {
			handover = append(handover, f.Fid)
			continue
		}
		f.Path = s.libRel(mediaRel)
		f.Acct = s.acct
		as = append(as, f)
	}

	// 落盘逻辑整套复用全量同步的 applySyncResults：视频写 strm + 批量 upsert 台账，
	// 附属文件 5 并发下载。整理这边不该再有第二份实现
	// 落盘明细只在单文件条目（电影/散文件）时点名：剧集动辄几十集，
	// 逐条打就是几十行，而调用方的汇总行已经给了目录与各类数量
	if len(vs)+len(as) == 1 {
		for _, f := range append(append([]remoteFile{}, vs...), as...) {
			vlog("[整理]     · 落盘 → %s", filepath.Join(s.localRoot, filepath.FromSlash(f.Path), f.Name))
		}
	}
	st := applySyncResults(model.DB, ops, vs, as, s.localRoot, s.domain, s.format, s.keepExt, s.skipExist, rootRel, tombstoneSet{})
	sc, dl := st.StrmCreated+st.StrmExisting, st.AssetsDownloaded
	if st.AssetsFailed > 0 {
		log.Printf("[整理] ○ %s：%d 个附属文件下载失败（增量同步下轮会重试）", rootRel, st.AssetsFailed)
	}
	// 写 STRM 失败的视频同样要交回增量：applySyncResults 内部失败只打日志，
	// 台账里不会有它的行，这里按 StrmFailed 反查是哪几个
	if st.StrmFailed > 0 {
		for _, f := range vs {
			var n int64
			model.DB.Model(&model.SyncedFile{}).Where("file_id = ?", f.Fid).Count(&n)
			if n == 0 {
				handover = append(handover, f.Fid)
			}
		}
	}
	unmarkSuppressed(handover...)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshDirs = append(s.refreshDirs, s.libRel(rootRel))
	// 回查样本取视频本体的 .strm（命名与 writeStrm 一致）：Emby 里剧集的
	// Episode 条目路径就是这个文件，查它才能确认这一集真的入库了
	for _, f := range vs {
		if len(s.landed) >= embyVerifySample {
			break
		}
		s.landed = append(s.landed, filepath.Join(s.localRoot, filepath.FromSlash(f.Path), strmNameOf(f.Name)))
	}
	if media != nil && media.TmdbID > 0 {
		key := s.libRel(rootRel)
		if _, ok := s.jobs[key]; !ok {
			s.jobs[key] = scrapeJob{Key: key, Kind: media.MediaType, Title: media.Title, Year: media.Year, TmdbID: media.TmdbID}
		}
	}
	return sc, dl
}

// flushScrape 本轮整理结束后统一刮削：只刮本轮真的动过的片目。
// 此前是「增量同步动过媒体库 → 扫全台账刮一遍」，新增一部片也要全库过一遍；
// 再之后是在这里当场刮，整理任务要等刮完才放 taskMu。现在只入刮削队列就返回（localscrape.go）
// autoScrapeJobsLocked 本轮要自动刮的片目：只留「自动刮新片」的库里的（调用方持 s.mu）
func (s *orgSink) autoScrapeJobsLocked() []scrapeJob {
	if len(s.jobs) == 0 {
		return nil
	}
	policy := loadLibScrapePolicy()
	jobs := make([]scrapeJob, 0, len(s.jobs))
	for _, j := range s.jobs {
		if policy.autoScrapes(j.Key) {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// willScrape 这一轮会不会交出刮削任务（重新整理据此决定要不要登记探测）
func (s *orgSink) willScrape() bool {
	if !s.scrapeOn {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.autoScrapeJobsLocked()) > 0
}

func (s *orgSink) flushScrape() {
 if !orgStepEnabled("scrape"){return}
	s.mu.Lock()
	jobs := s.autoScrapeJobsLocked()
	s.mu.Unlock()
	if len(jobs) == 0 || !s.scrapeOn || s.h == nil {
		return
	}
	// VICETK：触发时机下拉——选了「生成Strm后」就不在自动整理后触发
	if s.scrapeCfg.ScrapeWhen == "strm" {
		return
	}
	if s.scrapeCfg.LocalRoot == "" {
		log.Printf("[影视刮削] ○ 未配置本地媒体库根目录，跳过整理后刮削")
		return
	}
	if _, err := loadTmdbClient(); err != nil {
		log.Printf("[影视刮削] ○ TMDB 未配置，跳过整理后刮削: %v", err)
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].Key < jobs[j].Key })
	// Emby 刷新尽量交给刮削：刮完只刷一次，Emby 第一次扫到这部片时 NFO 已经在了
	refresh, landed := s.refreshTarget()
	if !orgStepEnabled("emby"){refresh=nil;landed=nil}
	if enqueueAutoScrape(s.h.DB, jobs, s.scrapeCfg, refresh, landed) {
		s.mu.Lock()
		s.refreshHandedOff = true
		s.mu.Unlock()
	}
}

// refreshTarget 本轮要刷的 Emby 目标：受影响的最浅目录（传库根等于全刷）与回查样本。
// 按媒体库各取一个：几个 115 媒体库常常对应 Emby 里不同的库，只刷最浅的那个会漏掉别的库
func (s *orgSink) refreshTarget() (dirs []string, landed []string) {
	s.mu.Lock()
	all := append([]string(nil), s.refreshDirs...)
	landed = append([]string(nil), s.landed...)
	s.mu.Unlock()
	shallowest := map[string]string{}
	var order []string
	for _, d := range all {
		lib, _ := splitLibRel(d)
		cur, ok := shallowest[lib]
		if !ok {
			order = append(order, lib)
		}
		if !ok || len(d) < len(cur) {
			shallowest[lib] = d
		}
	}
	for _, lib := range order {
		dirs = append(dirs, filepath.Join(s.localRoot, filepath.FromSlash(shallowest[lib])))
	}
	return dirs, landed
}

// flushRefresh 通知 Emby 刷新。必须排在 flushScrape 之后：刷新交给了刮削任务的话这里不再刷
func (s *orgSink) flushRefresh() {
 if !orgStepEnabled("emby"){return}
	s.mu.Lock()
	handedOff := s.refreshHandedOff
	s.mu.Unlock()
	if handedOff {
		return
	}
	dirs, landed := s.refreshTarget()
	for _, dir := range dirs {
		s.h.notifyEmbyRefresh(dir, landed...)
	}
}

// dropLocalByFids 按 fid 删除本地已落盘的 strm / 附属文件及台账行，
// 返回实际删掉的相对路径（调用方打日志用——只报个数出了问题查不了）。
// 洗版让位与「重新整理」回滚旧产出时用：留着就是指向已删文件的死 strm
func dropLocalByFids(localRoot string, fids []string) []string {
	removed, _ := dropLocalByFidsExcept(localRoot, fids, nil)
	return removed
}

// dropLocalByFidsExcept 同上，但 keepPaths[fid] 与台账里的相对路径一致时保留不删。
// 「重新整理到同一个 TMDB 条目」这种原地刷新场景下，文件落点根本没变，
// 删了再原样写回纯属多余，附属文件还要重新下载一遍
func dropLocalByFidsExcept(localRoot string, fids []string, keepPaths map[string]string) (removed []string, kept int) {
	removed, kept = dropLocalByFidsQuiet(localRoot, fids, keepPaths)
	// 旧产出删掉了就得告诉 Emby：本地文件没了条目不会自己消失，
	// 留着的话用户点进去就是播放 404（洗版让位、重新整理都会走到这里）
	if len(removed) > 0 {
		go notifyEmbyDeleted(absUnder(localRoot, removed)...)
	}
	return removed, kept
}

// dropLocalByFidsQuiet 同 dropLocalByFidsExcept，但不通知 Emby —— 重新整理要先把整个旧标题目录
// 收拾干净，再按目录通知一次（逐集通知一部 1665 集的番剧就是 1665 次 Emby 查询、1665 行日志）。
//
// 删 STRM 时顺带删它的刮削产物（集 NFO、集剧照）：那些是刮削写的，不在台账里，
// 此前只删 STRM，旧季目录里留着一排 NFO / 剧照，目录永远删不掉，
// Emby 那边也因为「所在目录还有其他文件」不敢删条目（2026-10-04 现场，蜡笔小新重新整理）
func dropLocalByFidsQuiet(localRoot string, fids []string, keepPaths map[string]string) (removed []string, kept int) {
	for _, fid := range fids {
		if fid == "" {
			continue
		}
		var sf model.SyncedFile
		if model.DB.Where("file_id = ?", fid).First(&sf).Error != nil {
			continue
		}
		if want, ok := keepPaths[fid]; ok && want == sf.RelPath {
			kept++ // 台账行也留着，commit 会 upsert 覆盖。逐条打没意义，调用方汇总
			continue
		}
		if sf.RelPath != "" {
			full := filepath.Join(localRoot, filepath.FromSlash(sf.RelPath))
			if err := os.Remove(full); err == nil || os.IsNotExist(err) {
				removed = append(removed, sf.RelPath)
				if strings.HasSuffix(strings.ToLower(sf.RelPath), ".strm") {
					removeStrmCompanions(localRoot, sf.RelPath)
				}
				removeEmptyParents(filepath.Dir(full), localRoot)
			} else {
				log.Printf("[整理] ✗ 清理旧文件失败 %s: %v", sf.RelPath, err)
			}
		}
		model.DB.Delete(&model.SyncedFile{}, sf.ID)
	}
	return removed, kept
}

// strmCompanionSuffixes 一个视频的刮削产物相对视频基名的后缀（scrape.go 写的那几种 + Emby 多版本存图）。
// 只认精确后缀，不按前缀匹配：「片名」的前缀能匹配上「片名.2020.nfo」，那是另一个视频的
var strmCompanionSuffixes = []string{
	".nfo", "-thumb.jpg", "-thumb.png", "-thumb.webp",
	"-poster.jpg", "-poster.png", "-fanart.jpg", "-landscape.jpg", "-clearlogo.png",
}

// removeStrmCompanions 删一个已删 STRM 的刮削产物。台账里有的（网盘镜像）不碰：那是另一个 fid 的文件
func removeStrmCompanions(localRoot, strmRel string) {
	base := strings.TrimSuffix(strmRel, path.Ext(strmRel))
	for _, suf := range strmCompanionSuffixes {
		rel := base + suf
		full := filepath.Join(localRoot, filepath.FromSlash(rel))
		if _, err := os.Stat(full); err != nil {
			continue
		}
		var n int64
		if model.DB != nil {
			model.DB.Model(&model.SyncedFile{}).Where("rel_path = ?", rel).Count(&n)
		}
		if n > 0 {
			continue
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			log.Printf("[STRM] ✗ 清理刮削产物失败 %s: %v", rel, err)
		}
	}
}

// staleMetaExts 旧标题目录里允许直接删的文件：全是刮削 / Emby 生成的元数据与图片
var staleMetaExts = map[string]bool{
	".nfo": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
	".gif": true, ".bmp": true, ".tbn": true, ".bif": true,
}

// purgeStaleTitleDir 重新整理换了标题目录之后，收掉本地的旧标题目录（libRel 是库内相对路径，
// 含媒体库名）。STRM 已由 dropLocalByFidsQuiet 删掉，剩下的是刮削写的 tvshow.nfo / poster /
// season.nfo / 季海报这些不在台账里的东西 —— 留着的话旧目录永远是个只有元数据的空壳，
// Emby 里旧剧集条目也会一直挂着。
//
// 守卫（任一不满足就整个不动，返回 ""）：
//   - 必须严格在本地根之下，且库内至少两级（分类/标题），分类目录本身绝不碰；
//   - 子树里不能还有 .strm（同一部剧分批入库、别的记录的集数还在这儿）；
//   - 台账里不能还有这棵子树下的行（网盘镜像过来的文件归同步管）；
//   - 只删 staleMetaExts 里的扩展名，别的文件一个都不删，有剩就保留目录。
//
// 整个目录都收干净了返回它的绝对路径（调用方拿它按目录通知 Emby），否则返回 ""
func purgeStaleTitleDir(localRoot, libRel string) (string, int) {
	libRel = strings.Trim(path.Clean("/"+libRel), "/")
	if libRel == "" || len(strings.Split(libRel, "/")) < 2 {
		return "", 0
	}
	root := filepath.Clean(localRoot)
	full := filepath.Join(root, filepath.FromSlash(libRel))
	if !strings.HasPrefix(full, root+string(filepath.Separator)) {
		return "", 0
	}
	if st, err := os.Stat(full); err != nil || !st.IsDir() {
		return "", 0
	}
	var files, dirs []string
	hasStrm := false
	if err := filepath.WalkDir(full, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if strings.EqualFold(filepath.Ext(p), ".strm") {
			hasStrm = true
			return filepath.SkipAll
		}
		files = append(files, p)
		return nil
	}); err != nil || hasStrm {
		return "", 0
	}
	if model.DB != nil {
		esc := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(libRel)
		var n int64
		model.DB.Model(&model.SyncedFile{}).Where(`rel_path LIKE ? ESCAPE '\'`, esc+"/%").Count(&n)
		if n > 0 {
			return "", 0
		}
	}
	removed := 0
	for _, f := range files {
		if !staleMetaExts[strings.ToLower(filepath.Ext(f))] {
			continue
		}
		if err := os.Remove(f); err == nil {
			removed++
		}
	}
	// 自下而上收空目录（WalkDir 是先序，倒过来就是子目录在前）
	for i := len(dirs) - 1; i >= 0; i-- {
		if entries, err := os.ReadDir(dirs[i]); err == nil && len(entries) == 0 {
			os.Remove(dirs[i])
		}
	}
	if _, err := os.Stat(full); err == nil {
		return "", removed
	}
	return full, removed
}

// removeEmptyParents 自下而上删空目录，到 root 为止（不删 root 自身）。
// 重新整理把文件挪走之后，旧的标题目录/季目录会空在那里被 Emby 当成空剧集
func removeEmptyParents(dir, root string) {
	root = filepath.Clean(root)
	for {
		dir = filepath.Clean(dir)
		if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(dir) != nil {
			return
		}
		rel, rerr := filepath.Rel(root, dir)
		if rerr != nil {
			rel = dir
		}
		log.Printf("[整理] ○ 已删除本地空目录: %s", filepath.ToSlash(rel))
		dir = filepath.Dir(dir)
	}
}

// orgRecordFile 整理记录里登记的单个文件。fid 在 115 上移动/改名后不变，
// 所以 fid + 最终文件名就是「重新整理」原地捞回所需的全部信息；
// 原名另存一份，重整理算模板变量时要用
type orgRecordFile struct {
	Fid  string `json:"fid"`
	Name string `json:"name"`
	// Orig 重命名之前的原始文件名，与 Name 相同时不存。
	// 「重新整理」的模板变量（画质、编码、发布组）只能从原名里解析 ——
	// 拿改过的名字再 parse 一遍，上一次没写进文件名的信息就永远回不来了
	Orig string `json:"orig,omitempty"`
	// Dir 文件当初在条目里的所在目录（如「某剧/Season 2」）。未识别的剧集常见各季都叫 E01.mkv，
	// 季号只写在子目录上 —— 不记下来，重新整理时几季的第 1 集会算出同一个名字。
	// 散文件与老记录为空
	Dir      string `json:"dir,omitempty"`
	Kind     string `json:"kind"` // video / subtitle / meta / junk
	PickCode string `json:"pickcode,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Sha1     string `json:"sha1,omitempty"`
	// Variant 同一集几份都保留、改名撞上时加的后缀字母（A → 「xxx#A.mkv」，见 orgdup.go）。
	// 记在这里，重新整理才能按 fid 沿用同一个字母，A / B 不会互换
	Variant string `json:"variant,omitempty"`
}

// recordOrig 登记原名：与最终名一样就不存（记录里每个文件省一个字段）
func recordOrig(orig, final string) string {
	if orig == final {
		return ""
	}
	return orig
}

func marshalRecordFiles(files []orgRecordFile) string {
	if len(files) == 0 {
		return ""
	}
	b, err := json.Marshal(files)
	if err != nil {
		return ""
	}
	return string(b)
}

func unmarshalRecordFiles(s string) []orgRecordFile {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []orgRecordFile
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// recordFileKind 按文件名给出记录里的归类标签
func recordFileKind(name string) string {
	switch classifyFile(name) {
	case FileTypeVideo:
		return "video"
	case FileTypeSubtitle:
		return "subtitle"
	case FileTypeNFO, FileTypeStdImage:
		return "meta"
	}
	return "junk"
}

// recogMeta 一个条目的识别信息
type recogMeta struct {
	key      string // recogKey：人工改指定时记进识别记忆
	via      string // ai_title / ai_pick；规则环节识别的为空
	score    int
	note     string
	holdAI   bool // 因为 AI 判定停下来等确认
	holdTwin bool // 因为同名同分、分不出是哪一部停下来等确认
}

// markAI 记下 AI 判定的标注（规则环节识别的结果什么都不记）
func (m *recogMeta) markAI(media *TmdbMedia) {
	if media != nil && media.Via != "" {
		m.via, m.score, m.note = media.Via, media.AIScore, media.AINote
	}
}

// note 落一条整理记录（成功与失败都留痕）
func (s *orgSink) note(rec *model.OrganizeRecord) {
	if rec == nil || model.DB == nil {
		return
	}
	rec.BatchID = s.batchID
	if s.libID != 0 && rec.LibID == 0 {
		rec.LibID, rec.Account = s.libID, s.acct
	}
	if rec.TargetDir != "" && rec.LibCid == "" && s.cur != "" {
		rec.LibCid = s.cur
	}
	if rec.TargetDir != "" && s.bySource {
		rec.LibBySource = true
	}
	if rec.RecogKey == "" {
		rec.RecogKey = s.recog.key
	}
	if rec.RecogVia == "" && s.recog.via != "" {
		rec.RecogVia, rec.AIScore, rec.AINote = s.recog.via, s.recog.score, s.recog.note
	}
	if rec.Status == orgStatusAwaiting && s.recog.holdAI {
		rec.HoldAI = true
	}
	if rec.Status == orgStatusAwaiting && s.recog.holdTwin {
		rec.HoldTwin = true
	}
	// 来源链接：这批内容如果是某条离线/分享链接下来的，记录上挂它的 id，记录页据此带出原始链接
	if rec.LinkID == 0 {
		rec.LinkID = dlLinkMatch(model.DB, rec)
	}
	// 队列里跑的整理（手动 / 定时 / 转存触发 / 重新整理 / 确认）记下任务 id；
	// 写回原记录时同样覆盖，语义是「最近一次处理它的任务」
	if id, _ := currentJob(); id != 0 {
		rec.JobID = id
	}
	var err error
	if ref := s.reuse; ref != nil {
		s.reuse = nil
		rec.ID, rec.CreatedAt = ref.id, ref.created
		rec.ManualTmdb = rec.ManualTmdb || ref.manual
		rec.HoldTwin = rec.HoldTwin || ref.twin // 确认之后也留着：重新整理改指定时据此不写识别记忆
		err = model.DB.Save(rec).Error
	} else {
		err = model.DB.Create(rec).Error
	}
	if err != nil {
		log.Printf("[整理] ○ 整理记录写入失败（不影响整理本身）: %v", err)
		return
	}
	dropRetryLeftovers(model.DB, rec.SourceFid, rec.ID)
	if rec.Status == "success" {
		if err := learnReleaseGroupsFromRecord(model.DB, rec); err != nil {
			log.Printf("[识别规则] 发布组学习失败: %v", err)
		}
	}
	s.mu.Lock()
	s.records = append(s.records, rec)
	s.mu.Unlock()
}

// dropRetryLeftovers 删掉同一个源条目此前留下的「临时失败」记录（keep 这条除外）。
// 只认 status=failed 且 stage=recognize：这一组合只有 TMDB 不可达与读目录失败两处会写，
// 两者都是内容原地不动、下轮重试，有了更新的结果就没有留着的意义；
// 不删的话网络抖一阵、守望者重试几轮，同一个文件在记录页刷出好几条「失败」，
// 成功之后（自动重试或手动重新整理）旧的失败行还挂着。其他失败（搬移失败等）现场已变，各留各的
func dropRetryLeftovers(db *gorm.DB, fid string, keep uint) {
	if fid == "" || db == nil {
		return
	}
	db.Where("source_fid = ? AND id <> ? AND status = ? AND stage = ?", fid, keep, "failed", "recognize").
		Delete(&model.OrganizeRecord{})
}

// sweepRetryLeftovers 启动时收拾一遍存量：同一源条目已有更新的记录、或已有任何非临时失败的记录
// （重新整理是原地改写被点的那条，可能正是 id 更小的那条），临时失败行就删掉
func sweepRetryLeftovers(db *gorm.DB) {
	if db == nil {
		return
	}
	res := db.Where("status = ? AND stage = ? AND source_fid <> '' AND EXISTS ("+
		"SELECT 1 FROM organize_records n WHERE n.source_fid = organize_records.source_fid AND n.id <> organize_records.id "+
		"AND (n.id > organize_records.id OR n.status <> ? OR n.stage <> ?))",
		"failed", "recognize", "failed", "recognize").Delete(&model.OrganizeRecord{})
	if res.Error == nil && res.RowsAffected > 0 {
		log.Printf("[整理] ○ 清理 %d 条已有后续结果的临时失败记录", res.RowsAffected)
	}
}

// noteFail 失败/未识别的快捷登记
func (s *orgSink) noteFail(source, fid, kind, status, stage, msg string, files []orgRecordFile) {
	s.note(&model.OrganizeRecord{
		Source: source, SourceFid: fid, SourceKind: kind,
		Status: status, Stage: stage, Message: msg,
		Files: marshalRecordFiles(files),
	})
}

// summaryLine 本轮记录的一行大白话汇总（日志用）
func (s *orgSink) summaryLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.records) == 0 {
		return ""
	}
	var ok, fail, exists, awaiting int
	strm := 0
	for _, r := range s.records {
		switch r.Status {
		case "success":
			ok++
		case "exists":
			exists++
		case orgStatusAwaiting:
			awaiting++
		default:
			fail++
		}
		strm += r.StrmCreated
	}
	line := fmt.Sprintf("成功 %d（生成 STRM %d）· 已存在 %d · 失败 %d", ok, strm, exists, fail)
	if awaiting > 0 {
		line += fmt.Sprintf(" · 待确认 %d", awaiting)
	}
	return line
}

// sumSizes 文件总字节数（整理记录的入库体积）
func sumSizes(files []remoteFile) int64 {
	var n int64
	for _, f := range files {
		n += f.Size
	}
	return n
}

// recordsSnapshot 本轮落下的整理记录快照（收尾推通知用）
func (s *orgSink) recordsSnapshot() []*model.OrganizeRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*model.OrganizeRecord(nil), s.records...)
}

// strmTotal 本轮整理直接生成的 STRM 总数
func (s *orgSink) strmTotal() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.records {
		n += r.StrmCreated
	}
	return n
}

// appendToRecord 把同前缀兄弟文件并进主记录（散文件批量场景）。
// rec 为 nil（主文件没落成记录）时直接忽略
func (s *orgSink) appendToRecord(rec *model.OrganizeRecord, files []orgRecordFile, strmCreated int, size int64) {
	if rec == nil || rec.ID == 0 || len(files) == 0 {
		return
	}
	s.mu.Lock()
	merged := append(unmarshalRecordFiles(rec.Files), files...)
	rec.Files = marshalRecordFiles(merged)
	rec.VideoCount += len(files)
	rec.StrmCreated += strmCreated
	rec.TotalSize += size
	s.mu.Unlock()
	model.DB.Model(rec).Updates(map[string]interface{}{
		"files": rec.Files, "video_count": rec.VideoCount,
		"strm_created": rec.StrmCreated, "total_size": rec.TotalSize,
	})
}

// localMediaRoot 本地媒体库根目录（全量同步配置的 local_path）。
// 不依赖 *Handler：洗版等自由函数也要按它定位已落盘的 strm
func localMediaRoot() string {
	return mediaRoot() // 固定为 MEDIA_ROOT（默认 /media），不再读 full.local_path（mediaroot.go）
}
