package api

import (
 "context"
 "sync"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ==================== 海报墙：刮削所选片目 ====================
//
// 刮削对象是台账里的片目（库名/<分类>/<标题目录>），产物写本地媒体库。手动刮削只有这一个入口（全库刮削已删）。
// 原来挂在网盘文件页上（按 115 目录勾选、台账里没有的直接写网盘），2026-09 起挪到海报墙：
// 刮削只认本地已经有的片目，不再有「只写网盘」这条路。
//
// 选项默认取「影视刮削」页里保存的配置，前端可以只为这一次改。
// 「上传到网盘」只管这一次：勾了就当场把这次写出的文件传进片目所在库的网盘目录（uploadAs，用那个库的账号，
// 不看库的上传开关）；没勾就只写本地，传不传交给监控上传 —— 库开着「上传到 115」会照常把新文件传上去。

//
// 整理后自动刮削也走这里的执行器（execScrapeJob），参数里多带整理当时识别到的条目（Hints）。
// 两者都在刮削队列上跑，不拿 taskMu。

func init() {
	jobExecutors[jobKindScrape] = execScrapeJob
}

// fileScrapeOpts 本次刮削的选项
type fileScrapeOpts struct {
	WriteNFO    bool `json:"write_nfo"`
	WriteImages bool `json:"write_images"`
	Force       bool `json:"force"`  // 覆盖已存在的元数据
	Upload      bool `json:"upload"` // 这一次把产物写进网盘
	// Probe 刮完让 Emby 对这些片目里还没有媒体信息的条目提前探测（scrapeCfg.ProbeStreams，界面叫「轨道探测」），
	// 见 embyextract.go。字段名沿用：它原来是本站自己 ffprobe 写 NFO streamdetails 的开关，那条已删
	Probe bool `json:"probe"`
	// SkipSharedStills 同一季多集共用的剧照判为占位图，不写（scrapeCfg.SkipSharedStills）
	SkipSharedStills bool `json:"skip_shared_stills"`
}

// localScrapeParams 刮削任务参数：台账片目 key（含库名前缀，与 ledgerTitleEntry.Key 同口径）
type localScrapeParams struct {
    FullSyncTail bool `json:"full_sync_tail,omitempty"`
 OrganizeSteps map[string]bool `json:"organize_steps,omitempty"`
	Keys   []string       `json:"keys,omitempty"`
	Scrape fileScrapeOpts `json:"scrape"`
	// Hints 整理后刮削：整理当时识别到的条目。重命名模板不带 {tmdbid} 时目录名里没有编号，
	// 光看台账认不出来，而整理手上明明有
	Hints map[string]scrapeHint `json:"hints,omitempty"`
	// EmbyRefresh / EmbyVerify 整理交过来的 Emby 刷新（本地绝对路径）与回查样本（落盘的 .strm）。
	// 整理后紧接着就要刮，整理自己刷一次、刮完再刷一次，等于十几秒里两次整库刷新，
	// 刮削期间写 NFO / 图片还一直推后 Emby 文件监控的静默期（2026-09-28 现场：
	// 两次刷新之后两分钟 Emby 连目录条目都没建）。所以交给刮削，写完元数据只刷一次
	EmbyRefresh []string `json:"emby_refresh,omitempty"`
	EmbyVerify  []string `json:"emby_verify,omitempty"`
	// Origin 自动刮削是谁交过来的：空 = 整理后，"sync" = 增量同步后（enqueueSyncScrape）。
	// 同步后的目录名里没有 TMDB 编号时只认片名完全相等（strict），任务标题也按它写
	Origin string `json:"origin,omitempty"`
	// AuditRepair 复核补刮仅合并本地 NFO 缺字段；人物补全由本任务收尾提交。
	AuditRepair bool           `json:"audit_repair,omitempty"`
	AuditPeople []personTarget `json:"audit_people,omitempty"`
}

// strict 目录名里没有 TMDB 编号时只接受片名完全相等的识别结果（recognizeStrict）
func (p *localScrapeParams) strict() bool { return p != nil && (p.Origin == scrapeOriginSync || p.Origin == "local") }

// scrapeHint 整理时识别到的片目信息
type scrapeHint struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Year   string `json:"year,omitempty"`
	TmdbID int    `json:"tmdb_id"`
}

// localProbeConfirmVideos 开着 Emby 提前探测时，所选视频总数超过它就要用户确认（两次）
const localProbeConfirmVideos = 100

// ScrapeLocalTitles POST /local/scrape → 入队，202
// body: {keys:[...], scrape:{write_nfo,write_images,force,upload}, tmdb_id?, media_type?, label?}
func (h *Handler) ScrapeLocalTitles(c *gin.Context) {
	var req struct {
		Keys      []string        `json:"keys"`
		Scrape    *fileScrapeOpts `json:"scrape"`
		TmdbID    int             `json:"tmdb_id"`
		MediaType string          `json:"media_type"`
		Label     string          `json:"label"`
		// ConfirmProbe 开着 Emby 提前探测、所选片目视频总数超过 localProbeConfirmVideos 时，
		// 前端要让用户确认两次才带上它
		ConfirmProbe bool `json:"confirm_probe"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
		return
	}
	keys := normalizeTitleKeys(req.Keys)
	off := loadLibScrapePolicy().offLibsOf(keys)
	switch {
	case len(off) > 0:
		c.JSON(http.StatusConflict, gin.H{"error": "「" + strings.Join(off, "」「") + "」设成了不刮（交给 Emby），本站不往里写 NFO 与图片：要刮先在「账号与媒体库 → 媒体库」改它的刮削"})
		return
	case len(keys) == 0:
		c.JSON(http.StatusBadRequest, gin.H{"error": "没有选择片目"})
		return
	case req.Scrape == nil || (!req.Scrape.WriteNFO && !req.Scrape.WriteImages):
		c.JSON(http.StatusBadRequest, gin.H{"error": "NFO 与图片至少要生成一项"})
		return
	case req.TmdbID > 0 && len(keys) > 1:
		c.JSON(http.StatusBadRequest, gin.H{"error": "指定 TMDB 条目时一次只能刮削一部"})
		return
	case req.TmdbID > 0 && req.MediaType != "movie" && req.MediaType != "tv":
		c.JSON(http.StatusBadRequest, gin.H{"error": "指定 TMDB 条目时要带上类型"})
		return
	}
	if localMediaRoot() == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未配置本地媒体库根目录"})
		return
	}
	if _, err := loadTmdbClient(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ledger := posterLedgerTitles(false) // 海报墙里的分享片目也能勾选刮削
	for _, k := range keys {
		if ledger[k] == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "台账里没有「" + k + "」，请刷新列表后重选"})
			return
		}
	}

	// 开着 Emby 提前探测时，每个还没有媒体信息的视频都是一次 115 直链请求：量大就得用户明确点头。
	// 前端确认两次后才带 confirm_probe；这里再守一道，别的调用方绕不过去
	if videos, need := probeConfirmNeeded(ledger, keys, *req.Scrape, req.ConfirmProbe); need {
		c.JSON(http.StatusConflict, gin.H{"need_confirm": true, "videos": videos,
			"error": fmt.Sprintf("所选片目共 %d 个视频，开着「轨道探测」需要先确认", videos)})
		return
	}

	title := "刮削" + localScrapeJobTitle(ledger, keys)
	if req.TmdbID > 0 {
		title += " → " + pickLabel(pickReq{TmdbID: req.TmdbID, MediaType: req.MediaType, Label: req.Label})
	}
	job, err := enqueueJob(h.DB, jobSpec{
		Kind: jobKindScrape, Title: title, DedupeKey: truncateStr("local:"+strings.Join(keys, "|"), 240),
		Source: "web", Priority: jobPriorityManual,
		Params: jobParams{TmdbID: req.TmdbID, MediaType: req.MediaType,
			Local: &localScrapeParams{Keys: keys, Scrape: *req.Scrape}},
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.queuedReply(c, job, "刮削")
}

// probeConfirmNeeded 这次刮削要不要先让用户确认：开着 Emby 提前探测、没确认过、所选片目视频总数超过门槛
func probeConfirmNeeded(ledger map[string]*ledgerTitleEntry, keys []string, o fileScrapeOpts, confirmed bool) (videos int, need bool) {
	if !o.Probe || confirmed {
		return 0, false
	}
	for _, k := range keys {
		if e := ledger[k]; e != nil {
			videos += e.Videos
		}
	}
	return videos, videos > localProbeConfirmVideos
}

// normalizeTitleKeys 去空、去首尾斜杠、去重并排序（去重键稳定）
func normalizeTitleKeys(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, k := range in {
		k = strings.Trim(strings.TrimSpace(k), "/")
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// localScrapeJobTitle 任务标题：「《片名》」或「《片名》等 N 部」
func localScrapeJobTitle(ledger map[string]*ledgerTitleEntry, keys []string) string {
	name := titleKeyName(keys[0])
	if e := ledger[keys[0]]; e != nil && e.Title != "" {
		name = e.Title
	}
	s := "《" + truncateStr(name, 40) + "》"
	if len(keys) > 1 {
		s += fmt.Sprintf("等 %d 部", len(keys))
	}
	return s
}

// ledgerScrapeTitle 台账片目 → 刮削对象（本地落点 + 网盘对应目录）。
// pick 非空 = 用户指定了 TMDB 条目；目录名里没有编号时按目录名识别一次。
// strict = 同步后自动刮削：识别只认片名完全相等（recognizeStrict），认不准就不刮
func ledgerScrapeTitle(tc *TmdbClient, e *ledgerTitleEntry, localRoot, libCid string, pick *TmdbMedia, strict bool) (scrapeTitle, error) {
	t := scrapeTitle{Key: e.Key, Kind: e.MediaType, Title: e.Title, Year: e.Year, TmdbID: e.TmdbID}
	switch {
	case pick != nil:
		t.Kind, t.TmdbID, t.Title, t.Year = pick.MediaType, pick.TmdbID, pick.Title, pick.Year
	case t.TmdbID <= 0 && strict:
		parsed := parseFileName(titleKeyName(e.Key))
		parsed.IsTV = parsed.IsTV || e.MediaType == "tv"
		kind := e.MediaType
		if kind != "tv" && kind != "movie" {
			kind = ""
		}
		media, err := tc.recognizeStrict(parsed, kind)
		if err != nil {
			return t, fmt.Errorf("按片名搜 TMDB 失败：%v", err)
		}
		if media == nil {
			return t, errors.New("目录名里没有 TMDB 编号，按片名也找不到片名完全相等的条目：请到海报墙指定 TMDB 条目刮削")
		}
		t.TmdbID, t.Title, t.Year = media.TmdbID, media.Title, media.Year
		if media.MediaType != "" {
			t.Kind = media.MediaType
		}
	case t.TmdbID <= 0:
		// 目录名里没有 {tmdbid=…}：用户点名要刮的，按目录名识别一次
		parsed := parseFileName(titleKeyName(e.Key))
		parsed.IsTV = parsed.IsTV || e.MediaType == "tv"
		media, err := tc.recognize(parsed)
		if err != nil || media == nil {
			return t, errors.New("目录名里没有 TMDB 编号，也按片名识别不出来：请指定 TMDB 条目")
		}
		if len(media.Twins) > 0 {
			// 同名同分：猜错就把另一部的 NFO 钉进 Emby
			return t, errors.New("目录名里没有 TMDB 编号，" + twinHoldReason(media) + "，请指定 TMDB 条目")
		}
		t.TmdbID, t.Title, t.Year = media.TmdbID, media.Title, media.Year
		if media.MediaType != "" {
			t.Kind = media.MediaType
		}
	}
	if t.Kind != "tv" {
		t.Kind = "movie"
	}
	// 网盘落点：媒体库根 cid + 去掉库名的相对路径（本地第一层是库名，网盘上库名就是媒体库根本身）
	cloudRel := func(rel string) string {
		rel = strings.Trim(rel, "/")
		if e.LibName == "" {
			return rel
		}
		if rel == e.LibName {
			return ""
		}
		return strings.TrimPrefix(rel, e.LibName+"/")
	}
	dirKey := e.dirKey()
	t.Dir = metaDest{Local: resolveLocalMediaPath(localRoot, dirKey), CloudBase: libCid, CloudRel: cloudRel(dirKey)}
	t.Solo = e.solo()
	for _, sf := range scrapeDirVideoRows(e.Key) {
		dir := path.Dir(sf.RelPath)
		t.Videos = append(t.Videos, scrapeVideo{
			Name: vicetkBaseName(path.Base(sf.RelPath)),
			Dir:  metaDest{Local: resolveLocalMediaPath(localRoot, dir), CloudBase: libCid, CloudRel: cloudRel(dir)},
		})
	}
	if t.Solo && len(t.Videos) == 0 {
		// 没有视频时电影 NFO 会兜底写 movie.nfo 到片目目录，平铺片目的目录是整个分类目录
		return t, errors.New("台账里已经没有这个视频（被移走或删除了）")
	}
	return t, nil
}

// ---- 产物出口 ----

// cloudMetaOps 写网盘要用到的三件事（测试里换成桩）
type cloudMetaOps interface {
	fileEntryLister
	deleteFiles(fids []string) error
	upload(cid, name string, data []byte) error
}

// panCloudMetaOps 真实实现：列目录 / 删除走 pan115Ops（节流、事件抑制、缓存失效都在里面），
// 上传不看库的上传开关（用户这一次勾了上传），按 ops 的账号传（uploadAs）
type panCloudMetaOps struct {
	*pan115Ops
	h *Handler
}

func (o panCloudMetaOps) upload(cid, name string, data []byte) error {
	return o.h.uploadAs(o.acct, o.cookie, parseI64(cid), name, data)
}

// fileScrapeStat 本次刮削的产物计数
type fileScrapeStat struct {
	Local    int `json:"local"`    // 写入本地
	Uploaded int `json:"uploaded"` // 写入网盘
	Skipped  int `json:"skipped"`  // 已存在、按「只补缺失」跳过
}

// fileScrapeWriter 手动刮削的产物出口：写本地，勾了上传再写网盘
type fileScrapeWriter struct {
	ops    cloudMetaOps
	force  bool
	upload bool
	// markHandled 本地文件已由这一次传进网盘（或网盘上早有同名的）：登记上传指纹，
	// 监控上传与元数据回传引擎据此跳过它。没勾上传时不登记 —— 那是交给监控上传的。nil = 不登记（测试）
	markHandled func(localPath string)

	dirs  map[string]string            // cid → 子目录名 → cid 的扁平缓存（键 cid+"/"+name）
	names map[string]map[string]string // 网盘目录 cid → 文件名 → fid
	stat  fileScrapeStat
	// localDirs 这次在本地写过东西的标题目录（刷 Emby 用）
	localDirs map[string]bool
	// localRoot 本地媒体库根，retire 据此查台账。空 = 不知道哪些是网盘镜像，一律不删
	localRoot   string
	auditRepair bool
}

// mergeMissingNFO 保留既有字段、扩展标签和媒体流信息，只补可确认缺失的文本字段。
func mergeMissingNFO(old, fresh []byte) ([]byte, error) {
	var a, b struct{ XMLName xml.Name }
	if err := xml.Unmarshal(old, &a); err != nil {
		return nil, err
	}
	if err := xml.Unmarshal(fresh, &b); err != nil {
		return nil, err
	}
	if a.XMLName != b.XMLName {
		return nil, errors.New("NFO 类型不一致")
	}
	out := string(old)
	for _, tag := range []string{"title", "originaltitle", "year", "plot", "outline", "premiered", "runtime", "genre", "country", "studio", "tmdbid", "imdbid", "actor"} {
		re := regexp.MustCompile(`(?s)<` + tag + `(?:\s[^>]*)?>.*?</` + tag + `\s*>|<` + tag + `(?:\s[^>]*)?/\s*>`)
		existing := re.FindAllString(out, -1)
		hasValue := false
		for _, block := range existing {
			var value struct {
				Inner string `xml:",innerxml"`
			}
			if xml.Unmarshal([]byte(block), &value) == nil && strings.TrimSpace(value.Inner) != "" {
				hasValue = true
				break
			}
		}
		if hasValue {
			continue
		}
		blocks := re.FindAllString(string(fresh), -1)
		if len(blocks) == 0 {
			continue
		}
		out = re.ReplaceAllString(out, "")
		end := strings.LastIndex(out, "</"+a.XMLName.Local)
		if end < 0 {
			return nil, errors.New("NFO 缺结束标签")
		}
		out = out[:end] + strings.Join(blocks, "\n") + "\n" + out[end:]
	}
	return []byte(out), nil
}

// retire 删掉一个已被取代的本地产物（多版本电影的目录级海报）。只删本地、不动网盘：
// 台账里有这一行的是网盘镜像（网盘上就有这张图，全量 / 增量同步下来的），删了下一轮又同步回来，
// 这种留着 —— 多版本目录里 Emby 反正不用它
func (w *fileScrapeWriter) retire(d metaDest, name string) bool {
	if d.Local == "" || w.localRoot == "" {
		return false
	}
	p := filepath.Join(d.Local, name)
	if localRelOrEmpty(w.localRoot, p) == "" || ledgerHasLocal(w.localRoot, p) {
		return false
	}
	return os.Remove(p) == nil
}

func newFileScrapeWriter(ops cloudMetaOps, force, upload bool) *fileScrapeWriter {
	return &fileScrapeWriter{ops: ops, force: force, upload: upload,
		dirs: map[string]string{}, names: map[string]map[string]string{}, localDirs: map[string]bool{}}
}

// skip 与 put 里「本地已有且不覆盖」那一支同口径（网盘那份同样不动）。
// 只有网盘落点时要列目录才知道，这里不为省一次拉图去多发 115 请求，交给 put 判断
func (w *fileScrapeWriter) skip(d metaDest, name string) bool {
	if w.auditRepair && strings.EqualFold(filepath.Ext(name), ".nfo") && d.Local != "" {
		return w.localRoot == "" || ledgerHasLocal(w.localRoot, filepath.Join(d.Local, name))
	}
	if w.force || d.Local == "" || !localMetaExists(d.Local, name) {
		return false
	}
	w.stat.Skipped++
	return true
}

// errMetaDirGone 本地落点目录已不在。刮削不建目录：媒体库里的片目目录一定已经有 STRM，
// 目录没了说明刮削期间片目被整理 / 洗版 / 深删 / 增量挪走了，建一个只会在旧位置留下
// 只有 NFO 和海报的空壳，Emby 把它认成一部没有视频的剧
var errMetaDirGone = errors.New("本地目录已不在")

func (w *fileScrapeWriter) put(d metaDest, name string, data []byte) (bool, error) {
 unlockFile:=lockMediaFile(filepath.Join(d.Local,name));defer unlockFile()
	localPath := ""
	if d.Local != "" {
		if st, err := os.Stat(d.Local); err != nil || !st.IsDir() {
			return false, errMetaDirGone
		}
		force := w.force
		if w.auditRepair && strings.EqualFold(filepath.Ext(name), ".nfo") {
			p := filepath.Join(d.Local, name)
			if w.localRoot == "" || localRelOrEmpty(w.localRoot, p) == "" || ledgerHasLocal(w.localRoot, p) {
				return false, nil
			}
			if old, err := os.ReadFile(p); err == nil {
				merged, err := mergeMissingNFO(old, data)
				if err != nil {
					return false, err
				}
				if bytes.Equal(old, merged) {
					return false, nil
				}
				data, force = merged, true
			} else if !os.IsNotExist(err) {
				return false, err
			}
		}
		wrote, err := writeMetaFile(d.Local, name, data, force)
		if err != nil {
			return false, err
		}
		if !wrote {
			// 本地已有且不覆盖：网盘上那份也不动（它要么早传过，要么归监控上传管）
			w.stat.Skipped++
			return false, nil
		}
		w.stat.Local++
		w.localDirs[d.Local] = true
		localPath = filepath.Join(d.Local, name)
	}
	if !w.upload || d.CloudBase == "" {
		return localPath != "", nil
	}
	cid, err := w.cloudDir(d)
	if err != nil {
		return localPath != "", err
	}
	existing, err := w.cloudNames(cid)
	if err != nil {
		return localPath != "", fmt.Errorf("读取网盘目录失败: %w", err)
	}
	if fid, ok := existing[name]; ok {
		if !w.force {
			if localPath == "" {
				w.stat.Skipped++
			} else if w.markHandled != nil {
				w.markHandled(localPath)
			}
			return localPath != "", nil
		}
		// 115 允许同目录同名文件并存，直接上传会留下两份：先把旧的送进回收站
		if fid != "" {
			if err := w.ops.deleteFiles([]string{fid}); err != nil {
				return localPath != "", fmt.Errorf("替换网盘上的旧文件失败: %w", err)
			}
		}
	}
	if err := w.ops.upload(cid, name, data); err != nil {
		return localPath != "", fmt.Errorf("上传网盘失败: %w", err)
	}
	existing[name] = "" // 刚传上去的拿不到 fid；同一次里不会再写同名文件
	w.stat.Uploaded++
	if localPath != "" && w.markHandled != nil {
		w.markHandled(localPath)
	}
	return true, nil
}

// cloudDir 解析网盘落点：从已知 cid 逐级按名字往下找，不建目录 ——
// 媒体库里的片目录一定已经在网盘上，找不到说明本地与网盘对不上，建一个只会更乱
func (w *fileScrapeWriter) cloudDir(d metaDest) (string, error) {
	cur := d.CloudBase
	rel := strings.Trim(d.CloudRel, "/")
	if rel == "" || rel == "." {
		return cur, nil
	}
	for _, seg := range strings.Split(rel, "/") {
		key := cur + "/" + seg
		if cid, ok := w.dirs[key]; ok {
			if cid == "" {
				return "", fmt.Errorf("网盘上没有对应目录 %s", rel)
			}
			cur = cid
			continue
		}
		items, _, err := listFileEntries(w.ops, cur, fileListLimit)
		if err != nil {
			return "", fmt.Errorf("读取网盘目录失败: %w", err)
		}
		names := map[string]string{}
		for _, it := range items {
			if it.IsDir {
				w.dirs[cur+"/"+it.Name] = it.ID
			} else {
				names[it.Name] = it.ID
			}
		}
		if _, ok := w.names[cur]; !ok {
			w.names[cur] = names // 顺手记下这一层的文件，后面查重不用再列一次
		}
		cid, ok := w.dirs[key]
		if !ok {
			w.dirs[key] = ""
			return "", fmt.Errorf("网盘上没有对应目录 %s", rel)
		}
		cur = cid
	}
	return cur, nil
}

// cloudNames 网盘目录里已有的文件（名字 → fid），每个目录只列一次
func (w *fileScrapeWriter) cloudNames(cid string) (map[string]string, error) {
	if m, ok := w.names[cid]; ok {
		return m, nil
	}
	items, _, err := listFileEntries(w.ops, cid, fileListLimit)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, it := range items {
		if it.IsDir {
			w.dirs[cid+"/"+it.Name] = it.ID
		} else {
			m[it.Name] = it.ID
		}
	}
	w.names[cid] = m
	return m, nil
}

// jobScrapeReporter 刮削任务的错误收集：进日志，也进任务结果；停止与进度走刮削队列
type jobScrapeReporter struct {
	n    int
	errs []string
}

// scrapeMaxErrs 任务结果里最多留几条错误（完整的在日志里）
const scrapeMaxErrs = 50

func (r *jobScrapeReporter) errf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("[影视刮削]   ✗ %s", msg)
	r.n++
	if len(r.errs) < scrapeMaxErrs {
		r.errs = append(r.errs, msg)
	}
}

func (r *jobScrapeReporter) stopped() bool { return scrapeLane.stopRequested() }

func (r *jobScrapeReporter) sub(phase string, done, total int, label string) {
	scrapeLane.setSub(phase, done, total, label)
}

// fileScrapeResult 任务结果（前端任务详情里显示）
type fileScrapeResult struct {
	Titles      int            `json:"titles"`
	Stat        fileScrapeStat `json:"stat"`
	Reused      int            `json:"reused,omitempty"`      // 复用本次已下载的图
	Placeholder int            `json:"placeholder,omitempty"` // 判为占位剧照没写的集
	Reclaimed   int            `json:"reclaimed,omitempty"`   // 片目被挪走后收回的文件
	Problems    []string       `json:"problems,omitempty"`
	Errors      []string       `json:"errors,omitempty"`
	// FollowJob 刮完另建的 Emby 提前探测任务：刮削结束时它多半还在跑，任务中心据此标「探测中」（jobFollowsOf）
	FollowJob uint `json:"follow_job,omitempty"`
	// FollowJobs 其余跟着建的任务（刮削后补演职人员）
	FollowJobs []uint `json:"follow_jobs,omitempty"`
}

// scrapeTarget 一个待刮片目：台账条目 + 整理时的识别结果（可无）
type scrapeTarget struct {
	key  string
	e    *ledgerTitleEntry
	hint *scrapeHint
}

// scrapeTargets 按任务参数列出要刮的片目
func scrapeTargets(lp *localScrapeParams, ledger map[string]*ledgerTitleEntry) (targets []scrapeTarget, problems []string) {
	for _, k := range lp.Keys {
		var hint *scrapeHint
		if h, ok := lp.Hints[k]; ok && h.TmdbID > 0 {
			hint = &h
		}
		e := ledger[k]
		if e == nil && hint != nil {
			// 台账口径的 key 与整理算的一致（库名/分类/标题）；老台账不带库名前缀时对不上，按识别结果补一条
			e = &ledgerTitleEntry{Key: k, Title: hint.Title, Year: hint.Year, TmdbID: hint.TmdbID, MediaType: hint.Kind}
			if i := strings.Index(k, "/"); i > 0 {
				e.LibName = k[:i]
			}
		}
		if e == nil {
			problems = append(problems, k+"：台账里已经没有这个片目（被移走或删除了）")
			continue
		}
		targets = append(targets, scrapeTarget{key: k, e: e, hint: hint})
	}
	return targets, problems
}

func execScrapeJob(h *Handler, job *model.TaskJob) (jobOutcome, error) {
	p := decodeJobParams(job)
	lp := p.Local
	if lp == nil || len(lp.Keys) == 0 {
		// 老版本网盘文件页入队的刮削任务（参数在 Files 里）：那条入口已经移除
		return jobOutcome{}, errors.New("任务参数错误（网盘文件页的刮削已移到海报墙，请在那里重新提交）")
	}
	// 本地写了新的元数据要刷 Emby；整理交过来的刷新不论这次刮成什么样都要做（见 scrapeEmbyRefresh）
	var wrote map[string]bool
	// 刮到的片目交给 Emby 提前探测：用户这一次勾了「轨道探测」，按手动规则另建一个探测任务
	// （embyprobejob.go，进度与结果在任务中心，失败能单独重试，不把刮削本身标成失败）。
	// 整理 / 同步后的自动刮削（isAutoScrapeKey）不排：那些片目刚入库，入库确认那条入口会排，
	// 这里再排一次就是同一批条目进两次队列（防重复探测，见 embyextract.go 文件头）
	var extract []string
	// 刮过的片目交给「刮削后补演职人员」（开关在演职人员补全页）。自动刮削只交这次真写了东西的：
	// 什么都没写 Emby 那边就没变化，每轮整理都排一遍只是空转
	var people []personTarget
	refreshed := false
	refresh := func() {
		if !refreshed {
			scrapeEmbyRefresh(lp, wrote)
			refreshed = true
		}
	}
	defer refresh()
	// 库改成「不刮（交给 Emby）」之前排下的、或之后从任务中心点「重试」的：那个库的片目一样都不写（libopts.go）。
	// 放在上面那个 defer 之后 —— 整理交过来的 Emby 刷新照样要刷
	policy := loadLibScrapePolicy()
	if off := policy.offLibsOf(lp.Keys); len(off) > 0 {
		var keep []string
		for _, k := range lp.Keys {
			if policy.stationScrapes(k) {
				keep = append(keep, k)
			}
		}
		if len(keep) == 0 {
			return jobOutcome{Message: "「" + strings.Join(off, "」「") + "」设成了不刮（交给 Emby），跳过", Idle: isAutoScrapeKey(job.DedupeKey)}, nil
		}
		log.Printf("[影视刮削] ○ 「%s」设成了不刮（交给 Emby），这次跳过其中 %d 个片目", strings.Join(off, "」「"), len(lp.Keys)-len(keep))
		lp.Keys = keep
	}
	o := lp.Scrape
	localRoot := localMediaRoot()
	if localRoot == "" {
		return jobOutcome{}, errors.New("未配置本地媒体库根目录")
	}
	defer forgetLocalTitles()

	tc, err := loadTmdbClient()
	if err != nil {
		return jobOutcome{}, err
	}
	var pick *TmdbMedia
	if p.TmdbID > 0 {
		media, err := tc.getByTmdbID(p.TmdbID, p.MediaType == "tv")
		if err != nil || media == nil {
			return jobOutcome{}, fmt.Errorf("拉取 TMDB 条目 %s/%d 失败: %v", p.MediaType, p.TmdbID, err)
		}
		media.MediaType = p.MediaType
		pick = media
	}

	// 只有这一次要上传才需要 115：不上传的刮削零 115 请求，没配账号也能刮
	var cloud cloudMetaOps
	var libRoots []libRoot // 上传时按片目的库名找网盘媒体库（libroots.go）
	// 每个账号一份写网盘的通道：片目在哪个账号的库里就用哪个账号的（V2 起各账号的库都能写）
	acctCloud := map[uint]cloudMetaOps{}
	cloudOf := func(acct uint) (cloudMetaOps, error) {
		if c, ok := acctCloud[acct]; ok {
			return c, nil
		}
		ops, err := h.opsFor(acct)
		if err != nil {
			return nil, err
		}
		// 覆盖模式会删网盘上的旧元数据：登记抑制，别让增量同步回头把本地刚写的那份也删掉
		ops.suppress = true
		c := panCloudMetaOps{pan115Ops: ops, h: h}
		acctCloud[acct] = c
		return c, nil
	}
	if o.Upload {
		var err error
		if cloud, err = cloudOf(acctMain); err != nil {
			return jobOutcome{}, err
		}
		cookie, _ := h.get115Cookie()
		if libRoots, err = h.resolveConfiguredLibRoots(cookie); err != nil {
			return jobOutcome{}, fmt.Errorf("认不出网盘媒体库的位置，无法上传：%w", err)
		}
		defer resetFileListCache()
	}

	targets, problems := scrapeTargets(lp, posterLedgerTitles(true))

	w := newFileScrapeWriter(cloud, o.Force, o.Upload)
	w.localRoot = localRoot
	w.auditRepair = lp.AuditRepair
	wrote = w.localDirs
	w.markHandled = func(p string) {
		if st, ok := stampOfPath(p); ok {
			markUploadedStamp(h.DB, p, st)
		}
	}
	rep := &jobScrapeReporter{}
	// 每个片目独立writer/session，结束后合并账单。
	where := "本地媒体库"
	if o.Upload {
		where += "，并上传网盘"
	}
	log.Printf("[影视刮削] ▶ %s：%d 个片目（%s，%s，NFO %s · 图片 %s · Emby 提前探测 %s · 占位剧照 %s）",
		job.Title, len(targets), where, map[bool]string{true: "强制覆盖", false: "只补缺失"}[o.Force],
		onOff(o.WriteNFO), onOff(o.WriteImages), onOff(o.Probe), map[bool]string{true: "不写", false: "照写"}[o.SkipSharedStills])

	res := fileScrapeResult{}
	done, canceled := 0, false
    var aggregateMu sync.Mutex
    aggregateW,aggregateRep:=w,rep
    workers:=4;if o.Upload{workers=1} // 网盘上传继续沿用单路与既有风控
    ctx,cancel:=context.WithCancel(context.Background());defer cancel()
    batchErr:=runPipelineBatch(ctx,len(targets),workers,func(i int)error{
        tg:=targets[i]
        if aggregateRep.stopped(){aggregateMu.Lock();canceled=true;aggregateMu.Unlock();cancel();return nil}
        unlock:=lockMediaPath(filepath.Join(localRoot,filepath.FromSlash(tg.e.Key)));defer unlock()
        w:=newFileScrapeWriter(cloud,o.Force,o.Upload);w.localRoot=localRoot;w.auditRepair=lp.AuditRepair;w.markHandled=aggregateW.markHandled
        rep:=&jobScrapeReporter{}
        sess:=newScrapeSession(tc,o,w,rep)
        defer func(){aggregateMu.Lock();defer aggregateMu.Unlock();done++;aggregateW.stat.Local+=w.stat.Local;aggregateW.stat.Uploaded+=w.stat.Uploaded;aggregateW.stat.Skipped+=w.stat.Skipped;for k,v:=range w.localDirs{aggregateW.localDirs[k]=v};aggregateRep.n+=rep.n;aggregateRep.errs=append(aggregateRep.errs,rep.errs...)}()
        addProblem:=func(s string){aggregateMu.Lock();problems=append(problems,s);aggregateMu.Unlock()}
		name := tg.e.Title
		scrapeLane.set("刮削", i, len(targets), truncateStr(name, 60))
		// 片目逐个现解析（视频列表现查台账），不在开头一次性算好：
		// 全库几百部刮下来要几个小时，开头算的列表到后面早就过时了
		e := *tg.e
		if tg.hint != nil {
			e.MediaType, e.Title, e.Year, e.TmdbID = tg.hint.Kind, tg.hint.Title, tg.hint.Year, tg.hint.TmdbID
		}
		libCid := ""
		// 分享 STRM 的片目没有网盘落点（分享不是自己的）：只写本地，libCid 留空 = 不传
		if o.Upload && !isShareTitleKey(e.Key) && lp.Origin!="local" {
			root, ok := libRootNamed(libRoots, e.LibName)
			if !ok {
				addProblem(fmt.Sprintf("%s：认不出它在哪个网盘媒体库（库目录「%s」），没有刮削", name, e.LibName))
				return nil
			}
			c, err := cloudOf(root.Account)
			if err != nil {
				addProblem(fmt.Sprintf("%s：所在库的 115 账号用不了，没有刮削（%v）", name, err))
				return nil
			}
			w.ops = c
			libCid = rawLibCid(root)
		}
		t, err := ledgerScrapeTitle(tc, &e, localRoot, libCid, pick, lp.strict())
		if err != nil {
			addProblem(fmt.Sprintf("%s：%v", name, err))
			log.Printf("[影视刮削] ✗ %s：%v", name, err)
			return nil
		}
		if !t.alive() {
			addProblem(name+"：本地片目目录里已经没有 STRM（被移走或删除了）")
			log.Printf("[影视刮削] ○ %s：本地片目目录里已经没有 STRM，跳过 → %s", name, t.Dir.Local)
			return nil
		}
		start := time.Now()
		log.Printf("[影视刮削] ▶ 《%s》(%s) [tmdb=%d] %s，视频 %d 个 → %s",
			t.Title, t.Year, t.TmdbID, map[string]string{"tv": "剧集", "movie": "电影"}[t.Kind], len(t.Videos), t.Dir.Local)
		st := sess.scrapeTitleMeta(t)
		if o.Probe && (!isAutoScrapeKey(job.DedupeKey)||lp.Origin=="local") && !isShareTitleKey(t.Key) { // 分享片目不顺手探测：每次探测都要取一次分享直链
			if cfg, ok := loadEmbyRefreshCfg(); ok {
				aggregateMu.Lock();extract = append(extract, embyPathOf(cfg, t.localPath()));aggregateMu.Unlock()
			}
		}
		if t.TmdbID > 0 && !st.Gone && (len(st.Wrote) > 0 || !isAutoScrapeKey(job.DedupeKey)) {
			aggregateMu.Lock();people = append(people, personTarget{Kind: t.Kind, TmdbID: t.TmdbID, Title: t.Title, Year: t.Year});aggregateMu.Unlock()
		}
		reclaimed := scrapeCompensate(t, st.written, localRoot)
        aggregateMu.Lock()
		res.Reused += st.Reused
		res.Placeholder += st.Placeholder
		res.Reclaimed += reclaimed
        aggregateMu.Unlock()
		mark := "✓"
		if st.Failed > 0 || st.Gone {
			mark = "○"
		}
		line := fmt.Sprintf("[影视刮削] %s 《%s》：写入 %d 个", mark, t.Title, len(st.Wrote))
		if sm := st.summary(); sm != "" {
			line += " [" + sm + "]"
		}
		line += fmt.Sprintf("，已有跳过 %d", st.Skipped)
		if st.Reused > 0 {
			line += fmt.Sprintf("，复用已下载 %d", st.Reused)
		}
		if st.Placeholder > 0 {
			line += fmt.Sprintf("，占位剧照 %d 集未写", st.Placeholder)
		}
		line += fmt.Sprintf("，失败 %d，用时 %s", st.Failed, time.Since(start).Round(time.Second))
		log.Print(line)
		if reclaimed > 0 {
			log.Printf("[影视刮削] ○ 《%s》刮削期间片目（或其中几集）被移走 / 删除，已收回这次写下的 %d 个文件", t.Title, reclaimed)
		}
		if st.Gone {
			// 此前只进详细日志：任务显示完成，这部片其实只刮了一半
			addProblem(fmt.Sprintf("%s：刮削中途片目目录不见了（被整理挪走或删除），剩下的产物没写", t.Title))
		}
		// VICETK（对齐 ETK processed_log + refresh 闭环，vicetktransmark.go）：
		// 本轮写入了元数据的片目 → 写「已翻译」标记（翻译开着才记，下次跳过 AI
		// 角色翻译防重复烧 Token）+ 异步通知 Emby 刷新该条目（FullRefresh）。
		if t.TmdbID > 0 && len(st.Wrote) > 0 {
			if on, _ := vicetkPeopleRoleCfg(); on {
				if vicetkMarkTranslated(t.TmdbID, t.Kind) {
					go vicetkNotifyEmbyRefresh(t.TmdbID, t.Kind)
				}
			}
		}
        return nil
    })
    if batchErr!=nil&&batchErr!=context.Canceled{problems=append(problems,batchErr.Error())}
	scrapeLane.set("", done, progressKeep, "")
	for _, pr := range problems {
		if len(res.Problems) < scrapeMaxErrs {
			res.Problems = append(res.Problems, pr)
		}
	}

	// Emby 刷新在开头的 defer 里（scrapeEmbyRefresh）
	if len(w.localDirs) > 0 && !o.Upload {
		// 这一次没勾上传：交给监控上传（它看各库自己的上传开关）
		go func() {
			time.Sleep(2 * time.Second) // 等最后写入落盘
			monitorOnce(h)
		}()
	}

	msg := fmt.Sprintf("刮削 %d 个片目：写入本地 %d 个、上传网盘 %d 个、已存在跳过 %d 个",
		done, w.stat.Local, w.stat.Uploaded, w.stat.Skipped)
	if res.Placeholder > 0 {
		msg += fmt.Sprintf("、占位剧照未写 %d 集", res.Placeholder)
	}
	if len(extract) > 0 {
		pj, err := enqueueProbeJob(h.DB, probeJobSpec{
			Title: "Emby 提前探测：" + truncateStr(job.Title, 80), Source: "scrape", Paths: extract,
		})
		if err != nil {
			msg += "；Emby 提前探测任务没建成：" + err.Error()
		} else {
			msg += fmt.Sprintf("；已建 Emby 提前探测任务 #%d（%d 个片目，已有媒体信息的跳过，进度在任务中心）", pj.ID, len(extract))
			res.FollowJob = pj.ID
		}
	} else if o.Probe && !isAutoScrapeKey(job.DedupeKey) && done > 0 {
		if _, ok := loadEmbyRefreshCfg(); !ok {
			msg += "；没有配置 Emby，跳过提前探测"
		}
	}
	if lp.AuditRepair && !canceled {
		people = mergePersonTargets(people, lp.AuditPeople)
	}
	// 先提交刷新，再让独立人物队列读取新元数据；取消后不追加人物任务。
	refresh()
	if len(people) > 0 && !canceled && !lp.FullSyncTail {
		if pj, ok, err := enqueuePersonAfterScrapeWithAudit(h, people, lp.AuditRepair); err != nil {
			msg += "；演职人员补全任务没建成：" + err.Error()
		} else if ok {
			msg += fmt.Sprintf("；已排演职人员补全任务 #%d", pj.ID)
			res.FollowJobs = append(res.FollowJobs, pj.ID)
		}
	}
	if rep.n > 0 {
		msg += fmt.Sprintf("；%d 处出错（见任务详情 / 实时日志）", rep.n)
	}
	if len(problems) > 0 {
		msg += fmt.Sprintf("；%d 项未能刮削：%s", len(problems), truncateStr(strings.Join(problems, "；"), 200))
	}
	if canceled {
		msg = "已按要求停止；" + msg
	}
	log.Printf("[影视刮削] ■ %s", msg)
	res.Titles, res.Stat, res.Errors = done, w.stat, rep.errs
	if len(targets) == 0 && len(problems) > 0 {
		return jobOutcome{Result: res}, errors.New(strings.Join(problems, "；"))
	}
	if w.stat.Local+w.stat.Uploaded+w.stat.Skipped == 0 && rep.n > 0 && !canceled {
		return jobOutcome{Result: res}, errors.New(msg)
	}
	// 整理后刮削什么都没写（全都已有）：后台任务不留行，免得每轮整理都添一条「跳过 N 个」
	idle := job.Priority == jobPriorityBackground && w.stat.Local+w.stat.Uploaded == 0 && rep.n == 0 && len(problems) == 0
	// 有出错或没刮成的片目：记「部分失败」，不再和全部成功一样显示「完成」
	partial := rep.n > 0 || len(problems) > 0
	return jobOutcome{Message: msg, Result: res, Canceled: canceled, Idle: idle, Partial: partial}, nil
}

// localHasStrm 本地目录（含子目录）里还有没有 STRM：片目还在不在原位的判据
func localHasStrm(dir string) bool {
	if dir == "" {
		return false
	}
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".strm") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// scrapeCompensate 刮完一部后核对它还在不在原位，返回收回的文件数。
//
// 刮削不拿 taskMu（taskqueue.go），整理 / 洗版 / 深删 / 增量可能正好在这期间把片目或其中几集
// 挪走、删掉。本地 STRM 不在了，这次写下的元数据就成了孤儿 —— 留着的话空目录删不掉，
// Emby 会把只剩 NFO 和海报的壳认成一部没有视频的剧。所以：
//   - 整个片目没有 STRM 了 → 这次写的全收回；
//   - 片目还在但某集的 STRM 没了（洗版换了文件名）→ 收回那一集的 NFO / 剧照。
//
// 只删这一次写下的，此前就有的不碰（那归删片目的一方管，与改造前一致）；
// 删完沿父目录往上收空目录，止于本地媒体库根。
// 选这种「事后收拾」而不是片目锁：删改本地的入口有十几处（增量还是拿着 taskMu 删的），
// 让它们等刮削放锁，几百集的剧又能把主队列卡住
func scrapeCompensate(t scrapeTitle, written []string, localRoot string) int {
	if len(written) == 0 {
		return 0
	}
	titleAlive := t.alive()
	owner := map[string]scrapeVideo{} // 集级产物的本地路径 → 所属视频
	for _, v := range t.Videos {
		if v.Dir.Local == "" {
			continue
		}
		owner[filepath.Join(v.Dir.Local, v.Name+".nfo")] = v
		owner[filepath.Join(v.Dir.Local, v.Name+"-thumb.jpg")] = v
	}
	removed := 0
	dirs := map[string]bool{}
	for _, p := range written {
		orphan := !titleAlive
		if !orphan {
			if v, ok := owner[p]; ok && !fileExists(filepath.Join(v.Dir.Local, v.Name+".strm")) {
				orphan = true
			}
		}
		if !orphan {
			continue
		}
		if err := os.Remove(p); err == nil || os.IsNotExist(err) {
			removed++
			dirs[filepath.Dir(p)] = true
		} else {
			log.Printf("[影视刮削] ✗ 收回孤儿元数据失败 %s: %v", p, err)
		}
	}
	for d := range dirs {
		removeEmptyParents(d, localRoot)
	}
	return removed
}

// ---- 整理后自动刮削 ----

// scrapeAutoDedupe 整理后刮削的去重键：还没开始刮的几轮整理并成一个任务
const scrapeAutoDedupe = "auto"

// enqueueAutoScrape 整理完成后把本轮动过的片目丢进刮削队列就返回。
// 此前在整理任务里当场刮，一部几百集的综艺刮完才放 taskMu，这段时间整理 / 同步全在排队。
//
// refresh / verify 非空表示整理想把 Emby 刷新交给这个刮削任务；返回 true 才算交接成功，
// 否则调用方自己刷。只在刮削队列空闲时接：前面排着一大批手动刮削的话，
// 等它跑完新片要晚很久才进 Emby，不如整理当场刷
func enqueueAutoScrape(db *gorm.DB, jobs []scrapeJob, cfg scrapeCfg, refresh, verify []string) (handedOff bool) {
	p := &localScrapeParams{Scrape: cfg.opts(), Hints: map[string]scrapeHint{},OrganizeSteps:map[string]bool{"emby":orgStepEnabled("emby"),"translate":orgStepEnabled("translate"),"probe":orgStepEnabled("probe")}}
	for _, j := range jobs {
		p.Keys = append(p.Keys, j.Key)
		p.Hints[j.Key] = scrapeHint{Kind: j.Kind, Title: j.Title, Year: j.Year, TmdbID: j.TmdbID}
	}
	return enqueueAutoScrapeJob(db, p, refresh, verify)
}

// enqueueAutoScrapeJob 整理后 / 同步后两种自动刮削共用的入队：按 Origin 分去重键与来源，
// 各自并成一个排队任务（mergeAutoScrape），任务中心看得出是谁触发的
func enqueueAutoScrapeJob(db *gorm.DB, p *localScrapeParams, refresh, verify []string) (handedOff bool) {
	p.Keys = normalizeTitleKeys(p.Keys)
	if len(refresh) > 0 && scrapeLaneIdle(db) {
		p.EmbyRefresh, p.EmbyVerify = refresh, verify
	}
	dedupe, source, who := scrapeAutoDedupe, "organize", "整理"
	if p.Origin == scrapeOriginSync {
		dedupe, source, who = scrapeSyncDedupe, "incr", "增量同步"
	}
	job, err := enqueueJob(db, jobSpec{
		Kind: jobKindScrape, Title: autoScrapeTitle(p), DedupeKey: dedupe,
		Source: source, Priority: jobPriorityBackground,
		Params: jobParams{Local: p}, Merge: mergeAutoScrape,
	})
	if err != nil {
		log.Printf("[影视刮削] ✗ %s后刮削入队失败: %v", who, err)
		return false
	}
	tail := ""
	if len(p.EmbyRefresh) > 0 {
		tail = "，刮完再刷 Emby"
	}
	log.Printf("[影视刮削] 已排队：%s后续刮削共 %d 个片目（任务 #%d，独立于%s执行%s）；入队不代表刮削完成", who, len(p.Keys), job.ID, who, tail)
	wakeJobWorker()
	return len(p.EmbyRefresh) > 0
}

// scrapeLaneIdle 刮削队列上没有正在跑的任务，也没有排在自动刮削前面的
// （手动刮削优先级更高，会插到它前面；另一种自动刮削同是后台优先级、一般很小，不算）
func scrapeLaneIdle(db *gorm.DB) bool {
	if id, _ := scrapeLane.current(); id != 0 {
		return false
	}
	var n int64
	db.Model(&model.TaskJob{}).
		Where("kind = ? AND status = ? AND dedupe_key NOT IN ?", jobKindScrape, jobQueued,
			[]string{scrapeAutoDedupe, scrapeSyncDedupe}).
		Count(&n)
	return n == 0
}

// ---- 增量同步后自动刮削 ----
//
// 整理写出的 STRM 不经过增量（事件被抑制，整理自己刮），所以增量新写的 STRM 都是外部变更：
// 手机上传、网页端拖进媒体库。scrape.auto_after_sync 开着时把它们所在的片目交给刮削队列，
// 执行器与整理后刮削是同一个（execScrapeJob）。全量不接：首次全量就是整库，存量交给媒体信息补全。

const (
	// scrapeSyncDedupe 同步后刮削的去重键：还没开始刮的几轮增量并成一个任务
	scrapeSyncDedupe = "sync"
	// scrapeOriginSync localScrapeParams.Origin：增量同步交过来的
	scrapeOriginSync = "sync"
	// syncScrapeMaxTitles 一轮增量最多交给刮削的片目数。网页端把一个大目录整体拖进媒体库时
	// 一轮能冒出上百部，自动刮这么多没人盯着；超出的交给媒体信息补全或海报墙
	syncScrapeMaxTitles = 50
)

// isAutoScrapeKey 整理后 / 同步后的自动刮削任务
func isAutoScrapeKey(k string) bool { return k == scrapeAutoDedupe || k == scrapeSyncDedupe }

// syncScrapeKeys 本轮新写的 STRM（台账相对路径）→ 片目 key（去重排序）。
// 按当前分类规则归不进片目的（用户自己的目录结构、分类改过）计入 outside，不刮
func syncScrapeKeys(layout libCategoryLayout, rels []string) (keys []string, outside int) {
	seen := map[string]bool{}
	for _, r := range rels {
		key, _, _, _, ok := layout.titleOf(r)
		if !ok {
			outside++
			continue
		}
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys, outside
}

// enqueueSyncScrape 增量同步收尾：本轮新写的 STRM 所在片目入刮削队列。
// refresh 是增量本来要刷的 Emby 目录（本地绝对路径，可空）；返回 true 表示刷新交给了刮削任务，
// 增量不必再刷（刮完只刷一次，Emby 第一次扫到时 NFO 已经在了）
//
// 每个「不刮」的分支都要留下一行原因：改造前这里全是静默 return false，
// 用户看到的是「STRM 都生成了，刮削一行日志都没有」，无法判断是没开开关、
// 库设成了只手动刮，还是 TMDB 没配 —— 只能挨个去翻设置页对照
func enqueueSyncScrape(db *gorm.DB, rels []string, refresh string) (handedOff bool) {
	if len(rels) == 0 {
		return false
	}
	cfg := loadScrapeCfg()
	// VICETK：触发时机下拉——选了「自动整理后」就不在生成 Strm 后触发
	if cfg.ScrapeWhen == "organize" {
		log.Printf("[影视刮削] ○ 本轮新建 %d 个 STRM，但不自动刮：触发时机设成了「自动整理后」。"+
			"要在生成 STRM 后也刮，把它改成「两者」", len(rels))
		return false
	}
	policy := loadLibScrapePolicy()
	if !policy.any(libScrapeAuto) {
		log.Printf("[影视刮削] ○ 本轮新建 %d 个 STRM，但不自动刮：没有任何媒体库设成「自动刮新片」。"+
			"到「账号与媒体库」的库卡片上改，或手动点海报墙的刮削", len(rels))
		return false
	}
	if !(cfg.WriteNFO || cfg.WriteImages) {
		log.Printf("[影视刮削] ○ 本轮新建 %d 个 STRM，但不自动刮：NFO 与图片都没勾，没有可写的内容", len(rels))
		return false
	}
	if cfg.LocalRoot == "" {
		log.Printf("[影视刮削] ○ 未配置本地媒体库根目录，跳过同步后刮削")
		return false
	}
	if _, err := loadTmdbClient(); err != nil {
		log.Printf("[影视刮削] ○ TMDB 未配置，跳过同步后刮削: %v", err)
		return false
	}
	all, outside := syncScrapeKeys(loadLibCategoryLayout(), rels)
	if outside > 0 {
		log.Printf("[影视刮削] ○ 本轮增量有 %d 个新 STRM 不在当前分类目录下的片目里，不自动刮削", outside)
	}
	// 只刮「自动刮新片」的库（libopts.go）
	var keys []string
	var manual []string
	for _, k := range all {
		if policy.autoScrapes(k) {
			keys = append(keys, k)
		} else {
			manual = append(manual, k)
		}
	}
	if len(keys) == 0 {
		if len(manual) > 0 {
			log.Printf("[影视刮削] ○ 本轮新建的 %d 个片目所在库设成了「只手动刮」或「不刮」，不自动刮：%s",
				len(manual), truncateStr(strings.Join(manual, "、"), 200))
		}
		return false
	}
	if len(keys) > syncScrapeMaxTitles {
		log.Printf("[影视刮削] ⚠ 本轮增量新增 %d 个片目，超过自动刮削上限 %d，只刮前 %d 个；"+
			"其余请用「影视刮削 → 媒体信息」的媒体信息补全或海报墙刮削", len(keys), syncScrapeMaxTitles, syncScrapeMaxTitles)
		keys = keys[:syncScrapeMaxTitles]
	}
	var r []string
	if refresh != "" {
		r = []string{refresh}
	}
	p := &localScrapeParams{Keys: keys, Scrape: cfg.opts(), Origin: scrapeOriginSync}
	return enqueueAutoScrapeJob(db, p, r, nil)
}

// scrapeEmbyRefresh 刮削收尾刷 Emby：这次写过元数据的目录，加上整理交过来的。
// 整理交过来的那部分整理自己没刷，所以刮削出错、被停下、什么都没写都得刷
func scrapeEmbyRefresh(lp *localScrapeParams, wrote map[string]bool) {
	set := map[string]bool{}
	for d := range wrote {
		set[d] = true
	}
	if lp != nil {
		for _, d := range lp.EmbyRefresh {
			set[d] = true
		}
	}
	dirs := make([]string, 0, len(set))
	for d := range set {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		return
	}
	sort.Strings(dirs)
	var verify []string
	// 只有整理交过来的刷新才是入库，要回查（回查确认后按全局「轨道探测」自动探）；
	// 手动刮削只补元数据，不回查，探不探只由这一次的 Probe 决定（execScrapeJob 另建探测任务）
	ingest := false
	if lp != nil {
		verify = lp.EmbyVerify
		ingest = len(lp.EmbyRefresh) > 0 || len(lp.EmbyVerify) > 0
	}
	if lp != nil && lp.Origin == scrapeOriginSync {
		notifyEmbyIncremental(dirs, embyRefreshAdded, false)
		return
	}
	scrapeEmbyNotify(dirs, ingest, verify...)
}

// scrapeEmbyNotify 测试替身的缝
var scrapeEmbyNotify = func(dirs []string, ingest bool, verify ...string) {
	notifyEmbyPathsWith(dirs, embyRefreshAdded, ingest, verify...)
}

// mergeAutoScrape 排着的整理后刮削还没开始，又来一轮：片目取并集，选项以新的为准
func mergeAutoScrape(prev, next jobParams) (jobParams, string) {
	out := next
	if prev.Local == nil || next.Local == nil {
		return out, autoScrapeTitle(next.Local)
	}
	lp := *next.Local
	lp.Keys = normalizeTitleKeys(append(append([]string{}, prev.Local.Keys...), next.Local.Keys...))
	lp.AuditPeople = mergePersonTargets(prev.Local.AuditPeople, next.Local.AuditPeople)
	lp.Hints = map[string]scrapeHint{}
	for k, v := range prev.Local.Hints {
		lp.Hints[k] = v
	}
	for k, v := range next.Local.Hints {
		lp.Hints[k] = v
	}
	// 上一轮交过来的 Emby 刷新不能丢：那一轮整理没自己刷
	lp.EmbyRefresh = dedupeStrings(append(append([]string{}, prev.Local.EmbyRefresh...), next.Local.EmbyRefresh...))
	lp.EmbyVerify = dedupeStrings(append(append([]string{}, prev.Local.EmbyVerify...), next.Local.EmbyVerify...))
	out.Local = &lp
	return out, autoScrapeTitle(&lp)
}

// autoScrapeTitle 「整理后刮削《片名》等 N 部」/「同步后刮削《片名》等 N 部」
func autoScrapeTitle(p *localScrapeParams) string {
	prefix := "整理后刮削"
	if p.strict() {
		prefix = "同步后刮削"
	}
	if p == nil || len(p.Keys) == 0 {
		return prefix
	}
	// 同步后的没有 Hints：片名从目录名里摘（去掉 {tmdbid=…} 与年份）
	name, _, _ := parseTitleDir(titleKeyName(p.Keys[0]))
	if isSoloTitleKey(p.Keys[0]) {
		name, _, _ = soloTitleParse(titleKeyName(p.Keys[0]))
	}
	if h, ok := p.Hints[p.Keys[0]]; ok && h.Title != "" {
		name = h.Title
	}
	s := prefix + "《" + truncateStr(name, 40) + "》"
	if len(p.Keys) > 1 {
		s += fmt.Sprintf("等 %d 部", len(p.Keys))
	}
	return s
}
