package api

import (
 "errors"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"github.com/mozillazg/go-pinyin"
)

// ==================== 整理引擎 ====================

// OrganizeResult 整理单个文件的结果
type OrganizeResult struct {
	FileName  string `json:"file_name"`
	Status    string `json:"status"` // success, skipped, failed, exists
	TmdbID    int    `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      string `json:"year"`
	MediaType string `json:"media_type"` // movie, tv
	Category  string `json:"category"`
	TargetDir string `json:"target_dir"`
	Message   string `json:"message"`
}

// OrgConfig 整理配置（从数据库加载）
type OrgConfig struct {
	Unrecognized string `json:"-"`
	Pending      string `json:"pending"`   // 扫描根：转存/待整理目录 cid（loadOrgConfig 取 share.folder；重新整理等场景会换成别的目录）
	Library      string `json:"library"`   // 我的影视库 cid（整理后最终归宿）
	Existing     string `json:"existing"`  // 已存在目录 cid（洗版重复）
	Redundant    string `json:"redundant"` // 冗余目录 cid（识别失败等）
	// ManualConfirm 人工确认：识别完只登记「待确认」记录、文件原地不动，
	// 用户在整理记录里确认（或改指定 TMDB 条目）之后才继续后面的流水线
	ManualConfirm bool `json:"manual_confirm"`
	// NoTwinHold 关掉「同名待确认」（twinHold）：TMDB 上同名同分时照旧取相关度第一的。
	// 反着存是为了老配置里没有这个键时默认开着
	NoTwinHold bool `json:"no_twin_hold"`
	// WashAsk 洗版待确认：手动提交（订阅以外）的内容判输时先不移「已存在」，停下来问要不要强制洗版（orgwashask.go）
	WashAsk  bool   `json:"wash_ask"`
	MinSize  int64  `json:"-"` // MB，loadOrgConfig 从「识别规则」配置注入
	ShareCid string `json:"-"` // 转存/待整理目录 cid（loadOrgConfig 注入，等于它给的 Pending；扫描根被换成别处时它仍是保护子树）
	// OtherLibs 附加媒体库（full.extra_libs，libroots.go）。分类规则写了 library 的整理进它们（classify）；
	// 同时和工作区根一样是保护子树：库根本身不被当条目整理、不被空目录清理删掉
	OtherLibs []string `json:"-"`
	// SubLibs 绑定了媒体库的转存子目录（stagingsub.go）：子目录 cid → 绑定。
	// 子目录也是工作区根（不当条目、不被清理）；扫描根换成它时 classify 按它选库
	SubLibs map[string]stagingLib `json:"-"`
	// SelfLibs 自己整理的库（libopts.go，库 cid）：仍在 OtherLibs 里当保护子树，但不是整理的落点
	SelfLibs map[string]bool `json:"-"`
	// Fallback 「默认放这里」的库 cid：没写 library 的规则落进它（libOpts.fallbackOf）。
	// 和 Library（首个库）分开：首个库可以是自己整理的，整理记录 LibCid 记空仍指首个库
	Fallback string `json:"-"`

	// ---- 媒体库表（V2，orgconfigv2.go）：一个库一套配置，放进哪个库的转存文件夹就整理进哪个库 ----
	// LibID 这套配置是哪个库的（0 = 老口径的配置）
	LibID uint `json:"-"`
	// Account 这个库在哪个 115 账号上（0 = 主账号）
	Account uint `json:"-"`
	// SchemeID 用哪套分类方案；0 且 !Flat 时按方案「默认」（老口径）
	SchemeID uint `json:"-"`
	// Flat 不分类：整理直接放进库的网盘目录下（库没选分类方案）
	Flat bool `json:"-"`
	// PinLib 一律整理进 Library，不按分类规则的 library / 来源子目录换库（V2 的库配置都是这样）
	PinLib bool `json:"-"`
	// LibLocal 库的本地目录（媒体根下，可以多级）
	LibLocal string `json:"-"`
}

// workspaceRootCids 整理引擎永不当条目处理的根：媒体库（全部）、待整理、已存在、冗余、转存
func (cfg *OrgConfig) workspaceRootCids() map[string]bool {
	out := map[string]bool{}
	for _, cid := range append([]string{cfg.Library, cfg.Existing, cfg.Redundant, cfg.Unrecognized, cfg.Pending, cfg.ShareCid}, cfg.OtherLibs...) {
		if cid != "" {
			out[cid] = true
		}
	}
	for cid := range cfg.SubLibs {
		out[cid] = true
	}
	return out
}

// orgCtx 一次整理运行的上下文：引擎各函数共用的只读配置 + 落盘出口。
// 此前这些是 6 个位置参数逐层传递，加上 sink 之后签名已经不可读
type orgCtx struct {
	ops    *pan115Ops
	cfg    *OrgConfig
	tc     *TmdbClient
	rules  []ReplaceRule
	libAbs string     // 库根绝对路径（去重的网盘验证用；OpenAPI 通道取不到则为空）
	sink   *orgSink   // 落盘出口：STRM / 附属文件 / 刮削目标 / 整理记录
	pruner *dirPruner // 搬空之后的空文件夹清理（收尾统一 flush）
	onLog  func(string)

	// forced 人工确认/改指定时直接用这个条目，跳过 TMDB 识别（也就不会再停下来等确认）
	forced *TmdbMedia
	// mediaType VICETK: 本条目识别出的媒体类型（classify 时写入），共享待整理模式的
	// 跨库路由用它查 vicetk.type_lib_map（vicetkshared.go）
	mediaType string
	// dupChoice 撞名的几份用户选了什么（fid → keep / drop / A..Z，见 orgdup.go）；确认时从记录上读
	dupChoice map[string]string
	// held fid → 它所在的待确认记录。顶层条目在整理开始时一次列完，
	// 本轮里新停下来的条目也要登记进来，否则同前缀的兄弟散文件会被当成新条目再识别一遍
	held map[string]*awaitingRef
	// handled 本轮已经被别的条目顺带处理掉的 fid（同前缀散文件批量入库）。
	// 顶层清单是开头列好的快照，不跳过的话兄弟文件会被当成新条目再整理一次，
	// 这时网盘里已经有同一份文件，于是被判「已存在」搬走
	handled map[string]bool

	// absOf 各媒体库的网盘绝对路径（enterLib 按需取，首个是构造时给的主库 libAbs）
	absOf map[string]string

	// probes 读取媒体信息的会话（mediaprobe.go）：同一部的散文件兄弟集共用，同版本只读一集
	probes    *probeSession
	probesFor string

	// top 正在处理的顶层条目名（processEntry 第 0 层设置）：容器目录里的子目录、
	// 同前缀的兄弟散文件要靠它认来源链接（分享转存只记了顶层条目名）
	top string
	// washChoice 洗版待确认上用户的回答（orgwashask.go）：force = 强制洗版（洗版换成 forceWashStrategy），
	// skip = 不洗版（不再问，新的移进「已存在」文件夹）；空 = 还没问过，开着 wash_ask 时判输的照常停下来问
	washChoice string
	// keepSource 源目录里还有别的待确认记录的文件（确认时剔掉了，confirmOne）：收尾不收拾源目录、不整目录搬走
	keepSource bool
}

// washStrategyFor 这一部用哪条洗版策略：用户确认过「强制洗版」的换成 forceWashStrategy
func (c *orgCtx) washStrategyFor(mediaType, category string) *washStrategy {
 if !orgStepEnabled("wash"){return nil}
	if c.washChoice == washChoiceForce {
		c.onLog("⚡ 已确认强制洗版：不看洗版策略，库里同一部电影 / 同一集原有的版本进 115 回收站")
		return forceWashStrategy()
	}
	return matchWashStrategy(mediaType, category)
}

// probeSessionFor 这一部影视的读取会话（没开读取媒体信息时为 nil，nil 会话什么都不做）
func (c *orgCtx) probeSessionFor(media *TmdbMedia) *probeSession {
	key := fmt.Sprintf("%s:%d", media.MediaType, media.TmdbID)
	if c.probes == nil || c.probesFor != key {
		c.probes, c.probesFor = newProbeSession(c.ops, media.MediaType, c.onLog), key
	}
	return c.probes
}

// classify 分类，并选定这个条目落进哪个媒体库：先看来源（扫描根是绑定了库的转存子目录，stagingsub.go），
// 再看命中规则的 library（libroots.go），都没有进主库。分类目录照常按规则算，来源只换库。
// sink 切过去、ctx.libAbs 换成那个库的路径。之后的 ensurePath / 洗版 / 落盘都用 libCid()。
// 库认不出时返回错误，调用方要在任何网盘写之前停下
func (c *orgCtx) classify(media *TmdbMedia) (string, error) {
	// VICETK: 记录识别出的媒体类型，共享待整理模式的跨库路由要查映射表（vicetkshared.go）
	if !orgStepEnabled("classify") { c.enterLib(c.cfg.Library);return categoryFlat,nil }
	enrichRegionForSorting(media)
	c.mediaType = media.MediaType
	if category, matched, err := c.globalSortingTarget(media); matched || err != nil {
		return category, err
	}
	// VICETK: 分类记忆 —— 同一部片整理过就沿用上次的库与分类，不走分类规则（organizememory.go）。
	// 记忆失效或没整理过时照常走规则引擎；不做网盘探测，目标目录没了由 ensurePath 失败自然回退。
	if mem := vicetkRecallCategoryMemory(media.TmdbID, media.MediaType); mem != nil && !sortingPolicyActive(c.cfg) {
		if cid, bySource, err := c.pickLibByMemory(mem); err == nil {
			c.enterLib(cid)
			c.sink.bySource = bySource
			log.Printf("[VICETK记忆] ✓ %s (TMDb %d) 沿用上次分类：%s", media.Title, media.TmdbID, mem.TargetDir)
			return mem.Category, nil
		}
		log.Printf("[VICETK记忆] ○ %s 记忆选库失败，改走分类规则", media.Title)
	}
	category, val := classifyTargetFor(c.cfg, media)
	cid, bySource, err := c.pickLib(val)
	if err != nil {
		return category, err
	}
	c.enterLib(cid)
	c.sink.bySource = bySource
	return category, nil
}

// vicetkPickLibByMemory VICETK: 按记忆落库 —— 记忆里认得的库直接用，不再走规则的 library 段。
// bySource 传 false：这不是「来源子目录定的库」，重新整理时来源变化不影响沿用
func (c *orgCtx) pickLibByMemory(mem *vicetkMemoryResult) (cid string, bySource bool, err error) {
	if mem.LibID != 0 || strings.TrimSpace(mem.LibCid) != "" {
		libs := loadLibraries()
		for _, l := range libs {
			if (mem.LibID != 0 && l.ID == mem.LibID) ||
				(mem.LibID == 0 && libKeyOf(l) == strings.TrimSpace(mem.LibCid)) {
				return sinkLibCid(c.cfg, l.Cid), false, nil
			}
		}
		return "", false, errNoOrganizeLib
	}
	// 老记录 LibCid 空 = 主库（首个库）：V2 里主库可能不是 cfg.Library，按 PinLib 口径
	if c.cfg.PinLib {
		return c.cfg.Library, false, nil
	}
	return c.cfg.Library, false, nil
}

// pickLib 选库：来源子目录 > 规则 library > 主库。bySource 表示是按来源定的（记进整理记录，重新整理沿用）
func (c *orgCtx) pickLib(ruleVal string) (cid string, bySource bool, err error) {
	// VICETK: 统一待整理模式 —— PinLib 时若开了共享待整理目录，按识别结果跨库分流
	// （ruleVal 来自分类规则的 library 键；没有则查 vicetk.type_lib_map 媒体类型映射；
	//   都没有才保持 PinLib 原行为）。见 vicetkshared.go。
	if c.cfg.PinLib && vicetkSharedPendingEnabled() && c.cfg.Pending == vicetkSharedPendingCID() {
		mediaType := "movie"
		if c.mediaType != "" {
			mediaType = c.mediaType
		}
		if routeVal, ok := vicetkRouteLibFor(c.cfg, mediaType, ruleVal); ok {
			cid, err = c.ruleLib(routeVal)
			return cid, false, err
		}
	}
	if c.cfg.PinLib {
		return c.cfg.Library, false, nil // 放进哪个库的转存文件夹就整理进哪个库（V2）
	}
	if cid, ok, err := sourceLibOf(c.cfg); ok || err != nil {
		return cid, ok, err
	}
	cid, err = c.ruleLib(ruleVal)
	return cid, false, err
}

// ruleLib 分类规则的库值 → 库 cid
func (c *orgCtx) ruleLib(val string) (string, error) {
	return ruleLibOf(c.cfg, c.sink, val)
}

// ruleLibOf 分类规则的库值 → 库 cid。没写就是主库，不为它解析任何库名。
// 库名取自 sink（与落盘同源，一轮只解析一次）
func ruleLibOf(cfg *OrgConfig, sink *orgSink, val string) (string, error) {
	if strings.TrimSpace(val) == "" {
		fb := cfg.Fallback
		if fb == "" && !cfg.SelfLibs[cfg.Library] {
			fb = cfg.Library // 手搭的配置（测试、老调用方）没填 Fallback：首个库
		}
		if fb == "" {
			return "", errNoOrganizeLib
		}
		return fb, nil
	}
	cids := append([]string{cfg.Library}, cfg.OtherLibs...)
	roots := make([]libRoot, 0, len(cids))
	for _, cid := range cids {
		roots = append(roots, libRoot{Cid: cid, Name: sink.libNameOf(sinkLibCid(cfg, cid)), Self: cfg.SelfLibs[cid], Default: cid == cfg.Fallback})
	}
	return pickRuleLib(val, roots)
}

// sinkCid sink 里主库记作空：cfg.Library 与 sink.libCid 在测试里可能对不上，主库一律按空传
func (c *orgCtx) sinkCid(cid string) string { return sinkLibCid(c.cfg, cid) }

func sinkLibCid(cfg *OrgConfig, cid string) string {
	if cid == cfg.Library {
		return ""
	}
	return cid
}

// recordLibOK 记录所在的媒体库还在配置里、而且还由本站整理（空 = 首个库，总在配置里）。
// 改成自己整理的库不再接受重新整理：那会往里放东西、改名，和「本站不碰」对不上
func recordLibOK(cfg *OrgConfig, libCid string) bool {
	if libCid == "" {
		libCid = cfg.Library
	}
	if cfg.SelfLibs[libCid] {
		return false
	}
	if libCid == cfg.Library {
		return true
	}
	for _, c := range cfg.OtherLibs {
		if c == libCid {
			return true
		}
	}
	return false
}

// enterLib 切到某个媒体库（空 = 主库）。每个条目识别前先切回主库，免得沿用上一个条目的库
func (c *orgCtx) enterLib(cid string) {
	if c.absOf == nil {
		c.absOf = map[string]string{c.cfg.Library: c.libAbs}
	}
	if cid == "" {
		cid = c.cfg.Library
	}
	c.sink.useLib(c.sinkCid(cid))
	c.sink.bySource = false // classify 选完库再按来源标上
	abs, ok := c.absOf[cid]
	if !ok {
		if c.ops != nil && c.ops.cookie != "" {
			if c.ops.acct != acctMain {
				abs, _ = acctDirAbs(c.ops.cookie, cid) // 别的账号不写路径缓存（account115.go）
			} else {
				abs = absPathOf(c.ops.cookie, cid)
			}
		}
		c.absOf[cid] = abs
	}
	c.libAbs = abs
}

// libName 当前条目落进的媒体库的目录名（台账前缀；洗版、撞名都只比这个库里的）
func (c *orgCtx) libName() string {
	return c.sink.libNameOf(c.sink.cur)
}

// libCid 当前条目落进的媒体库 cid
func (c *orgCtx) libCid() string {
	if c.sink != nil && c.sink.cur != "" {
		return c.sink.cur
	}
	return c.cfg.Library
}

// holdable 这一条要不要停下来等人工确认
func (c *orgCtx) holdable() bool {
	return c.cfg.ManualConfirm && c.forced == nil
}

// aiHold AI 判定的结果按「AI 增强识别 → 判定后」的设置要不要停下来等确认；
// 要停返回原因（同时把这条标成 AI 停下的，见 OrganizeRecord.HoldAI），不停返回空
func (c *orgCtx) aiHold(media *TmdbMedia) string {
	if c.forced != nil {
		return ""
	}
	reason := aiHoldReason(loadAIRecognizeCfg(), media)
	if reason != "" {
		c.sink.recog.holdAI = true
	}
	return reason
}

// twinHold TMDB 上有同名同分的另一部（choose 记在 media.Twins）：分不出是哪一部，
// 不管「人工确认」开关都停下来等人确认；要停返回给人看的原因（同时标成同名停下的，见 OrganizeRecord.HoldTwin）
func (c *orgCtx) twinHold(media *TmdbMedia) string {
	if c.forced != nil || media == nil || len(media.Twins) == 0 || c.cfg.NoTwinHold {
		return ""
	}
	c.sink.recog.holdTwin = true
	return twinHoldReason(media) + "，请确认是哪一部：是暂定这部点「确认入库」，不是就「改指定」"
}

// twinHoldReason 「TMDB 上同名的有 2 部：……。名字里没有能区分的年份」
func twinHoldReason(media *TmdbMedia) string {
	labels := []string{tmdbTwin{ID: media.TmdbID, Title: media.Title, Year: media.Year}.label() + "（暂定）"}
	for _, t := range media.Twins {
		labels = append(labels, t.label())
	}
	return fmt.Sprintf("TMDB 上同名的有 %d 部：%s。名字里没有能区分的年份", len(labels), strings.Join(labels, "、"))
}

// withPending 换一个扫描根（转存目录兜底扫描用），其余配置不变
func (c *orgCtx) withPending(cfg *OrgConfig) *orgCtx {
	n := *c
	n.cfg = cfg
	return &n
}

// renameTpl 全局重命名模板（ensureRenameTpl 加载，两条整理引擎入口都会调用）
var renameTpl *RenameConfig

// ensureRenameTpl 加载重命名模板：用户配置（org-rename）优先，缺失或解析失败
// 回退默认模板。此前只在 runOrganizeEngine 里初始化，转存触发的
// 转存触发的整理入口不经过它 → renameBeforeMove 解引用 nil panic（两条入口已合成一条）
func ensureRenameTpl() {
	renameTpl = defaultRenameConfig()
	if v := modelSettingValue("org-rename"); v != "" {
		var saved RenameConfig
		if json.Unmarshal([]byte(v), &saved) == nil {
			mergeRenameConfig(renameTpl, &saved)
		}
	}
}

// RenameConfig 重命名配置
type RenameConfig struct {
	MovieFolder string `json:"movie_folder"` // 电影文件夹命名规则
	MovieFile   string `json:"movie_file"`   // 电影文件命名规则
	TVFolder    string `json:"tv_folder"`    // 电视剧文件夹命名规则
	TVFile      string `json:"tv_file"`      // 电视剧文件命名规则
}

// defaultRenameConfig 是唯一内置方案。界面只允许在此基础上自定义，不再维护多套预设，
// 避免前后端默认值漂移后同一份资源在不同入口得到不同路径。
func defaultRenameConfig() *RenameConfig {
	return &RenameConfig{
		MovieFolder: "{title}({year}).{tmdbid={tmdb_id}}",
		MovieFile:   "{title}<.{en_title.replace('.', ' ')}>.{year}<.{resource_type}><.{resource_effect.replace('.', ' ')}><.{resource_pix}><.{video_encode}><.{audio_encode}>{ext}",
		TVFolder:    "{title}({year}).{tmdbid={tmdb_id}}/Season {season_num}",
		TVFile:      "{title}<.{en_title.replace('.', ' ')}>.{season_episode}<.{resource_pix}><.{fps}><.{resource_version}><.{resource_source}><.{resource_type}><.{resource_effect}><.{video_encode}><.{audio_encode}>{ext}",
	}
}

func mergeRenameConfig(dst, src *RenameConfig) {
	if src.MovieFolder != "" {
		dst.MovieFolder = src.MovieFolder
	}
	if src.MovieFile != "" {
		dst.MovieFile = src.MovieFile
	}
	if src.TVFolder != "" {
		dst.TVFolder = src.TVFolder
	}
	if src.TVFile != "" {
		dst.TVFile = src.TVFile
	}
}

// loadOrgConfig 从数据库加载整理配置
// loadOrgConfig 加载整理配置（yaml 优先 DB 回退）；
// 影视库不再单独配置，直接使用全量同步配置的媒体库 cid
func (h *Handler) loadOrgConfig() (*OrgConfig, error) {
	// 媒体库表里有库：一个库一套配置（orgconfigv2.go）。这里给只要「一套配置」的老调用方：主号第一个要整理的库
	if libs := loadLibraries(); len(libs) > 0 {
		return h.defaultOrgConfig(libs)
	}
	return h.loadOrgConfigLegacy()
}

// loadOrgConfigLegacy 媒体库表还空（迁移前、测试）时的老口径：一个转存目录 + 分类规则选库
func (h *Handler) loadOrgConfigLegacy() (*OrgConfig, error) {
	var cfg OrgConfig
	if v := h.getSettingValue("org-basic"); v != "" {
		json.Unmarshal([]byte(v), &cfg)
	}
	// 最小体积在「识别规则」页（识别前的过滤），不在 org-basic 里
	cfg.MinSize = loadRecognizeConfig().MinSize
	// 扫描根 = 转存/待整理目录（share.folder）。org-basic 里老的 pending 字段不再读，见 stagingdir.go
	cfg.Pending = h.shareFolderCid()
	if cfg.Pending == "" {
		return nil, fmt.Errorf("未配置转存/待整理目录")
	}
	if cfg.Existing == "" {
		return nil, fmt.Errorf("未配置已存在文件夹")
	}
	if cfg.Redundant == "" {
		return nil, fmt.Errorf("未配置冗余文件夹")
	}
	// 影视库 = 全量同步配置的主媒体库 cid；全量未配置时兼容旧的 org-basic.library
	fullCfg := h.loadFullSyncCfg()
	if fullCfg.Cid != "" {
		cfg.Library = fullCfg.Cid
	}
	cfg.OtherLibs = fullCfg.otherLibCids()
	cfg.SubLibs = stagingLibMap(loadStagingLibs())
	opts := loadLibOpts()
	cfg.SelfLibs = opts.selfCids()
	if cfg.Library == "" {
		return nil, fmt.Errorf("未配置媒体库目录（请到「账号与媒体库」完成配置）")
	}
	cids := fullCfg.libCids()
	if len(cids) == 0 {
		cids = []string{cfg.Library} // 全量没配、用的是老 org-basic.library
	}
	if cfg.Fallback = opts.fallbackOf(cids); cfg.Fallback == "" {
		return nil, errNoOrganizeLib
	}
	// 转存与待整理已是同一个目录；ShareCid 留着是因为引擎里「转存目录是保护子树，
	// 除非它就是扫描根」那几处判断还认它（fileorganize 把扫描根换成别的目录时仍要护住它）
	cfg.ShareCid = cfg.Pending
	return &cfg, nil
}

// nilSprint fmt.Sprint(map 缺键) 会得到 "<nil>"（OpenAPI 通道列表无 sha/pc 键），
// 统一归一为空串，避免 "<nil>" 字面量进入台账造成误比对
func nilSprint(v interface{}) string {
	s := fmt.Sprint(v)
	if s == "<nil>" {
		return ""
	}
	return s
}

// orgAttachmentExts 整理时随视频同行的附件后缀（字幕/元数据/图片）。
// .idx/.sup/.xml 与 classifyFile 的字幕/NFO 分类对齐——此前缺它们：
// VobSub 的 .idx 随视频移动却不跟随改名，基名分裂后字幕不可用
var orgAttachmentExts = map[string]bool{
	".ass": true, ".srt": true, ".ssa": true, ".sub": true, ".vtt": true, ".smi": true,
	".idx": true, ".sup": true, ".xml": true,
	".nfo": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
}

// orgAttachmentImageExts 附件中的图片后缀
var orgAttachmentImageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
}

// orgMetaFixedNames 标准元数据基名：随视频移动到目标目录但保持原名——
// Kodi/Emby 按 poster.jpg/fanart.jpg/tvshow.nfo 等固定名识别，跟随视频
// 改名会让它们失效
var orgMetaFixedNames = map[string]bool{
	"poster": true, "fanart": true, "backdrop": true, "banner": true,
	"folder": true, "cover": true, "logo": true,
	"海报": true, "封面": true,
	"tvshow": true, // tvshow.nfo（剧集级元数据，固定名）
}

// orgMetaFixedName 是否为"随行不改名"的标准元数据文件
func orgMetaFixedName(base, ext string) bool {
	if ext == ".nfo" {
		return orgMetaFixedNames[base]
	}
	if orgAttachmentImageExts[ext] {
		return orgMetaFixedNames[base]
	}
	return false
}

// moveSiblingAttachments 把与视频同目录的附件（字幕/nfo/图片）随视频一起移动，
// 并把与视频同名的字幕重命名为视频新名（播放器按视频名匹配外挂字幕）。
// 返回真正搬走的附件及其最终文件名——一条龙落盘要据此把字幕/NFO 下到本地
func moveSiblingAttachments(ops *pan115Ops, pendingCid, videoOldBase, videoNewBase, targetCid string, rename bool, onLog func(string)) []remoteFile {
	if pendingCid == "" {
		return nil
	}
	entries, _, err := ops.listEntries(pendingCid, 0)
	if err != nil {
		onLog(fmt.Sprintf("✗ 收集随行附件失败: %v", err))
		return nil
	}
	moved := 0
	var movedFiles []remoteFile
	for _, e := range entries {
		if fmt.Sprint(e["f"]) != "1" { // 只看文件
			continue
		}
		name := fmt.Sprint(e["n"])
		ext := strings.ToLower(pathExt(name))
		if !orgAttachmentExts[ext] {
			continue
		}
		fid := fmt.Sprint(e["fid"])
		base := baseName(name)
		// 随行两类：
		//   1) 与视频同名的附件（字幕/同名 nfo/同名图片）→ 随行并跟随视频新名
		//   2) 标准元数据命名的文件（poster/fanart/tvshow.nfo 等）
		//      → 随行但保持标准名——播放器/刮削器认固定名，跟随改名反而失效
		sameBase := base == videoOldBase || strings.HasPrefix(base, videoOldBase+".") || strings.HasPrefix(base, videoOldBase+"-")
		metaFixed := !sameBase && orgMetaFixedName(base, ext)
		if !sameBase && !metaFixed {
			continue
		}
		if err := ops.moveFiles(targetCid, []string{fid}); err != nil {
			onLog(fmt.Sprintf("✗ 附件随行移动失败 %s: %v", name, err))
			continue
		}
		moved++
		finalName := name
		// 重命名对齐视频新名（仅成功入库场景；冗余/已存在保持原名；
		// 标准元数据命名保持固定名）
		if rename && !metaFixed && videoNewBase != "" && base != videoNewBase {
			newName := videoNewBase + trimVideoExtLead(strings.TrimPrefix(base, videoOldBase)) + ext
			if err := ops.rename(fid, newName); err != nil {
				onLog(fmt.Sprintf("○ 附件随行 %s（重命名失败保持原名: %v）", name, err))
			} else {
				onLog(fmt.Sprintf("✓ 附件随行 %s → %s", name, newName))
				finalName = newName
			}
		} else {
			onLog(fmt.Sprintf("✓ 附件随行 %s", name))
		}
		movedFiles = append(movedFiles, remoteFile{
			Fid: fid, Name: finalName, PickCode: nilSprint(e["pc"]), Sha1: nilSprint(e["sha"]),
		})
	}
	if moved > 0 {
		time.Sleep(300 * time.Millisecond)
	}
	return movedFiles
}

// applySeasonHint 文件名只有集号（季号是缺省的 1）时，改用目录名上明写的季号：
// 「庆余年 第二季/01.mp4」「The.Boys.Season.4/E01.mkv」不能被当成第一季
func applySeasonHint(p, hint *ParsedName) {
	if hint == nil || hint.Season <= 0 || hint.SeasonGuessed {
		return
	}
	// 明写的 S00Exx 是特别篇，所在目录（Season 05）的季号不能盖过它
	if (p.Season == 0 && p.Episode == 0) || p.SeasonGuessed {
		p.Season, p.SeasonGuessed = hint.Season, false
	}
}

// renameBeforeMove 在源目录中先重命名文件（带画质信息），再移动到目标。
// 全目录的重命名（视频+字幕）合并为一次 batch_rename 调用：
// 逐个调用时每个文件过一遍 API 限流，24 集仅等待就要 70+ 秒。
//
// 返回 fid → 最终文件名。一条龙落盘要靠它知道每个文件搬过去之后叫什么——
// 此前这张表算出来就丢了，STRM 只能等增量同步从生活事件里把新名捞回来。
// eps 是调用方已经算好的每集季集（episodeParses + 连续编号换算），这里不再各自重新解析。
// variants 是同一集几份都保留时分到的后缀字母（orgdup.go），没有就是 nil
func renameBeforeMove(ops *pan115Ops, media *TmdbMedia, videoFiles, files []remoteFile, eps map[string]*ParsedName,
	variants map[string]string, onLog func(string)) map[string]string {
	if !orgStepEnabled("rename") { return map[string]string{} }
	videoNewName := func(vf remoteFile) (string, bool) {
		n := plannedVideoName(media, vf, eps[vf.Fid], variants[vf.Fid])
		return n, n != vf.Name
	}

	names := map[string]string{} // fid -> 新名
	// 原视频基名 → 新视频基名（字幕 / 集 NFO / 集缩略图跟随用），两个切片下标对齐
	var oldBases, newBases []string
	example := ""
	for _, vf := range videoFiles {
		if n, changed := videoNewName(vf); changed {
			names[vf.Fid] = n
			oldBases = append(oldBases, baseName(vf.Name))
			newBases = append(newBases, baseName(n))
			if example == "" {
				example = fmt.Sprintf("%s → %s", vf.Name, n)
			}
		}
	}

	// 字幕/附件跟随视频新名（用视频的模板新名，不再硬编码）
	for _, f := range files {
		ext := strings.ToLower(pathExt(f.Name))
		if !orgAttachmentExts[ext] {
			continue
		}
		fb := baseName(f.Name)
		// 「集名.chs.ass」「集名.nfo」「集名-thumb.jpg」都跟着改；对得上多集时取基名最长的
		if i := assetOwner(fb, oldBases); i >= 0 {
			newSubName := newBases[i] + trimVideoExtLead(strings.TrimPrefix(fb, oldBases[i])) + ext
			if newSubName != f.Name {
				names[f.Fid] = newSubName
			}
		}
	}

	if len(names) == 0 {
		return nil
	}
	renamed, err := ops.renameBatch(names)
	if err != nil {
		onLog(fmt.Sprintf("✗ 批量重命名未全部完成（成功 %d、保持原名 %d）: %v", len(renamed), len(names)-len(renamed), err))
		return renamed // 已成功的批次必须按新名落盘，不能生成指向旧名的死 STRM
	}
	onLog(fmt.Sprintf("✓ 批量重命名 %d 个文件（例: %s）", len(renamed), example))
	return renamed
}

// templateVideoName 按命名模板算一个视频的新名（只算不改）。电影套电影模板，剧集带集号的套剧集模板；
// 剧集里没有集号的（特别篇原名入库）返回 ""。p 为 nil 时现场解析
func templateVideoName(media *TmdbMedia, vf remoteFile, p *ParsedName) string {
	mediaCopy := *media
	mediaCopy.Title = sanitizeName(mediaCopy.Title)
	if p == nil {
		p = parseVideoInDir(vf, nil, nil)
	}
	var file string
	if mediaCopy.MediaType == "movie" {
		ctx := buildRenameContext(&mediaCopy, p, vf.Name)
		file = ctx.ApplyTemplate(renameTpl.MovieFile)
	} else if p.Season >= 0 && p.Episode > 0 { // 第 0 季带集号 = 认出了特别篇的集号，照集模板改名
		ctx := buildRenameContext(&mediaCopy, p, vf.Name)
		file = ctx.ApplyTemplate(renameTpl.TVFile)
	} else {
		return ""
	}
	// 115 不允许文件名含 "\ / : * ? " < > | — 模板输出统一清洗
	file = sanitizeName(file)
	// sanitizeName 把 < > 转成 ( )，可能重新引入括号 → 再清一次
	for strings.Contains(file, "(.)") {
		file = strings.ReplaceAll(file, "(.)", "")
	}
	file = parenValueRe.ReplaceAllString(file, "$1")
	for strings.Contains(file, "..") {
		file = strings.ReplaceAll(file, "..", ".")
	}
	return strings.Trim(file, ".-")
}

// plannedVideoName 视频整理后实际叫什么：模板新名（套不上模板的保持原名），再加同集多份的后缀字母
func plannedVideoName(media *TmdbMedia, vf remoteFile, p *ParsedName, variant string) string {
 if !orgStepEnabled("rename"){return vf.Name}
	n := templateVideoName(media, vf, p)
	if n == "" {
		n = vf.Name
	}
	return withVariant(n, variant)
}

// moveQuietly 移动并记录失败（失败不再被吞掉）
func moveQuietly(ops *pan115Ops, targetCid string, fids []string, label string, onLog func(string)) {
	if err := ops.moveFiles(targetCid, fids); err != nil {
		onLog(fmt.Sprintf("✗ %s - 移动失败: %v", label, err))
	}
}

// holdingFileOps 是「已存在/冗余」归档所需的最小写接口，单测不必接真实 115。
type holdingFileOps interface {
	ensurePath(string, string) (string, error)
	moveFiles(string, []string) error
}

// moveToHoldingDir 先在工作区根下建隔离目录，再整批移动文件。
// 已识别的剧集可能一次有上百集，调用方应把同一片目的 fid 合并后再进来，
// 不能为了目录整洁退回逐文件移动。
func moveToHoldingDir(ops holdingFileOps, rootCid, dirName string, fids []string) (string, error) {
	dirName = sanitizePath(dirName)
	if rootCid == "" || dirName == "" || len(fids) == 0 {
		return "", fmt.Errorf("归档目录或文件为空")
	}
	targetCid, err := ops.ensurePath(rootCid, dirName)
	if err != nil {
		return "", fmt.Errorf("创建归档目录 %s 失败: %w", dirName, err)
	}
	if err := ops.moveFiles(targetCid, fids); err != nil {
		return "", fmt.Errorf("移动到归档目录 %s 失败: %w", dirName, err)
	}
	return targetCid, nil
}

// recognizedHoldingDir 复用正式入库的标题目录模板，但只取片目根目录，
// 不带分类和 Season：既能靠年份/TMDB id 辨认，又能让整季仍只发一次 move。
func recognizedHoldingDir(media *TmdbMedia, parsed *ParsedName, originalName string) string {
	if media == nil || parsed == nil {
		return ""
	}
	return titleDirOf(media, parsed, originalName)
}

// sourceHoldingDir 给无法命中 TMDB 的顶层散文件找一个稳定的原名分组。
// 有明确的剧集前缀时优先保留（Show.S01E01 → Show）；否则用已经解析出的标题，
// 最后才退回完整文件基名。目录条目本身会整目录搬移，不走这里。
func sourceHoldingDir(originalName, parsedTitle string) string {
	cleaned := sanitizeReleaseFilename(originalName)
	base := baseName(cleaned)
	if prefix := extractSeriesPrefix(cleaned); prefix != "" && prefix != base {
		return sanitizeName(prefix)
	}
	if title := sanitizeName(parsedTitle); title != "" && !isEpisodeOnly(title) {
		return title
	}
	return sanitizeName(base)
}

// recognizeConfig 「识别规则」页的配置：识别链最前面那一段——文件名预处理与过滤。
// 三项都在识别之前生效（替换 → 体积过滤 → parseFileName → TMDB 搜索）。
type recognizeConfig struct {
	ReplaceRules  []ReplaceRule `json:"replace_rules"`
	ReleaseGroups []string      `json:"release_groups"`
	MinSize       int64         `json:"min_size"` // MB，0 = 不限制
}

// loadRecognizeConfig 读识别配置（YAML 优先，DB 回退）
func loadRecognizeConfig() recognizeConfig {
	var cfg recognizeConfig
	json.Unmarshal([]byte(settingValueCompat("org-recognize")), &cfg)
	return cfg
}

// ReplaceRule 识别前的文件名替换规则。
// Regex 为真时 From 按正则（Go RE2，不支持断言/反向引用）解释，To 里可用 $1 引用捕获组；
// 否则 From/To 都按纯文本处理。To 为空表示「删掉这一段」。
type ReplaceRule struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Regex bool   `json:"regex"`

	re *regexp.Regexp // 正则规则加载时编译一次，编译不过的规则不进入返回值
}

// loadReplaceRules 加载替换规则，正则在这里一次性编译好——
// 每个文件名都重新编译一遍的话，一次整理几千次编译全是白费
func loadReplaceRules() []ReplaceRule {
	rules := loadRecognizeConfig().ReplaceRules
	out := make([]ReplaceRule, 0, len(rules))
	for _, r := range rules {
		if r.From == "" {
			continue
		}
		if r.Regex {
			re, err := regexp.Compile(r.From)
			if err != nil {
				// 丢掉这一条而不是整组失效：其余规则照常生效，日志里点名是哪条坏了
				log.Printf("[整理] 替换规则正则无效，已跳过: %s（%v）", r.From, err)
				continue
			}
			r.re = re
		}
		out = append(out, r)
	}
	return out
}

// applyReplaceRules 应用替换规则到文件名（按配置顺序依次套用，后一条作用在前一条的结果上）
func applyReplaceRules(name string, rules []ReplaceRule) string {
	for _, r := range rules {
		switch {
		case r.re != nil:
			name = r.re.ReplaceAllString(name, r.To)
		case r.Regex:
			// 正则没编译成功（手改 YAML 绕过了 loadReplaceRules），当纯文本处理只会更糟
		default:
			name = strings.ReplaceAll(name, r.From, r.To)
		}
	}
	return name
}

// mediaTypeCategory 媒体类型对应的一级分类目录名
func mediaTypeCategory(mediaType string) string {
	switch mediaType {
	case "movie":
		return "电影"
	case "tv":
		return "剧集"
	default:
		return "未分类"
	}
}

// 分类规则缓存：整理循环对每个媒体条目查一次规则表，规则极少变化（10s TTL）
var (
	classifyRuleMu    sync.Mutex
	classifyRuleCache = map[string][]model.CategoryRule{}
	classifyRuleAt    = map[string]time.Time{}
)

// forgetClassifyRules 规则表刚被改写（媒体库卡片移除库时改了 library）：别等 10 秒过期
func forgetClassifyRules() {
	classifyRuleMu.Lock()
	classifyRuleCache = map[string][]model.CategoryRule{}
	classifyRuleAt = map[string]time.Time{}
	classifyRuleMu.Unlock()
	forgetSchemes() // 方案的 YAML 往往是一起改的（catscheme.go）
}

func classifyRules(mediaType string) []model.CategoryRule {
	return classifyRulesOf(primarySchemeID(), mediaType)
}

// classifyRulesOf 某一套分类方案的规则（catscheme.go）
func classifyRulesOf(scheme uint, mediaType string) []model.CategoryRule {
	classifyRuleMu.Lock()
	defer classifyRuleMu.Unlock()
	key := fmt.Sprintf("%d:%s", scheme, mediaType)
	if rs, ok := classifyRuleCache[key]; ok && time.Since(classifyRuleAt[key]) < 10*time.Second {
		return rs
	}
	var categories []model.CategoryRule
	model.DB.Where("media_type = ? AND scheme_id = ?", mediaType, scheme).Order("priority ASC").Find(&categories)
	classifyRuleCache[key] = categories
	classifyRuleAt[key] = time.Now()
	return categories
}

// categoryFlat 库没选分类方案（不分类）时的「分类」：categoryDir 认它返回空，片目直接放进库目录下。
// 用一个不可能是分类名的值（libSubPath 会把它削成空），省得把「不分类」一路往下传
const categoryFlat = "/"

// classifyTargetFor 按整理配置分类：库没选方案 → categoryFlat；选了 → 那套方案；老口径的配置 → 方案「默认」
func classifyTargetFor(cfg *OrgConfig, media *TmdbMedia) (category, library string) {
	if cfg != nil && cfg.Flat {
		return organizeCollectionCategory(categoryFlat,media), ""
	}
	scheme := primarySchemeID()
	if cfg != nil && cfg.SchemeID != 0 {
		scheme = cfg.SchemeID
	}
	category, library = classifyTargetIn(scheme, media)
	if cfg != nil && cfg.PinLib {
		library = "" // V2：库不由规则定
	}
	return organizeCollectionCategory(category,media), library
}

// classifyMediaFor 同 classifyMedia，按整理配置的方案
func classifyMediaFor(cfg *OrgConfig, media *TmdbMedia) string {
	category, _ := classifyTargetFor(cfg, media)
	return category
}

// classifyMedia 根据分类规则判断分类目录（**库内相对路径**，可多级）。
//
// 分类名就是 115 目录名，写什么就是什么：tv 下写「动漫番剧」落到 库/动漫番剧，
// 写「电视剧/日番」才落到 库/电视剧/日番。此前这里会剥掉开头的媒体类型段、
// 再由调用方补一层 mediaTypeCategory，于是用户写的平铺结构
// （tv: 动漫番剧/综艺/剧集）被整理成了 剧集/动漫番剧。
//
// 返回空串表示「不要分类子目录」，由 categoryDir 退回媒体类型默认目录。
func classifyMedia(media *TmdbMedia) string {
	category, _ := classifyTarget(media)
	return category
}

// classifyTarget 同 classifyMedia，另外带回命中那条规则指定的媒体库（YAML 的 library，原样；空 = 主库）。
// 库值换成 cid 见 pickRuleLib（要认库目录名，得有各库的名字）
func classifyTarget(media *TmdbMedia) (category, library string) {
	return classifyTargetIn(primarySchemeID(), media)
}

// classifyTargetIn 同 classifyTarget，按指定的分类方案
func classifyTargetIn(scheme uint, media *TmdbMedia) (category, library string) {
	if dir, active := sortingTarget(scheme, media); active {
		return dir, ""
	}
	// 电影和电视剧分开查询
	mediaType := "movie"
	if media.MediaType == "tv" {
		mediaType = "tv"
	}
	categories := classifyRulesOf(scheme, mediaType)

	for _, cat := range categories {
		if ok, series := matchCategoryDir(&cat, media); ok {
			return catRuleDir(&cat, series), cat.Library
		}
	}

	// 查找默认分类
	for _, cat := range categories {
		if cat.IsDefault {
			return libSubPath(cat.Name), cat.Library
		}
	}

	// 这一档只在该媒体类型一条规则都没有时才会走到（有兜底规则就轮不到）。
	// 挂在媒体类型目录下而不是库根，免得库根多出一个孤零零的「未分类」
	return libSubPath(mediaTypeCategory(mediaType), "未分类"), ""
}

// categoryDir 分类目录的库内相对路径。分类名为空 = 用户不要分类子目录，
// 此时退回媒体类型默认目录（电影/剧集），而不是把片子丢在库根
func categoryDir(mediaType, category string) string {
	if category == categoryFlat {
		return "" // 库没选分类方案：直接放进库目录下（V2）
	}
	if c := libSubPath(category); c != "" {
		return c
	}
	return mediaTypeCategory(mediaType)
}

// libSubPath 拼库内相对路径，自动跳过空段。
// 二级分类允许为空（用户不想分二级时），拿 "+ / +" 硬拼会拼出 "剧集//片名"
func libSubPath(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.Trim(strings.TrimSpace(p), "/"); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "/")
}

// matchCategory 判断媒体是否匹配某个分类规则（不关心系列子目录时用；写法与语义见 catrule.go）。
//
// 条件的写法在 MoviePilot 的 category.yaml（app/modules/themoviedb/category.py 的 get_category）之上
// 对齐 nanl wiki：多个条件「且」，同一条件内候选「或」、`+` 必须、`-` / `!` 排除；`?字段` 可选；
// 不区分大小写；`a-b` 范围（两端都是数字按数值区间，否则只认两个端点）；
// 条件写了、条目上这个字段却是空的 → 不匹配（只写了排除也一样，MP 同款）。
//
// custom_regex 是本站自己的：命中即归此类，不要求其他条件同时成立。
// ext 当前不参与匹配：只写了 ext 的规则不匹配任何条目（此前它会匹配一切）。
func matchCategory(cat *model.CategoryRule, media *TmdbMedia) bool {
	ok, _ := matchCategoryDir(cat, media)
	return ok
}

// categoryTermHas 单个取值（可能是范围）是否包含 v
func categoryTermHas(term, v string) bool {
	lo, hi, ok := strings.Cut(term, "-")
	if !ok {
		return term == v
	}
	lo, hi = strings.TrimSpace(lo), strings.TrimSpace(hi)
	a, e1 := strconv.Atoi(lo)
	b, e2 := strconv.Atoi(hi)
	n, e3 := strconv.Atoi(v)
	if e1 == nil && e2 == nil {
		return e3 == nil && min(a, b) <= n && n <= max(a, b)
	}
	return v == lo || v == hi // 非数字范围 MP 只认两个端点
}

func intStrings(ns []int) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = strconv.Itoa(n)
	}
	return out
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// sanitizeName 清洗名称中会破坏路径/被 115 拒绝的字符
func sanitizeName(name string) string {
	r := strings.NewReplacer("/", " ", "\\", " ", ":", "：", "*", " ", "?", "？", "\"", " ", "<", "(", ">", ")", "|", " ")
	return strings.TrimSpace(r.Replace(name))
}

// extractQualityInfo 从原始文件名提取画质信息（分辨率/来源/编码等）
// "Animal.Control.S04E01.1080p.NowPlayer.WEB-DL.AAC2.0.H.264-BlackTV.mkv"
//
//	→ "1080p.WEB-DL.AAC2.0.H.264"
func extractQualityInfo(filename string) string {
	base := baseName(filename)
	parts := strings.Split(base, ".")

	var qualityParts []string
	// 跳过：标题段（前面的大写单词）和 S/E 编号段
	skipTitle := true
	for _, part := range parts {
		upper := strings.ToUpper(part)

		// 跳过 SxxExx / EPxx / 纯数字编号
		if (strings.HasPrefix(upper, "S") && strings.Contains(upper, "E")) ||
			(strings.HasPrefix(upper, "EP") && len(upper) <= 5) {
			skipTitle = false
			continue
		}
		if skipTitle {
			continue // 标题部分
		}

		// 收集画质相关字段
		if isQualityToken(part) {
			qualityParts = append(qualityParts, part)
		}
	}
	return strings.Join(qualityParts, ".")
}

// isQualityToken 判断是否为画质相关的 token
func isQualityToken(token string) bool {
	upper := strings.ToUpper(token)
	// 常见画质关键词
	qualityKeywords := []string{
		"1080P", "720P", "2160P", "4K", "480P",
		"WEB-DL", "WEB-DL", "BLURAY", "BLU-RAY", "REMUX", "HDTV", "WEBRIP", "DVDRIP",
		"H.264", "H.265", "X264", "X265", "HEVC", "AVC",
		"AAC", "AC3", "DTS", "FLAC", "TRUEHD", "DDP", "DD",
		"HDR", "DV", "SDR", "DOVI",
		"10BIT", "8BIT",
	}
	for _, kw := range qualityKeywords {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	// AAC2.0, DTS-HD等复合token
	if strings.HasPrefix(upper, "AAC") || strings.HasPrefix(upper, "DTS") ||
		strings.HasPrefix(upper, "DDP") || strings.HasPrefix(upper, "TRUEHD") {
		return true
	}
	return false
}

func buildNewName(media *TmdbMedia, parsed *ParsedName, ext string) string {
	// 兼容旧调用（无 Handler 时的硬编码格式，模板引擎在 rename.go 中）
	media.Title = sanitizeName(media.Title)
	firstLetter := titleFirstLetter(media.Title)
	year := media.Year
	if year == "" {
		year = "0000"
	}
	folder := fmt.Sprintf("%s-%s-%s-[tmdb=%d]", firstLetter, media.Title, year, media.TmdbID)
	if media.MediaType == "movie" {
		file := fmt.Sprintf("%s (%s) [%d]%s", media.Title, year, media.TmdbID, ext)
		return folder + "/" + file
	}
	if parsed.Season > 0 {
		subFolder := fmt.Sprintf("Season %02d", parsed.Season)
		if parsed.Episode > 0 {
			file := fmt.Sprintf("%s - S%02d%s", media.Title, parsed.Season, parsed.episodeTag())

			file += ext
			return folder + "/" + subFolder + "/" + file
		}
		return folder + "/" + subFolder
	}
	if isSpecialEpisode(parsed) {
		return folder + "/Specials/" + fmt.Sprintf("%s - S00%s", media.Title, parsed.episodeTag()) + ext
	}
	return folder
}

// buildNewNameWithTemplate 用模板引擎生成目标路径（Handler 方法，可读配置）
func unchangedEntryPath(sourceDir,filename string)string{return libSubPath(pathBase(strings.TrimRight(sourceDir,"/")),pathBase(filename))}

func buildNewNameWithTemplate(media *TmdbMedia, parsed *ParsedName, originalName string) string {
	if !orgStepEnabled("rename") { folder:=sanitizeName(media.Title);if media.Year!=""{folder+=" ("+media.Year+")"};if media.MediaType=="tv"{return libSubPath(folder,fmt.Sprintf("Season %02d",parsed.Season),pathBase(originalName))};return libSubPath(folder,pathBase(originalName)) }
	media.Title = sanitizeName(media.Title)
	if renameTpl == nil {
		return buildNewName(media, parsed, pathExt(originalName)) // 降级到硬编码
	}
	ctx := buildRenameContext(media, parsed, originalName)
	var folder, file string
	switch media.MediaType {
	case "movie":
		folder, file = ctx.ApplyTemplate(renameTpl.MovieFolder), ctx.ApplyTemplate(renameTpl.MovieFile)
	case "tv":
		folder, file = ctx.ApplyTemplate(renameTpl.TVFolder), ctx.ApplyTemplate(renameTpl.TVFile)
	default:
		return ""
	}
	// 剧集需要插入 Season 目录（模板没带就补一层）
	if media.MediaType == "tv" && parsed.Season > 0 && !folderHasSeason(renameTpl.TVFolder, folder) {
		folder += "/" + fmt.Sprintf("Season %02d", parsed.Season)
	}
	return sanitizePath(folder + "/" + file)
}

// seasonDirRe 匹配「这一段就是个季目录」的写法
var seasonDirRe = regexp.MustCompile(`(?i)^(season\s*\d+|specials|第.+季)$`)

// folderHasSeason 判断文件夹模板是否已经自己安排了季目录。
//
// 先看模板有没有引用季变量（最可靠），再退回看渲染结果里有没有整段是
// 季目录。不能拿 strings.Contains(folder, "Season") 了事——《Season of
// the Witch》这类片名会让整个剧集都漏掉 Season 层
func folderHasSeason(tpl, rendered string) bool {
	for _, v := range []string{"{season_num}", "{season_episode}", "{season_name}"} {
		if strings.Contains(tpl, v) {
			return true
		}
	}
	for _, seg := range strings.Split(rendered, "/") {
		if seasonDirRe.MatchString(strings.TrimSpace(seg)) {
			return true
		}
	}
	return false
}

// titleFirstLetter 取标题首字母：英文取首字母，中文取拼音首字母（巴→B），数字为 #
func titleFirstLetter(title string) string {
	for _, r := range title {
		switch {
		case r >= 'a' && r <= 'z':
			return strings.ToUpper(string(r))
		case r >= 'A' && r <= 'Z':
			return string(r)
		case r >= '0' && r <= '9':
			return "#"
		case r >= 0x4e00 && r <= 0x9fff: // 汉字
			py := pinyin.Pinyin(string(r), pinyin.NewArgs())
			if len(py) > 0 && len(py[0]) > 0 && py[0][0] != "" {
				c := py[0][0][0]
				if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
					return strings.ToUpper(string(c))
				}
			}
		}
	}
	return "0"
}

// checkByCloudSHA1 直接查网盘媒体库目标目录的 SHA1 去重（不依赖本地缓存表）
// 流程：与实际入库同源计算目标标题目录路径（媒体类型/分类/标题目录）→
// 列出该目录及其 Season 子目录的文件 → 比对 SHA1
// 返回 true=已存在 / false=不存在或目录为空
//
// 目录计算必须与 buildNewNameWithTemplate 完全同源：真实的 parsed（季集等
// 模板变量）+ 原文件名（资源变量）+ 媒体类型/分类前缀 + sanitizePath 分段。
// 此前查 `库根/标题目录`（少了「电影|剧集/分类」层），cloudPathCid 必然
// not found → 去重恒失效；剧集文件在 Season 子目录里，还要多列一层
func checkByCloudSHA1(ops *pan115Ops, media *TmdbMedia, cfg *OrgConfig, libAbs, currentSHA1 string, parsed *ParsedName, originalName string) bool {
	if ops.cookie == "" || libAbs == "" || currentSHA1 == "" || parsed == nil || originalName == "" {
		return false // 条件不足，不判已存在（宁可重复入库也不误判）
	}
	folderName := titleDirOf(media, parsed, originalName)
	if folderName == "" {
		return false
	}
	absDir := strings.TrimSuffix(libAbs, "/") + "/" +
		libSubPath(categoryDir(media.MediaType, classifyMediaFor(cfg, media)), folderName)

	// 查目标标题目录 cid
	cid, ok := cloudPathCid(ops.cookie, absDir)
	if !ok {
		return false // 目录不存在 → 新片
	}

	// 列标题目录（电影文件直接在其下，剧集在 Season 子目录下）：
	// 一次调用同时拿文件 SHA1 与子目录 cid，再逐季比对
	if cloudDirHasSHA1(ops.cookie, cid, currentSHA1) {
		return true
	}
	for _, seasonCid := range cloudSubDirCids(ops.cookie, cid) {
		if cloudDirHasSHA1(ops.cookie, seasonCid, currentSHA1) {
			return true
		}
	}
	return false
}

// titleDirOf 与入库同源计算标题目录名（newPath 的第一段）
func titleDirOf(media *TmdbMedia, parsed *ParsedName, originalName string) string {
	if renameTpl != nil {
		mediaCopy := *media
		mediaCopy.Title = sanitizeName(mediaCopy.Title)
		ctx := buildRenameContext(&mediaCopy, parsed, originalName)
		var folderTpl string
		switch media.MediaType {
		case "movie":
			folderTpl = renameTpl.MovieFolder
		case "tv":
			folderTpl = renameTpl.TVFolder
		default:
			return ""
		}
		// 拼占位文件段走与入库相同的 sanitizePath 分段清洗，取第一段
		if p := sanitizePath(ctx.ApplyTemplate(folderTpl) + "/x"); p != "" && p != "x" {
			return strings.SplitN(p, "/", 2)[0]
		}
	}
	firstLetter := titleFirstLetter(media.Title)
	year := media.Year
	if year == "" {
		year = "0000"
	}
	return fmt.Sprintf("%s-%s-%s-[tmdb=%d]", firstLetter, media.Title, year, media.TmdbID)
}

// cloudDirHasSHA1 列出目录（limit 1000）比对是否存在指定 SHA1 的文件
func cloudDirHasSHA1(cookie, cid, sha1Want string) bool {
	body, err := httpGet115UA("https://webapi.115.com/files",
		url.Values{
			"aid":      {"1"},
			"cid":      {cid},
			"show_dir": {"0"},
			"limit":    {"1000"},
			"format":   {"json"},
		}, cookie, ua115Unified(), 15*time.Second)
	if err != nil {
		return false // 查询失败，不判已存在
	}
	var r struct {
		State bool                     `json:"state"`
		Data  []map[string]interface{} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil || !r.State {
		return false
	}
	for _, d := range r.Data {
		if fmt.Sprint(d["f"]) != "1" {
			continue
		}
		sha1 := fmt.Sprint(d["sha"])
		if sha1 == "<nil>" {
			continue
		}
		if strings.EqualFold(sha1, sha1Want) {
			return true
		}
	}
	return false
}

// cloudSubDirCids 列出目录的一层子目录 cid（剧集的 Season 目录）
func cloudSubDirCids(cookie, cid string) []string {
	body, err := httpGet115UA("https://webapi.115.com/files",
		url.Values{
			"aid":      {"1"},
			"cid":      {cid},
			"show_dir": {"1"},
			"limit":    {"100"},
			"format":   {"json"},
		}, cookie, ua115Unified(), 15*time.Second)
	if err != nil {
		return nil
	}
	var r struct {
		State bool                     `json:"state"`
		Data  []map[string]interface{} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil || !r.State {
		return nil
	}
	var out []string
	for _, d := range r.Data {
		if fmt.Sprint(d["f"]) == "0" {
			if c := fmt.Sprint(d["cid"]); c != "" && c != "<nil>" {
				out = append(out, c)
			}
		}
	}
	return out
}

// cloudDirHasVideos 检查网盘目录下是否有视频文件（空目录或不存在都返回 false）
func cloudDirHasVideos(cookie, absPath string) bool {
	cid, ok := cloudPathCid(cookie, absPath)
	if !ok {
		return false
	}
	body, err := httpGet115UA("https://webapi.115.com/files",
		url.Values{
			"aid":      {"1"},
			"cid":      {cid},
			"show_dir": {"1"},
			"limit":    {"20"},
			"format":   {"json"},
		}, cookie, ua115Unified(), 15*time.Second)
	if err != nil {
		return true
	}
	var r struct {
		State bool                     `json:"state"`
		Data  []map[string]interface{} `json:"data"`
		Count int                      `json:"count"`
	}
	if json.Unmarshal(body, &r) != nil {
		return true
	}
	if !r.State || r.Count == 0 {
		return false
	}
	for _, d := range r.Data {
		if fmt.Sprint(d["f"]) == "1" {
			name := fmt.Sprint(d["n"])
			ext := strings.ToLower(pathExt(name))
			for _, ve := range []string{".mp4", ".mkv", ".ts", ".avi", ".mov", ".rmvb", ".webm", ".flv", ".m2ts", ".wmv", ".mpg", ".iso"} {
				if ext == ve {
					return true
				}
			}
		}
	}
	return false
}

// checkExistsVerified 去重判定：本地记录命中后到网盘验证目标路径仍存在，
// 记录失效（库被清空/内容被移走）则自动删除记录并视为不存在——
// 空库误判"已存在"的根治方案；网盘查询失败时保守按存在处理
func checkExistsVerified(ops *pan115Ops, media *TmdbMedia, cfg *OrgConfig, libAbs string) bool {
	var rec model.MediaLibrary
	if err := model.DB.Where("tmdb_id = ? AND media_type = ?", media.TmdbID, media.MediaType).First(&rec).Error; err != nil {
		return false
	}
	// 网盘验证：检查记录的目标目录下是否还有视频文件（空目录 = 已清空 = 记录过期）
	if ops.cookie != "" && libAbs != "" && rec.TargetPath != "" {
		dirPart := path.Dir(rec.TargetPath)
		absDir := path.Join(libAbs, dirPart)
		if !cloudDirHasVideos(ops.cookie, absDir) {
			log.Printf("[整理] ✦ 去重记录已过期（网盘目录为空或不存在），自动清除: %s (%s) tmdb=%d 旧目标=%s",
				rec.Title, rec.Year, rec.TmdbID, rec.TargetPath)
			model.DB.Where("tmdb_id = ? AND media_type = ?", media.TmdbID, media.MediaType).Delete(&model.MediaLibrary{})
			return false
		}
	}
	log.Printf("[整理] ○ 已存在: %s (%s) tmdb=%d 记录于 %s 目标=%s",
		rec.Title, rec.Year, rec.TmdbID, rec.CreatedAt.Format("2006-01-02 15:04"), rec.TargetPath)
	return true
}

// cloudPathExistsCk 校验网盘绝对路径是否存在（webapi files/getid，复用 cloudPathCidE）
func cloudPathExistsCk(cookie, absPath string) bool {
	_, ok, err := cloudPathCidE(cookie, absPath)
	if err != nil {
		return true // 查询失败保守按存在
	}
	return ok
}

// recordMedia 落整理记录（洗版查记录用）
func recordMedia(media *TmdbMedia, category, targetPath string) {
	// 同一部影视只留一条记录（重复整理时更新而非新增）
	var existing model.MediaLibrary
	if model.DB.Where("tmdb_id = ? AND media_type = ?", media.TmdbID, media.MediaType).First(&existing).Error == nil {
		existing.Category = category
		existing.TargetPath = targetPath
		existing.Title = media.Title
		existing.PosterPath = media.PosterPath
		existing.VoteAverage = media.VoteAverage
		existing.Overview = media.Overview
		model.DB.Save(&existing)
		return
	}
	record := &model.MediaLibrary{
		TmdbID:        media.TmdbID,
		Title:         media.Title,
		OriginalTitle: media.OriginalTitle,
		Year:          media.Year,
		MediaType:     media.MediaType,
		Category:      category,
		TargetPath:    targetPath,
		OrigLanguage:  media.OrigLanguage,
		OrigCountry:   strings.Join(media.OrigCountry, ","),
		PosterPath:    media.PosterPath,
		VoteAverage:   media.VoteAverage,
		Overview:      media.Overview,
	}
	model.DB.Save(record)
}

// ==================== 文件分类（附属文件保留规则） ====================

// videoExts 支持的视频后缀
var videoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".ts": true, ".avi": true, ".mov": true,
	".rmvb": true, ".webm": true, ".flv": true, ".m2ts": true,
	".wmv": true, ".mpg": true, ".iso": true, ".m4v": true,
}

// subtitleExts 支持的字幕后缀
var subtitleExts = map[string]bool{
	".srt": true, ".ass": true, ".ssa": true, ".sub": true,
	".idx": true, ".sup": true, ".vtt": true,
}

// standardImageNames Emby/Kodi 标准命名的图片（不含后缀，小写匹配）
var standardImageNames = map[string]bool{
	"poster": true, "fanart": true, "backdrop": true, "banner": true,
	"thumb": true, "landscape": true, "logo": true, "logo-clear": true,
	"clearart": true, "clearlogo": true, "disc": true, "discart": true,
	// 常见中文命名（动漫资源包自带的海报/封面）
	"海报": true, "封面": true,
}

// FileType 文件分类类型
type FileType int

const (
	FileTypeVideo    FileType = iota // 视频文件
	FileTypeSubtitle                 // 字幕文件
	FileTypeNFO                      // NFO 媒体信息
	FileTypeStdImage                 // 标准命名图片
	FileTypeJunk                     // 无用文件（广告等）
)

// classifyFile 判断文件类型
func classifyFile(name string) FileType {
	ext := strings.ToLower(pathExt(name))
	base := strings.ToLower(baseName(name))

	// 视频
	if videoExts[ext] {
		return FileTypeVideo
	}
	// 字幕
	if subtitleExts[ext] {
		return FileTypeSubtitle
	}
	// NFO
	if ext == ".nfo" || ext == ".xml" {
		return FileTypeNFO
	}
	// 图片：只保留标准命名的。带前后缀的变体（集名-thumb.jpg、season01-poster.jpg）
	// 同样是 Emby 认的元数据，此前被当垃圾扔进了冗余
	if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" {
		if standardImageNames[base] || isStandardMediaImageName(strings.ToLower(name)) {
			return FileTypeStdImage
		}
		return FileTypeJunk
	}
	// 其他文件（txt 等广告文件）
	return FileTypeJunk
}

// pathExt 取文件后缀（含点）
func pathExt(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[idx:]
	}
	return ""
}

// baseName 取文件名（不含后缀）
func baseName(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[:idx]
	}
	return name
}

// ==================== 目录级遍历（获取待整理目录结构） ====================

// dirEntry 待整理目录中的一个条目（文件或子目录）
type dirEntry struct {
	Fid      string // 文件 id
	Name     string // 文件名
	IsDir    bool   // 是否文件夹
	Size     int64  // 文件大小
	Cid      string // 子目录 cid（仅文件夹有）
	Sha1     string // 文件 sha1（散文件去重用）
	PickCode string // 文件 pickcode（散文件一条龙落盘写 STRM 直链要用）
	// Parent 容器目录名（「美剧/狂飙 (2023)/…」里的「美剧」）。识别时作为最外层的路径上下文
	Parent string
}

// redundantEntryRel 目录条目的垃圾在冗余下的相对目录：容器里拆出来的子条目带上父目录名
// （海绵宝宝 (1999)/Season 1），保持源目录的层级，不同剧的同名季目录才不会混在一起
func redundantEntryRel(dir dirEntry) string {
	name := sanitizeName(dir.Name)
	if parent := sanitizeName(dir.Parent); parent != "" {
		return parent + "/" + name
	}
	return name
}

// containerMetaTarget 容器目录的剧级元数据该跟哪条记录走：本轮子条目认出的片必须是同一部，
// 且至少有一个目录条目入库成功（标题目录才真的建出来了）。
// 容器里装的是几部不同的片、或一个都没入库时返回 nil —— 这些文件属于谁说不清，留在原地
func containerMetaTarget(recs []*model.OrganizeRecord) *model.OrganizeRecord {
	var target *model.OrganizeRecord
	tmdb, kind := 0, ""
	for _, r := range recs {
		if r.TmdbID == 0 {
			continue // 未识别 / 失败的子条目不影响判断，下轮再整理照样落进同一个标题目录
		}
		if tmdb == 0 {
			tmdb, kind = r.TmdbID, r.MediaType
		} else if r.TmdbID != tmdb || r.MediaType != kind {
			return nil
		}
		if target == nil && r.Status == "success" && r.SourceKind == "dir" && r.TargetCid != "" && r.TargetDir != "" {
			target = r
		}
	}
	return target
}

// splitContainerMeta 从容器目录的残留里挑出剧级元数据（tvshow.nfo、poster.jpg、season01-poster.jpg …），
// 按标题目录里是否已有同名文件分成「搬进去」与「让位」两组。
// season.nfo 不算：放在容器顶层说不清是哪一季的，交给季目录自己带
func splitContainerMeta(remaining []dirEntry, existing map[string]bool) (adopt, clash []dirEntry) {
	for _, r := range remaining {
		if r.IsDir || strings.EqualFold(r.Name, "season.nfo") {
			continue
		}
		if k := classifyFile(r.Name); k != FileTypeNFO && k != FileTypeStdImage {
			continue
		}
		if existing[r.Name] {
			clash = append(clash, r)
		} else {
			adopt = append(adopt, r)
		}
	}
	return adopt, clash
}

// adoptContainerMeta 容器目录（海绵宝宝 (1999)/Season 1、Season 2 …）直属的剧级元数据
// 搬进子条目共同落进的标题目录并落盘。
// 此前容器只拆子目录，这些文件一直留在原处，容器于是永远「仍有残留条目」清不掉。
// 标题目录里已有同名的（上一批入库时就带了、或刮削已上传）不覆盖，移到 冗余/容器名/。
// 返回是否动过网盘（调用方据此重新列目录）
func adoptContainerMeta(ctx *orgCtx, entry dirEntry, remaining []dirEntry, recs []*model.OrganizeRecord) bool {
	target := containerMetaTarget(recs)
	if target == nil {
		return false
	}
	if adopt, _ := splitContainerMeta(remaining, nil); len(adopt) == 0 {
		return false // 没有元数据就不去列标题目录，省一次请求
	}
	ops, onLog := ctx.ops, ctx.onLog
	existing := map[string]bool{}
	list, err := listPendingTopLevel(ops, target.TargetCid)
	if err != nil {
		onLog(fmt.Sprintf("○ %s/ - 列标题目录失败，剧级 NFO/封面留在原地: %v", entry.Name, err))
		return false
	}
	for _, e := range list {
		existing[e.Name] = true
	}
	adopt, clash := splitContainerMeta(remaining, existing)
	moved := false
	if len(clash) > 0 {
		fids := make([]string, 0, len(clash))
		for _, c := range clash {
			fids = append(fids, c.Fid)
		}
		if _, err := moveToHoldingDir(ops, ctx.cfg.Redundant, entry.Name, fids); err != nil {
			onLog(fmt.Sprintf("○ %s/ - %d 个与标题目录重名的 NFO/封面移到冗余失败: %v", entry.Name, len(fids), err))
		} else {
			moved = true
			onLog(fmt.Sprintf("○ %s/ - 标题目录已有同名文件，%d 个 NFO/封面移到 冗余/%s", entry.Name, len(fids), sanitizePath(entry.Name)))
		}
	}
	if len(adopt) == 0 {
		return moved
	}
	fids := make([]string, 0, len(adopt))
	for _, a := range adopt {
		fids = append(fids, a.Fid)
	}
	onLog(fmt.Sprintf("▣ 移动容器内 %d 个剧级 NFO/封面 → %s（cid=%s）", len(fids), target.TargetDir, target.TargetCid))
	if err := ops.moveFiles(target.TargetCid, fids); err != nil {
		onLog(fmt.Sprintf("○ %s/ - 剧级 NFO/封面移动失败（留在原地）: %v", entry.Name, err))
		return moved
	}
	assets := make([]remoteFile, 0, len(adopt))
	for _, a := range adopt {
		assets = append(assets, remoteFile{Fid: a.Fid, Name: a.Name, PickCode: a.PickCode, Size: a.Size, Sha1: a.Sha1})
	}
	media := &TmdbMedia{TmdbID: target.TmdbID, Title: target.Title, Year: target.Year, MediaType: target.MediaType}
	ctx.enterLib(target.LibCid) // 落盘跟着那条记录所在的媒体库
	// 不并进任何一季的整理记录：那样从某一季的记录点「深度删除」会把整部剧的 tvshow.nfo 一起删掉，
	// 「重新整理」某一季也会把它搬走。台账里有它的行（commit 写入），事件深删照常按路径认
	_, dl := ctx.sink.commit(ops, media, target.TargetDir, target.TargetDir, nil, assets)
	onLog(fmt.Sprintf("✓ %s/ - 剧级 NFO/封面落盘 %d 个 → %s", entry.Name, dl,
		filepath.Join(ctx.sink.localRoot, filepath.FromSlash(ctx.sink.libRel(target.TargetDir)))))
	return true
}

// listPendingTopLevel 列出待整理目录下的顶层条目（不递归）
func listPendingTopLevel(ops *pan115Ops, cid string) ([]dirEntry, error) {
	var entries []dirEntry
	offset := 0
	for {
		raw, count, err := ops.listEntries(cid, offset)
		if err != nil {
			return nil, err
		}
		for _, d := range raw {
			isDir := fmt.Sprint(d["f"]) == "0"
			fid := fmt.Sprint(d["fid"])
			if isDir && (fid == "" || fid == "<nil>") {
				// webapi 列表中目录自身 id 在 cid 字段（无 fid），移动目录必须用它
				fid = fmt.Sprint(d["cid"])
			}
			e := dirEntry{
				Fid:   fid,
				Name:  fmt.Sprint(d["n"]),
				IsDir: isDir,
				Cid:   fmt.Sprint(d["cid"]),
			}
			sha1 := fmt.Sprint(d["sha"])
			if sha1 != "<nil>" {
				e.Sha1 = sha1
			}
			e.PickCode = nilSprint(d["pc"])
			if s, ok := d["s"].(float64); ok {
				e.Size = int64(s)
			}
			entries = append(entries, e)
		}
		if len(raw) == 0 || offset+len(raw) >= count {
			break
		}
		offset += len(raw)
	}
	return entries, nil
}

// collectDirFiles 递归收集某个 cid 目录下的所有文件（包括子目录），返回带 fid 的列表
func collectDirFiles(ops *pan115Ops, cid, basePath string) ([]remoteFile, error) {
	var files []remoteFile
	offset := 0
	for {
		raw, count, err := ops.listEntries(cid, offset)
		if err != nil {
			return nil, err
		}
		for _, d := range raw {
			isDir := fmt.Sprint(d["f"]) == "0"
			name := fmt.Sprint(d["n"])
			if isDir {
				subFiles, err := collectDirFiles(ops, fmt.Sprint(d["cid"]), basePath+"/"+name)
				if err != nil {
					return nil, err
				}
				files = append(files, subFiles...)
			} else {
				size := int64(0)
				if s, ok := d["s"].(float64); ok {
					size = int64(s)
				}
				sha1 := fmt.Sprint(d["sha"])
				if sha1 == "<nil>" {
					sha1 = ""
				}
				pickCode := fmt.Sprint(d["pc"])
				if pickCode == "<nil>" || pickCode == "" {
					pickCode = fmt.Sprint(d["pickcode"])
				}
				if pickCode == "<nil>" {
					pickCode = ""
				}
				files = append(files, remoteFile{
					Fid:      fmt.Sprint(d["fid"]),
					Name:     name,
					Path:     basePath,
					Size:     size,
					Sha1:     sha1,
					PickCode: pickCode,
				})
			}
		}
		if len(raw) == 0 || offset+len(raw) >= count {
			break
		}
		offset += len(raw)
	}
	return files, nil
}

// orgGuards 整理防误伤守卫：
// 当扫描根（待整理/转存目录）位于媒体库、已存在、冗余三棵子树的同级或上层时，
// 这些子树内的条目一律跳过——绝不把库内内容当待整理素材重排或搬进冗余。
// 正常布局（待整理在库内/库外独立）不受影响；OpenAPI 无 Cookie 通道取不到
// 目录绝对路径时守卫自动失效（靠 trigger 层校验兜底）
type orgGuards struct {
	cookie    string
	acct      uint // 哪个账号（别的账号查路径不走缓存）
	memo      map[string]dirInfo
	absCache  map[string]string
	protected []string // 受保护子树绝对路径（尾 / 已去除）
	active    bool     // 扫描根是否覆盖到任一保护子树
}

// newOrgGuards 计算扫描根与三棵保护子树的空间关系
func newOrgGuards(cookie, scanCid string, cfg *OrgConfig) *orgGuards {
	g := &orgGuards{cookie: cookie, acct: cfg.Account, memo: map[string]dirInfo{}, absCache: map[string]string{}}
	if cookie == "" {
		return g
	}
	for _, cid := range append([]string{cfg.Library, cfg.Existing, cfg.Redundant, cfg.Unrecognized}, cfg.OtherLibs...) {
		if cid == "" {
			continue
		}
		if a := g.absOf(cid); a != "" {
			g.protected = append(g.protected, strings.TrimSuffix(a, "/"))
		}
	}
	// 转存目录同样是保护子树——但仅当它不是扫描根时：
	// 转存触发场景（Pending 被替换成转存目录）要正常处理其内容
	if cfg.ShareCid != "" && cfg.ShareCid != scanCid {
		if a := g.absOf(cfg.ShareCid); a != "" {
			g.protected = append(g.protected, strings.TrimSuffix(a, "/"))
		}
	}
	scanAbs := strings.TrimSuffix(g.absOf(scanCid), "/")
	for _, p := range g.protected {
		if scanAbs != "" && (p == scanAbs || strings.HasPrefix(p, scanAbs+"/")) {
			g.active = true
			break
		}
	}
	return g
}

// absOf 保护子树路径。走 absPathOfFresh 而不是缓存版：
// 这个值算错的后果是守卫失效、库内内容被当成待整理素材重排，
// 而 g.absCache 已经保证了单次整理里每个 cid 只查一次，代价就是几个请求
func (g *orgGuards) absOf(cid string) string {
	if a, ok := g.absCache[cid]; ok {
		return a
	}
	a := absPathOfFresh(g.cookie, cid)
	if g.acct != acctMain {
		a, _ = acctDirAbs(g.cookie, cid) // 别的账号不写路径缓存（account115.go）
	}
	g.absCache[cid] = a
	return a
}

// skip 报告条目是否位于保护子树内（目录传自身 cid，文件传父目录 cid）。
// 仅在 active 模式下生效；路径取不到时宁可放行（由日志暴露异常布局）
func (g *orgGuards) skip(cid string) bool {
	if g == nil || !g.active || cid == "" {
		return false
	}
	a := strings.TrimSuffix(g.absOf(cid), "/")
	if a == "" {
		return false
	}
	for _, p := range g.protected {
		if a == p || strings.HasPrefix(a+"/", p+"/") {
			return true
		}
	}
	return false
}

// runOrganizeEngine 整理引擎核心逻辑
// 按目录级别整理：识别视频→分类→移动整个目录（视频+字幕+NFO+标准图片）到影视库
func runOrganizeEngine(ops *pan115Ops, cfg *OrgConfig, sink *orgSink, onLog func(string)) ([]OrganizeResult, int) {
	results := []OrganizeResult{}
	if !orgStepEnabled("recognize") || !orgStepEnabled("move") { onLog("○ 自动整理跳过：识别或移动步骤已关闭，源文件保持原位");return results,0 }
	successCount := 0

	// 扫描根不能直接指向媒体库；只允许配置的转存/待整理来源。
	if cfg.Pending == "" || cfg.Pending == cfg.Library {
		onLog("○ 跳过：扫描目录为空或为已入库媒体库，仅整理转存/待整理目录")
		return results, 0
	}
	// 加载 TMDB 客户端
	tc, err := loadTmdbClient()
	if err != nil {
		onLog("✗ TMDB 配置错误: " + err.Error())
		return results, 0
	}

	// 加载替换规则
	replaceRules := loadReplaceRules()

	// 加载重命名模板配置
	ensureRenameTpl()

	// 先列待整理目录：绝大多数轮次它是空的（定时任务 10 分钟一跑），
	// 空转就该在这里结束。库根绝对路径要爬目录链、每层一次 115 调用，
	// 放在这之前等于每轮都为「没活干」先付几次请求
	topEntries, err := listPendingTopLevel(ops, cfg.Pending)
	if err != nil {
		onLog("✗ 遍历待整理目录失败: " + err.Error())
		return results, 0
	}

	if len(topEntries) == 0 {
		return results, 0 // 空转静默：每个库一轮，守望者每分钟也来，不为空目录刷日志
	}

	// 库根绝对路径（去重记录的网盘验证用；OpenAPI 通道取不到则跳过验证）
	libAbs := ""
	if ops.cookie != "" {
		libAbs = orgDirAbs(ops, cfg.Library)
	}
	ctx := &orgCtx{ops: ops, cfg: cfg, tc: tc, rules: replaceRules, libAbs: libAbs, sink: sink,
		pruner: newDirPruner(ops, orgProtectedCids(cfg), onLog), onLog: onLog,
		held: loadAwaiting(), handled: map[string]bool{}}

	// 五个工作区根目录（媒体库/待整理/已存在/冗余/转存目录）永不被移动：
	// 引擎只往它们里面放内容，目录自身绝不能被当作影视条目处理
	// （否则会出现"已经存在文件夹移进自己"、转存目录被当容器壳搬进冗余等事故）。
	// 绑定了媒体库的转存子目录同样不是条目，展开成它里面一层、各自以子目录为扫描根（stagingsub.go）
	topEntries, ctxs := stagingWork(ctx, expandStagingEntries(orgLister(ops), cfg, topEntries, onLog))
	logHeldOnce(sink.heldSkips, onLog, time.Now())
	if len(topEntries) == 0 {
		return results, 0 // 空转静默：定时任务每 10 分钟一轮，不为空目录刷日志
	}

	onLog(fmt.Sprintf("发现 %d 个条目，开始整理...", len(topEntries)))

	guards := newOrgGuards(ops.cookie, cfg.Pending, cfg)
	if guards.active {
		onLog("⚠ 扫描根覆盖到媒体库/已存在/冗余目录，这些子树内的条目将被跳过（防误整理库内容）")
	}

	defer holdMediaNotif()() // 一轮整理的入库通知收尾后一起发，多季合集不再一季一条
	done := 0
	for i, entry := range topEntries {
		// 用户在任务队列里点了停止：做完上一个条目就收工，剩下的留在原处等下一轮
		if jobStopRequested() {
			onLog(fmt.Sprintf("○ 已按要求停止：完成 %d/%d 个条目，其余留在原处", i, len(topEntries)))
			break
		}
		SetTaskProgress(fmt.Sprintf("整理 %d/%d：%s", i+1, len(topEntries), truncateStr(entry.Name, 40)))
		setJobProgress("整理", i, len(topEntries), truncateStr(entry.Name, 60))
		results = append(results, processEntry(ctxs[i], guards, entry, 0, &successCount)...)
		done = i + 1
		time.Sleep(300 * time.Millisecond)
	}
	// 循环里只在「开始处理第 i 条」时报 i，最后一条做完没人补：
	// 不补的话任务收尾落库的进度永远停在「整理 0/1」这种半截数字
	setJobProgress("", done, progressKeep, "")
	ctx.pruner.flush()
	SetTaskProgress("")

	return results, successCount
}

// processEntry 处理一个顶层条目：
//   - 目录不含直接视频文件但含子目录 → 容器目录（如用户把多部剧放进同一文件夹），
//     递归处理每个子目录（每部剧独立识别入库），容器自身最后移到冗余
//   - 其余目录 → 单部影视目录
//   - 文件 → 散视频
func processEntry(ctx *orgCtx, guards *orgGuards, entry dirEntry, depth int, successCount *int) []OrganizeResult {
	ops, cfg, onLog := ctx.ops, ctx.cfg, ctx.onLog
	results := []OrganizeResult{}
	// 库子树防护：目录传自身 cid，文件传父目录 cid；命中保护子树直接放行不处理
	if guards.skip(entry.Cid) {
		onLog(fmt.Sprintf("○ 跳过媒体库/工作区内条目: %s（整理不处理库内内容）", entry.Name))
		return results
	}
	if ctx.handled[entry.Fid] {
		return results // 已随同前缀的散文件一起入库
	}
	if depth == 0 {
		ctx.top = entry.Name
		defer func() { ctx.top = "" }()
	}
	if ref, ok := ctx.held[entry.Fid]; ok {
		if ctx.cfg.ManualConfirm || ref.sticky() {
			onLog(fmt.Sprintf("⏸ %s - 等待人工确认（整理记录 → 待确认），本轮跳过", entry.Name))
			return results
		}
		// 开关已经关了：按自动整理走，结果写回那条待确认记录，而不是再添一行
		ctx.adoptAwaiting(ref)
		defer ctx.releaseAwaiting(ref)
	}
	if !entry.IsDir {
		if classifyFile(entry.Name) != FileTypeVideo {
			// 顶层散落垃圾（txt/url 等）清进冗余，其余非视频跳过并留痕
			if classifyFile(entry.Name) == FileTypeJunk {
				if err := ops.moveFiles(cfg.Redundant, []string{entry.Fid}); err == nil {
					onLog(fmt.Sprintf("○ %s - 顶层垃圾文件，已移到冗余", entry.Name))
				}
				return results
			}
			onLog(fmt.Sprintf("○ %s - 顶层非视频文件，跳过", entry.Name))
			return results
		}
		if cfg.MinSize > 0 && entry.Size > 0 && entry.Size < cfg.MinSize*1024*1024 {
			onLog(fmt.Sprintf("○ %s - 仅 %.1fMB（小于最小体积 %dMB），跳过", entry.Name, float64(entry.Size)/1024/1024, cfg.MinSize))
			return results
		}
		f := remoteFile{Fid: entry.Fid, Name: entry.Name, Size: entry.Size, Sha1: entry.Sha1, PickCode: entry.PickCode}
		result := processSingleFileWithSiblings(ctx, f)
		results = append(results, result...)
		for _, r := range results {
			if r.Status == "success" {
				*successCount++
			}
		}
		return results
	}

	// 列直接子条目判断是否为容器目录
	direct, err := listPendingTopLevel(ops, entry.Cid)
	if err == nil && depth < 3 {
		excluded := cfg.workspaceRootCids()
		hasDirectVideo := false
		var subDirs []dirEntry
		for _, c := range direct {
			if c.IsDir {
				if !excluded[c.Cid] {
					subDirs = append(subDirs, c)
				}
			} else if classifyFile(c.Name) == FileTypeVideo {
				hasDirectVideo = true
			}
		}
		if !hasDirectVideo && len(subDirs) > 0 {
			onLog(fmt.Sprintf("▣ %s/ 为容器目录（无直接视频，含 %d 个子目录），逐个处理", entry.Name, len(subDirs)))
			recsBefore := len(ctx.sink.recordsSnapshot())
			for _, child := range subDirs {
				child.Parent = entry.Name
				results = append(results, processEntry(ctx, guards, child, depth+1, successCount)...)
			}
			// 容器壳处理：重新列目录确认真的空了才移冗余；
			// 有残留（移动失败/未识别跳过的条目）时保留原地，避免误吞内容目录
			remaining, relistErr := listPendingTopLevel(ops, entry.Cid)
			if relistErr != nil {
				onLog(fmt.Sprintf("○ %s/ - 复查目录失败，保留原地: %v", entry.Name, relistErr))
				return results
			}
			if adoptContainerMeta(ctx, entry, remaining, ctx.sink.recordsSnapshot()[recsBefore:]) {
				if remaining, relistErr = listPendingTopLevel(ops, entry.Cid); relistErr != nil {
					onLog(fmt.Sprintf("○ %s/ - 复查目录失败，保留原地: %v", entry.Name, relistErr))
					return results
				}
			}
			if len(remaining) > 0 {
				// 散落的纯垃圾文件（txt/url 广告等）可随壳一起清进冗余
				allJunk, junkFids := true, []string{}
				for _, r := range remaining {
					if r.IsDir || classifyFile(r.Name) != FileTypeJunk {
						allJunk = false
						break
					}
					junkFids = append(junkFids, r.Fid)
				}
				if allJunk && len(junkFids) > 0 {
					// 和子条目的垃圾同一个目录（冗余/剧名/），此前散在冗余根下认不出是谁的
					if _, err := moveToHoldingDir(ops, cfg.Redundant, entry.Name, junkFids); err == nil {
						onLog(fmt.Sprintf("○ %s/ - 容器内 %d 个垃圾文件已移到 冗余/%s", entry.Name, len(junkFids), sanitizePath(entry.Name)))
						remaining, _ = listPendingTopLevel(ops, entry.Cid)
					}
				}
			}
			if len(remaining) == 0 {
				ctx.pruner.mark(entry.Fid, entry.Name)
				onLog(fmt.Sprintf("○ %s/ - 容器目录已清空，收尾统一清理", entry.Name))
			} else {
				onLog(fmt.Sprintf("○ %s/ - 容器目录仍有 %d 个残留条目，保留原地", entry.Name, len(remaining)))
			}
			return results
		}
	}

	// 单部影视目录：收集所有文件识别入库
	subFiles, err := collectDirFiles(ops, entry.Cid, entry.Name)
	if err != nil {
		onLog(fmt.Sprintf("✗ %s/ - 遍历失败: %v", entry.Name, err))
		// 遍历失败是用户要能看见的失败：目录还留在待整理，下轮会重试，
		// 但连续失败（cid 失效/风控）只在日志里一闪而过就没人知道了
		ctx.sink.noteFail(entry.Name+"/", entry.Fid, "dir", "failed", "recognize",
			"读取目录内容失败，留在待整理目录下轮重试: "+err.Error(), nil)
		return results
	}
	if len(subFiles) == 0 {
		if subWrapperLanding(entry.Cid) || subWrapperLanding(entry.Fid) {
			// 订阅刚转存进来、115 还没把文件落进去（subhold.go）：删了文件会光着落到转存目录根上
			onLog(fmt.Sprintf("○ %s/ - 订阅刚转存进来，文件还没到，下轮再看", entry.Name))
			return results
		}
		// 空目录（离线/转存产生的空壳）直接删：不处理会导致守望者
		// 反复"整理后转存目录仍有内容"且无任何日志可查
		ctx.pruner.mark(entry.Fid, entry.Name)
		onLog(fmt.Sprintf("○ %s/ - 空目录（无任何文件），待清理", entry.Name))
		return results
	}
	result := processDir(ctx, entry, subFiles)
	results = append(results, result...)
	for _, r := range result {
		if r.Status == "success" {
			*successCount++
		}
	}
	return results
}

// fileKindSummary 按类型汇总条目里的文件数，如「视频 52、字幕 52、NFO/封面 2、其他 3」。
// 剧集目录动辄上百个文件，日志只报「目录 + 每类几个」；电影那种单文件条目才打文件名
func fileKindSummary(files []remoteFile) string {
	var video, sub, meta, junk int
	for _, f := range files {
		switch classifyFile(f.Name) {
		case FileTypeVideo:
			video++
		case FileTypeSubtitle:
			sub++
		case FileTypeNFO, FileTypeStdImage:
			meta++
		default:
			junk++
		}
	}
	var parts []string
	for _, kv := range []struct {
		label string
		n     int
	}{{"视频", video}, {"字幕", sub}, {"NFO/封面", meta}, {"其他", junk}} {
		if kv.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", kv.label, kv.n))
		}
	}
	if len(parts) == 0 {
		return "空"
	}
	return strings.Join(parts, "、")
}

// processDir 处理一个子目录（包含多个文件的影视目录）
func processDir(ctx *orgCtx, dir dirEntry, files []remoteFile) []OrganizeResult {
	ctx.sink.recog = recogMeta{} // 识别之前就失败的记录不带键
	ctx.enterLib("")             // 库由分类决定，先切回主库，别沿用上一个条目的
	ops, cfg, tc, replaceRules, libAbs, onLog := ctx.ops, ctx.cfg, ctx.tc, ctx.rules, ctx.libAbs, ctx.onLog
	var results []OrganizeResult

	// 记录快照：整理记录要能在事后定位这些文件（fid 在 115 上移动/改名后不变），
	// 所以失败分支也照样登记，用户才能在记录页点「重新整理」把它们捞回来
	snapshot := func(names map[string]string) []orgRecordFile {
		out := make([]orgRecordFile, 0, len(files))
		for _, f := range files {
			n := f.Name
			if names != nil {
				if v, ok := names[f.Fid]; ok {
					n = v
				}
			}
			out = append(out, orgRecordFile{
				Fid: f.Fid, Name: n, Orig: recordOrig(f.Name, n), Dir: f.Path, Kind: recordFileKind(n),
				PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1,
			})
		}
		return out
	}
	fail := func(status, stage, msg string) {
		ctx.sink.noteFail(dir.Name+"/", dir.Fid, "dir", status, stage, msg, snapshot(nil))
	}
	failMedia := func(status, stage, msg string, media *TmdbMedia, category, targetDir string) {
		rec := &model.OrganizeRecord{
			Source: dir.Name + "/", SourceFid: dir.Fid, SourceKind: "dir",
			Status: status, Stage: stage, Message: msg,
			Category: category, TargetDir: targetDir,
			Files: marshalRecordFiles(snapshot(nil)),
		}
		if media != nil {
			rec.TmdbID, rec.Title, rec.Year, rec.MediaType, rec.PosterPath =
				media.TmdbID, media.Title, media.Year, media.MediaType, media.PosterPath
		}
		ctx.sink.note(rec)
	}

	// 分流视频：正片 vs 广告/引流（清洗后无有效内容名、仍含域名、或小于
	// 最小体积的"视频"是广告载体，不能重命名成正片名混入库）
	var videoFiles []remoteFile
	var adFids []string      // 广告/超小视频：循环后合并一次移动（逐个移动每个要过写限流）
	var adFiles []remoteFile // 同批文件的指纹登记用
	minBytes := int64(cfg.MinSize) * 1024 * 1024
	for _, f := range files {
		if classifyFile(f.Name) != FileTypeVideo {
			continue
		}
		switch {
		case isAdOnlyVideo(f.Name):
			onLog(fmt.Sprintf("○ %s - 广告/引流视频，移到冗余", f.Name))
			adFids = append(adFids, f.Fid)
			adFiles = append(adFiles, f)
		case minBytes > 0 && f.Size > 0 && f.Size < minBytes:
			onLog(fmt.Sprintf("○ %s - 仅 %.1fMB（小于最小体积 %dMB），移到冗余", f.Name, float64(f.Size)/1024/1024, cfg.MinSize))
			adFids = append(adFids, f.Fid)
			adFiles = append(adFiles, f)
		default:
			videoFiles = append(videoFiles, f)
		}
	}

	if len(adFids) > 0 {
		if junkCid, err := ops.ensurePath(cfg.Redundant, dir.Name); err == nil {
			ops.moveFiles(junkCid, adFids)
		}
	}

	if len(videoFiles) == 0 {
		// 没有视频文件，整个目录移到冗余
		allFids := make([]string, 0, len(files))
		for _, f := range files {
			allFids = append(allFids, f.Fid)
		}
		if err := ops.moveFiles(cfg.Redundant, []string{dir.Fid}); err != nil {
			onLog(fmt.Sprintf("✗ %s/ - 移动到冗余失败: %v", dir.Name, err))
		} else {
			onLog(fmt.Sprintf("○ %s/ - 无视频文件，已移到冗余", dir.Name))
		}
		fail("unrecognized", "recognize", "目录内没有视频文件，已移到冗余")
		return results
	}

	// 识别用的样本视频：剧集目录取带集号里最大的，其余取最大的（见 pickMainVideo）
	mainVideo := pickMainVideo(videoFiles, replaceRules)

	// 去重方式：不再查本地台账，TMDB 识别后直接查网盘目标目录的 SHA1（checkByCloudSHA1）。
	// 好处：永远准确（查的是网盘实时状态），无本地缓存过期问题。

	// 应用替换规则
	name := mainVideo.Name
	if len(replaceRules) > 0 {
		name = applyReplaceRules(name, replaceRules)
	}
	onLog(fmt.Sprintf("▶ 开始识别: %s/（%s；样本: %s）",
		shortLogName(dir.Name), fileKindSummary(files), shortLogName(mainVideo.Name)))

	// 文件名缺的片名 / 年份 / 季号 / id 标签由各级目录补：子目录 → 顶层目录 → 容器目录。
	// 场景：/西游记.1987/ep01.mkv（片名年份在目录上）、/狂飙/Season 2/E05.mkv（季号在子目录上）
	dirNames := pathDirs(mainVideo.Path, dir.Parent)
	dirParses := parseDirs(dirNames, replaceRules)
	parsed, titleFrom := mergePathContext(parseFileName(name), dirParses, dirNames)
	parsed.Source, parsed.Context = mainVideo.Name, dirNames // AI 增强识别要看原文
	useDirName := titleFrom != ""
	if useDirName {
		onLog(fmt.Sprintf("▣ 文件名 %q 提取不出片名，改用目录名 %q", name, titleFrom))
	}
	ctx.sink.recog.key = recogKey(parsed)

	var media *TmdbMedia
	if ctx.forced != nil {
		media = ctx.forced
		onLog(fmt.Sprintf("✦ 人工确认: %s → %s (%s)", shortLogName(dir.Name), media.Title, media.Year))
	} else {
		if parsed.Title == "" && parsed.TmdbID == 0 {
			if ctx.holdable() || cfg.Unrecognized != "" {
				return append(results, ctx.holdForConfirm(dir.Name+"/", dir.Fid, "dir", nil, parsed, mainVideo.Name,
					snapshot(nil), "文件名与目录名都提取不出片名，请手动指定 TMDB 条目"))
			}
			// 文件名和目录名都无法识别，移到冗余
			moveQuietly(ops, cfg.Redundant, []string{dir.Fid}, dir.Name+"/", onLog)
			onLog(fmt.Sprintf("○ %s/ - 无法提取标题，已移到冗余", dir.Name))
			fail("unrecognized", "recognize", "文件名与目录名都提取不出片名，已移到冗余")
			return results
		}

		// TMDB 识别
		var err error
		media, err = tc.recognize(parsed)
		if err == nil {
			// 订阅包装目录里的：内容自己的名字年份对得上订阅那部就按它认（subhint.go）
			media = tc.subHint(media, parseFileName(name), dirParses, dirNames, onLog)
		}
		if err != nil || media == nil {
			// 文件名识别失败 → 如果还没试过目录名，用最近一级能用的目录名再识别一次
			// （文件名自己的片名可能是残缺的，目录名通常更规范）
			if !useDirName && err == nil {
				for i, d := range dirParses {
					if !usableTitle(d.Title) || titleKey(d.Title) == titleKey(parsed.Title) {
						continue
					}
					onLog(fmt.Sprintf("▣ 文件名识别失败，改用目录名 %q 重试", dirNames[i]))
					retry := *parsed
					retry.Title, retry.Year, retry.TmdbID, retry.TmdbKind = d.Title, d.Year, 0, ""
					retry.IsTV = retry.IsTV || d.IsTV
					media, err = tc.recognize(&retry)
					break
				}
			}
			if err != nil || media == nil {
				if err != nil {
					// 瞬时错误（网络抖动/限流）≠ 找不到：绝不移冗余——
					// 好内容被误分流后只能靠人工捞回。留在待整理目录，下轮重试
					results = append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: "TMDB 暂时不可达: " + err.Error()})
					onLog(fmt.Sprintf("○ %s/ - TMDB 暂时不可达（%v），留在待整理目录下轮重试", dir.Name, err))
					fail("failed", "recognize", "TMDB 暂时不可达，留在待整理目录下轮重试: "+err.Error())
					return results
				}
				if ctx.holdable() || cfg.Unrecognized != "" {
					return append(results, ctx.holdForConfirm(dir.Name+"/", dir.Fid, "dir", nil, parsed, mainVideo.Name,
						snapshot(nil), "TMDB 未找到匹配条目，请手动指定"))
				}
				moveQuietly(ops, cfg.Redundant, []string{dir.Fid}, dir.Name+"/", onLog)
				onLog(fmt.Sprintf("○ %s/ - TMDB 未找到匹配，已移到冗余", dir.Name))
				fail("unrecognized", "recognize", "TMDB 未找到匹配条目，已移到冗余")
				return results
			}
		}

		onLog(fmt.Sprintf("✦ 识别成功: %s → %s (%s)", shortLogName(dir.Name), media.Title, media.Year))
		ctx.sink.recog.markAI(media)
		if reason := ctx.aiHold(media); reason != "" {
			return append(results, ctx.holdForConfirm(dir.Name+"/", dir.Fid, "dir", media, parsed, mainVideo.Name,
				snapshot(nil), reason))
		}
		if reason := ctx.twinHold(media); reason != "" {
			return append(results, ctx.holdForConfirm(dir.Name+"/", dir.Fid, "dir", media, parsed, mainVideo.Name,
				snapshot(nil), reason))
		}
		if ctx.holdable() {
			return append(results, ctx.holdForConfirm(dir.Name+"/", dir.Fid, "dir", media, parsed, mainVideo.Name,
				snapshot(nil), ""))
		}
	}

	// 分类 + 选库先于去重
	mediaCopy := *media
	media = &mediaCopy
	media.SortingSource = mainVideo.Name
	category, lerr := ctx.classify(media)
	if lerr != nil {
        if errors.Is(lerr,errSortingUnmatched)&&cfg.Unrecognized!=""{if e:=ops.moveFiles(cfg.Unrecognized,[]string{dir.Fid});e==nil{failMedia("unrecognized","classify","未命中整理策略，已移到未识别目录",media,"","");return append(results,OrganizeResult{FileName:dir.Name+"/",Status:"unrecognized",Message:"未命中整理策略，已移到未识别目录"})}else{lerr=fmt.Errorf("转入未识别目录失败: %w",e)}}
		onLog(fmt.Sprintf("✗ %s/ - %v", dir.Name, lerr))
		results = append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: lerr.Error()})
		failMedia("failed", "move", lerr.Error(), media, category, "")
		return results
	}
	libAbs = ctx.libAbs

	// 文件名没写的画质信息按直链读一点文件头补上（mediaprobe.go，默认关）。
	// 放在识别与人工确认之后：停下等确认的条目不读，读也是一次 115 请求。
	// 目录名模板也可能用到画质变量，所以主视频要在算目录名之前读
	probes := ctx.probeSessionFor(media)
	parsed.Media = probes.overlayFor(mainVideo, mainVideo.Name)

	// 直接查网盘去重（不依赖本地缓存表，不会过期）
	// 检查网盘目标目录里是否有相同 SHA1 的文件
	if len(videoFiles) == 1 && !ctx.keepSource && checkByCloudSHA1(ops, media, cfg, libAbs, mainVideo.Sha1, parsed, mainVideo.Name) {
		if err := ops.moveFiles(cfg.Existing, []string{dir.Fid}); err != nil {
			onLog(fmt.Sprintf("✗ %s/ - 移动到已存在失败: %v", dir.Name, err))
		} else {
			onLog(fmt.Sprintf("○ %s/ → 已存在: %s (%s)，已移到已存在目录", dir.Name, media.Title, media.Year))
		}
		for _, vf := range videoFiles {
			results = append(results, OrganizeResult{FileName: vf.Name, Status: "exists", Title: media.Title, Year: media.Year, MediaType: media.MediaType,
				Message: "网盘已有相同文件"})
		}
		failMedia("exists", "recognize", "网盘已有相同文件，已移到已存在目录", media, "", "")
		return results
	}

	// 目标目录先算出来：洗版要按「这个新文件将要落到哪个库内目录」去查
	// 库内现有版本，不能再依赖 MediaLibrary 记录（同步建起来的库没有那张表的行）
	newPath := buildNewNameWithTemplate(media, parsed, mainVideo.Name)
    if !orgStepEnabled("rename") {newPath=unchangedEntryPath(dir.Name,mainVideo.Name)}
	targetDir := libSubPath(categoryDir(media.MediaType, category), pathDir(newPath))
	holdingDir := recognizedHoldingDir(media, parsed, mainVideo.Name)
	if holdingDir == "" {
		holdingDir = sourceHoldingDir(dir.Name, parsed.Title)
	}

	// 每一集的季集解析只算这一次：洗版判定、改名、落点都读它。
	// 剧集先过一遍全剧连续编号换算（S07E166 → S07E22，判定极保守，见 absepisode.go）
	eps := episodeParses(videoFiles, replaceRules, parsed)
	if media.MediaType == "tv" {
		remapAbsEpisodesTmdb(tc, media, eps, onLog)
		matchSpecialsTmdb(tc, media, eps, videoNames(videoFiles), onLog)
	}
	judgeName := map[string]string{} // 原名 → 洗版 / 同集多份排名看的名字（带上读到的画质）
	for _, vf := range videoFiles {
		if p := eps[vf.Fid]; p != nil {
			p.Media = probes.overlayFor(vf, vf.Name)
			judgeName[vf.Name] = probeJudgeName(copyJudgeName(vf.Name, dir.Name+"/"+vf.Path), p.Media)
		}
	}
	probes.done()
	judgeOf := func(name string) string {
		if j, ok := judgeName[name]; ok {
			return j
		}
		return name
	}
	// 标题目录与兜底落点。模板对季号 0 不插季目录，newPath 只有「标题/文件」两段，
	// 此前照样把 parts[1]（文件名）当季目录名建了出来，所以剧集要三段以上才取季目录
	parts := strings.Split(newPath, "/")
	rootRel := libSubPath(categoryDir(media.MediaType, category), parts[0])
	fallbackRel := rootRel // 电影同标题目录；剧集为主视频的季目录
	if media.MediaType == "tv" && len(parts) >= 3 {
		fallbackRel = rootRel + "/" + parts[1]
	}
	// 洗版要按「这一集将要落到哪个目录」查库内版本，和真正搬过去的目录必须是同一个
	vplace := placeEntryFiles(media, category, rootRel, fallbackRel, videoFiles, nil, eps)

	// 洗版**判定**必须逐文件做（主视频重复或画质不佳，不代表同目录的新增集也该拒收），
	// 但**执行**一律攒到判完再发。逐集各发一次 115 写请求要过 3 秒写间隔：
	// 153 集的动漫光让位 + 移「已存在」就是十几分钟，这段时间整理一直占着 taskMu，
	// 增量同步每 30 秒来一次全被挡回去（现场日志：转存后 2 分半还没开始整理）
	sc := newWashScanner(ops, cfg).inLib(ctx.libName())
	st := ctx.washStrategyFor(media.MediaType, category)
	// 手动提交的、判输了：先不移「已存在」，停下来问要不要强制洗版（orgwashask.go）
	ask := ctx.washAsk(dir.Fid, dir.Name, dir.Parent)
	var asked []remoteFile // 停下来问的视频
	var askItems []washAskItem
	var accepted []remoteFile
	planOf := map[string]*washPlan{} // fid → 让旧版让位的计划（撞名停下 / 移走的不执行）
	var rejectFids []string          // 判为已存在的视频 + 跟着它命名的字幕
	var rejectFiles []orgRecordFile  // 同一批的整理记录快照
	rejectVideos, sameFileVideos := 0, 0
	firstWhy := "" // 第一份判输的为什么没换（整理记录上带一句）
	excluded := map[string]bool{}
	take := func(f remoteFile) {
		excluded[f.Fid] = true
		rejectFids = append(rejectFids, f.Fid)
		rejectFiles = append(rejectFiles, orgRecordFile{Fid: f.Fid, Name: f.Name,
			Kind: recordFileKind(f.Name), PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1})
	}
	// 「同一份文件」的逐集判定行只打前几条：同一个分享转存两次，80 集就是 80 行
	// 一模一样的话，真正要看的其他判定被冲得找不到。总数在下面的汇总行里
	const sameFileLogMax = 3
	for _, vf := range videoFiles {
		vdir := vplace.relOf[vf.Fid]
		var lines []string
		capture := func(s string) { lines = append(lines, s) }
		// 兜底只在确实没配策略时走：此前无条件先跑一遍，配了策略的用户也会
		// 看到「未配置洗版策略」（现场：武林外传 80 集，每集两行、互相矛盾）
		var plan washPlan
		if st != nil {
			plan = decideWash(media, washFile{Name: judgeOf(vf.Name), Size: vf.Size}, vf.Sha1, vdir, st, sc.libFiles(vdir), sc.sameFile(vf.Sha1), capture)
		} else {
			plan = washNoStrategy(vf.Name, sc.sameFile(vf.Sha1), capture)
		}
		if plan.decision != washSameFile || sameFileVideos < sameFileLogMax {
			for _, l := range lines {
				onLog(l)
			}
		}
		if plan.decision == washReplaced {
			p := plan
			planOf[vf.Fid] = &p
		}
		if plan.decision != washNotBetter && plan.decision != washSameFile {
			accepted = append(accepted, vf)
			continue
		}
		if plan.decision == washNotBetter && ask && !copyAudioCovered(plan.why) {
			excluded[vf.Fid] = true
			asked = append(asked, vf)
			askItems = append(askItems, washAskItem{Fid: vf.Fid, Name: vf.Name, Old: plan.oldName, Why: plan.why})
			continue
		}
		rejectVideos++
		if plan.decision == washSameFile {
			sameFileVideos++
		} else if firstWhy == "" {
			firstWhy = plan.why
		}
		take(vf)
		for _, af := range files {
			if classifyFile(af.Name) == FileTypeSubtitle && strings.HasPrefix(af.Name, baseName(vf.Name)+".") {
				take(af)
			}
		}
		results = append(results, OrganizeResult{FileName: vf.Name, Status: "exists", Title: media.Title,
			Year: media.Year, MediaType: media.MediaType, Message: washExistsMsgWhy(plan.decision, plan.why)})
	}
	// 同一次整理里几份不同的文件改出同一个名字（同一集的粤语 / 英语两份）：不替用户挑，
	// 停下来让用户选；sha1 相同的多余副本直接移冗余（orgdup.go）。必须在任何改名 / 搬移之前：
	// 115 遇到同名会把后到的悄悄改成「xxx(1).mkv」，记录、台账、STRM 就和网盘对不上了
	// 库里已有、改名后同名的（不是同一份文件，洗版也没把它换掉）同样算进来问：
	// 这次让位的旧版不算（马上就搬走了）
	targets := map[string]string{}
	for _, vf := range accepted {
		targets[vf.Fid] = vplace.relOf[vf.Fid] + "/" + plannedVideoName(media, vf, eps[vf.Fid], "")
	}
	leaving := map[string]bool{}
	for _, p := range planOf {
		for _, v := range p.victims {
			leaving[v.FileID] = true
		}
	}
	var batchDrops []remoteFile
	for i := range accepted {
		accepted[i].CopyHint = judgeOf(accepted[i].Name)
	}
	var copyRules []washRule
	if st != nil {
		copyRules = st.PriorityLevel
	}
	accepted, batchDrops = selectMediaCopies(accepted, func(f remoteFile) string { return copyIdentity(media.MediaType, f, vplace.relOf[f.Fid]) }, copyRules)
	// 只有最终入库版本的让位计划才生效；筛掉的版本不能把旧版提前算作离开。
	leaving = map[string]bool{}
	for _, f := range accepted {
		if p := planOf[f.Fid]; p != nil {
			for _, v := range p.victims {
				leaving[v.FileID] = true
			}
		}
	}
	targets = map[string]string{}
	for _, vf := range accepted {
		targets[vf.Fid] = vplace.relOf[vf.Fid] + "/" + plannedVideoName(media, vf, eps[vf.Fid], "")
	}
	libClash, libTarget := libraryClashes(targets, sc.libFiles, leaving)
	if loadMediaCopiesConfig().configured {
		for i := range libClash {
			rows := sc.libFiles(pathDir(libTarget[libClash[i].Fid]))
			libClash[i].CopyHint = copyLedgerNames(media, rows)[libClash[i].Fid]
		}
	}
	dup := settleCollisions(accepted, func(vf remoteFile) (string, string) {
		if t, ok := libTarget[vf.Fid]; ok {
			return t, ""
		}
		ep := ""
		if p := eps[vf.Fid]; p != nil && p.Episode > 0 && media.MediaType == "tv" {
			ep = fmt.Sprintf("S%02d%s", p.Season, p.episodeTag())
		}
		return targets[vf.Fid], ep
	}, func(name string) int { return washRankIn(st, judgeOf(name)) }, ctx.dupChoice, libClash...)
	dup.drop = append(dup.drop, batchDrops...)
	// 源目录里还有等着选 / 等着回答的文件：收尾不收拾源目录
	holdLeft := len(dup.held) > 0 || len(asked) > 0 || ctx.keepSource
	if len(asked) > 0 {
		held := append(append([]remoteFile(nil), asked...), dupCompanions(asked, files)...)
		for _, f := range held {
			excluded[f.Fid] = true
		}
		results = append(results, ctx.holdWash(dir.Name+"/", dir.Fid, "dir", media, category, rootRel, asked, held, askItems)...)
	}
	if dup.changed() {
		accepted = dup.keep
		if len(dup.drop) > 0 {
			dropFiles := append(append([]remoteFile(nil), dup.drop...), dupCompanions(dup.drop, files)...)
			fids := make([]string, 0, len(dropFiles))
			for _, f := range dropFiles {
				fids = append(fids, f.Fid)
				excluded[f.Fid] = true
			}
			junkRel := redundantEntryRel(dir)
			if _, err := moveToHoldingDir(ops, cfg.Redundant, junkRel, fids); err != nil {
				failMedia("failed", "move", "撞名的多余文件移到冗余失败: "+err.Error(), media, category, targetDir)
				return append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: err.Error()})
			}
			what := fmt.Sprintf("%d 个不要的版本", len(dup.drop)-dup.copies)
			if dup.copies == len(dup.drop) {
				what = fmt.Sprintf("%d 个重复副本（sha1 相同）", dup.copies)
			} else if dup.copies > 0 {
				what = fmt.Sprintf("%d 个不要的版本与 %d 个重复副本", len(dup.drop)-dup.copies, dup.copies)
			}
			onLog(fmt.Sprintf("○ %s/ - 撞名处理：%s已移到 冗余/%s", dir.Name, what, junkRel))
		}
		// 用户选了「只留新的」：库里那份先让位（移冗余、清台账与本地产物），新的才能用这个名字
		if err := dropLibraryCopies(ops, cfg, media, dup.libDrop, libTarget, sc.libFiles, onLog); err != nil {
			failMedia("failed", "move", "库内同名的那份移到冗余失败: "+err.Error(), media, category, targetDir)
			return append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: err.Error()})
		}
		if holdLeft {
			var heldVideos []remoteFile
			for _, vf := range videoFiles {
				if dup.heldFids[vf.Fid] {
					heldVideos = append(heldVideos, vf)
				}
			}
			heldFiles := append(append([]remoteFile(nil), heldVideos...), dupCompanions(heldVideos, files)...)
			recFiles := make([]orgRecordFile, 0, len(heldFiles))
			var heldSize int64
			for _, f := range heldFiles {
				excluded[f.Fid] = true
				recFiles = append(recFiles, orgRecordFile{Fid: f.Fid, Name: f.Name, Dir: f.Path,
					Kind: recordFileKind(f.Name), PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1})
			}
			for _, v := range heldVideos {
				heldSize += v.Size
			}
			groupsJSON, _ := json.Marshal(dup.held)
			msg := dupHoldMessage(dup.held)
			onLog(fmt.Sprintf("⏸ %s/ - %s（整理记录 → 待确认），其余照常入库", dir.Name, msg))
			heldRec := &model.OrganizeRecord{
				Source: dir.Name + "/", SourceFid: dir.Fid, SourceKind: "dir",
				Status: orgStatusAwaiting, Stage: "confirm", Message: msg,
				TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
				MediaType: media.MediaType, PosterPath: media.PosterPath,
				Category: category, TargetDir: rootRel,
				Files: marshalRecordFiles(recFiles), VideoCount: len(heldVideos), TotalSize: heldSize,
				HoldDup: true, DupGroups: string(groupsJSON),
			}
			ctx.sink.note(heldRec)
			go notifyDupHold(heldRec) // TG 带按钮、企微写回复指令（orgdupbot.go）
			for _, v := range heldVideos {
				results = append(results, OrganizeResult{FileName: v.Name, Status: orgStatusAwaiting, Title: media.Title,
					Year: media.Year, MediaType: media.MediaType, Message: msg})
			}
		}
	}
	// 让位计划只给真要入库的：停下的、移冗余的不能先把旧版挤走。
	// 几份都保留时它们顶的是同一个旧版，让位的台账行去重，否则同一批文件会被搬两次
	var plans []*washPlan
	claimed := map[string]*washPlan{}
	for _, vf := range accepted {
		p := planOf[vf.Fid]
		if p == nil {
			continue
		}
		// 新版最终落点（含 #A #B）：旧版 STRM 同名时它的集 NFO / 剧照留给新版用
		landing := vplace.relOf[vf.Fid] + "/" + plannedVideoName(media, vf, eps[vf.Fid], dup.variants[vf.Fid])
		var victims []model.SyncedFile
		for _, v := range p.victims {
			if owner := claimed[v.FileID]; owner != nil {
				owner.landing = append(owner.landing, landing) // 顶的是同一个旧版，落点算到先认领的那份上
				continue
			}
			claimed[v.FileID] = p
			victims = append(victims, v)
		}
		if len(victims) == 0 {
			continue
		}
		p.victims = victims
		p.landing = append(p.landing, landing)
		plans = append(plans, p)
	}
	// 旧版让位：整批一次网盘请求
	if len(plans) > 0 {
		if err := applyWashPlans(ops, cfg, media, st, plans, onLog, notifyEmbyDeleted); err != nil {
			failMedia("failed", "move", "洗版旧版让位失败，保留待整理文件", media, category, targetDir)
			return append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: "洗版旧版让位失败"})
		}
	}
	// 判为已存在的整批搬一次，整理记录也只留一条：一集一条的话 153 集能把
	// 记录页刷满好几页，而它们本来就是同一部片同一次动作
	if len(rejectFids) > 0 {
		if _, err := moveToHoldingDir(ops, cfg.Existing, holdingDir, rejectFids); err != nil {
			failMedia("failed", "move", "移到已存在失败: "+err.Error(), media, category, targetDir)
			return append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: err.Error()})
		}
		reason := washExistsMsg(washNotBetter)
		switch {
		case sameFileVideos == 0 && firstWhy != "":
			reason = washExistsMsgWhy(washNotBetter, firstWhy)
			if rejectVideos > 1 {
				reason += " 等"
			}
		case sameFileVideos == rejectVideos:
			reason = washExistsMsg(washSameFile)
		case sameFileVideos > 0:
			reason = "库内已有同一份文件或更优版本"
		}
		msg := fmt.Sprintf("%s，%d 个视频已移到 已存在/%s", reason, rejectVideos, holdingDir)
		onLog(fmt.Sprintf("○ %s/ - %s", dir.Name, msg))
		stage := ""
		if sameFileVideos == 0 {
			stage = orgStageWash // 全是判输的：「不洗版」，不是「已存在」
		}
		ctx.sink.note(&model.OrganizeRecord{
			Source: dir.Name + "/", SourceFid: dir.Fid, SourceKind: "dir",
			Status: "exists", Stage: stage, Message: msg,
			TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
			MediaType: media.MediaType, PosterPath: media.PosterPath,
			Category: category, TargetDir: targetDir,
			Files: marshalRecordFiles(rejectFiles), VideoCount: rejectVideos,
		})
	}
	if sameFileVideos > sameFileLogMax {
		onLog(fmt.Sprintf("○ 洗版判定: 另有 %d 个视频同样与库内是同一份文件（sha1 相同），逐集日志从略",
			sameFileVideos-sameFileLogMax))
	}
	if len(accepted) == 0 {
		// 全部判为已存在时源目录同样要收拾，和正常入库的收尾一致。
		// 此前直接返回，空壳留在转存目录里，守望者只好再排一轮整理专门来删它。
		// 还有撞名等着选的就不收拾：「还有残留」会被连同内容搬进冗余
		if !holdLeft {
			pruneOrMove(ops, dir.Fid, ctx.pruner.protectedSet(), cfg.Redundant, dir.Name+"/", onLog)
		}
		return results
	}
	videoFiles = accepted
	remaining := make([]remoteFile, 0, len(files))
	for _, f := range files {
		if !excluded[f.Fid] {
			remaining = append(remaining, f)
		}
	}
	files = remaining

	_ = targetDir // 目标目录在下方按新结构创建（标题目录 + 各季目录）

	// 按文件分类移动（规范结构）：
	//   视频 + 字幕 → 各自的季目录（电影为标题目录，见 placeEntryFiles）；NFO + 标准封面图 → 标题目录；垃圾 → 冗余
	onLog(fmt.Sprintf("▣ 目标目录就绪: %s", rootRel))
	rootCid, err := ops.ensurePath(ctx.libCid(), rootRel)
	if err != nil {
		onLog(fmt.Sprintf("✗ %s/ - 创建目录失败: %v（目标=%q）", dir.Name, err, rootRel))
		results = append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: "创建目录失败: " + err.Error()})
		failMedia("failed", "move", "创建目标目录失败: "+err.Error(), media, category, rootRel)
		return results
	}

	var mediaFids, metaFids, junkFids []string
	var metaFiles []remoteFile
	for _, f := range files {
		switch classifyFile(f.Name) {
		case FileTypeVideo:
			// 广告/引流视频与超小视频不随正片入库（此前按扩展名误入 mediaFids，
			// 被前移环节的过滤漏掉、未改名就搬进了库）
			if isAdOnlyVideo(f.Name) || (minBytes > 0 && f.Size > 0 && f.Size < minBytes) {
				junkFids = append(junkFids, f.Fid)
			} else {
				mediaFids = append(mediaFids, f.Fid)
			}
		case FileTypeSubtitle:
			mediaFids = append(mediaFids, f.Fid)
		case FileTypeNFO, FileTypeStdImage:
			metaFiles = append(metaFiles, f) // 剧 / 季 / 集三级分开放，见 placeMeta
		default:
			junkFids = append(junkFids, f.Fid)
		}
	}

	// 先在源目录重命名（批量 batch_rename），再移动到目标。
	// finalNames 是落盘的依据：文件搬过去之后叫什么，只有这里知道
	finalNames := map[string]string{}
	for _, vf := range videoFiles {
		finalNames[vf.Fid] = vf.Name // 补全探测可能已经改过名
	}
	for fid, n := range renameBeforeMove(ops, media, videoFiles, files, eps, dup.variants, onLog) {
		finalNames[fid] = n
	}

	// 视频/字幕 → 各自的季目录（电影为标题目录）。落点要在补全改名之后算：字幕按同名视频认主人
	var subFiles []remoteFile
	for _, f := range files {
		if classifyFile(f.Name) == FileTypeSubtitle {
			subFiles = append(subFiles, f)
		}
	}
	place := placeEntryFiles(media, category, rootRel, fallbackRel, videoFiles, subFiles, eps)
	place.placeMeta(media, rootRel, videoFiles, metaFiles, replaceRules)
	groups := map[string][]string{} // 库内相对目录 → fid
	for _, fid := range mediaFids {
		rel, ok := place.relOf[fid]
		if !ok {
			rel = fallbackRel
		}
		groups[rel] = append(groups[rel], fid)
	}
	// 集 / 季一级的 NFO、图片随所在季目录的视频一起搬（同一次 move），剧一级的另搬进标题目录
	for _, f := range metaFiles {
		if rel, ok := place.relOf[f.Fid]; ok {
			groups[rel] = append(groups[rel], f.Fid)
		} else {
			metaFids = append(metaFids, f.Fid)
		}
	}
	relCid := map[string]string{rootRel: rootCid}
	for _, rel := range place.dirs {
		if len(groups[rel]) == 0 {
			continue
		}
		if _, ok := relCid[rel]; ok {
			continue
		}
		onLog(fmt.Sprintf("▣ 季目录就绪: %s", rel))
		cid, err := ops.ensurePath(ctx.libCid(), rel)
		if err != nil {
			onLog(fmt.Sprintf("✗ %s/ - 创建季目录失败: %v（目标=%q）", dir.Name, err, rel))
			results = append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: "创建季目录失败: " + err.Error()})
			failMedia("failed", "move", "创建季目录失败: "+err.Error(), media, category, rootRel)
			return results
		}
		relCid[rel] = cid
	}
	// 一季一次 move。中途失败时前面几季已经搬走：已搬的照常落盘，没搬的留在原处，
	// 整条记为失败、点「重新整理」补齐 —— 与批量改名半途失败的处理一致（已成功的按新名落盘）
	var movedRels []string
	var moveErr error
	goneFids := map[string]bool{} // 收拾源目录时认「115 还没落定」的刚搬走文件，见 pruneOrMoveSettled
	for _, rel := range place.dirs {
		fids := groups[rel]
		if len(fids) == 0 {
			continue
		}
		onLog(fmt.Sprintf("▣ 移动 %d 个视频/字幕/NFO →%s（cid=%s）", len(fids), rel, relCid[rel]))
		if err := ops.moveFiles(relCid[rel], fids); err != nil {
			moveErr = err
			break
		}
		for _, fid := range fids {
			goneFids[fid] = true
		}
		movedRels = append(movedRels, rel)
	}
	if moveErr != nil && len(movedRels) == 0 {
		onLog(fmt.Sprintf("✗ %s/ - 移动文件失败: %v", dir.Name, moveErr))
		results = append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: "移动文件失败: " + moveErr.Error()})
		failMedia("failed", "move", "移动文件到媒体库失败: "+moveErr.Error(), media, category, rootRel)
		return results
	}
	// 剧一级的封面/NFO → 标题目录
	if len(metaFids) > 0 {
		onLog(fmt.Sprintf("▣ 移动 %d 个 NFO/封面 → %s（cid=%s）", len(metaFids), rootRel, rootCid))
		if err := ops.moveFiles(rootCid, metaFids); err != nil {
			onLog(fmt.Sprintf("○ %s/ - 封面/NFO 移动失败（留在源目录）: %v", dir.Name, err))
		} else {
			for _, fid := range metaFids {
				goneFids[fid] = true
			}
		}
	}

	// 移动无用文件到冗余
	// 容器目录拆出来的子条目（海绵宝宝/Season 1）要带上父目录名：
	// 此前只用子目录名，各部剧的 Season 1 垃圾全混进同一个 冗余/Season 1
	if len(junkFids) > 0 {
		junkRel := redundantEntryRel(dir)
		junkCid, err := ops.ensurePath(cfg.Redundant, junkRel)
		if err != nil {
			onLog(fmt.Sprintf("○ %s/ - 冗余目录创建失败，%d 个无用文件留在原地: %v", dir.Name, len(junkFids), err))
		} else if err := ops.moveFiles(junkCid, junkFids); err != nil {
			onLog(fmt.Sprintf("○ %s/ - %d 个无用文件移到冗余失败: %v", dir.Name, len(junkFids), err))
		} else {
			for _, fid := range junkFids {
				goneFids[fid] = true
			}
			onLog(fmt.Sprintf("○ %s/ - %d 个无用文件已移到 冗余/%s", dir.Name, len(junkFids), junkRel))
		}
	}

	// 海报/封面 → poster.ext（Emby 只认 poster/folder 等标准名，
	// 动漫资源包自带的 海报.png/封面.jpg 不改名不会被刮削器使用）
	for _, f := range files {
		ext := strings.ToLower(pathExt(f.Name))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			continue
		}
		base := strings.ToLower(baseName(f.Name))
		if base != "海报" && base != "封面" {
			continue
		}
		newName := "poster" + pathExt(f.Name)
		if newName != f.Name {
			if err := ops.rename(f.Fid, newName); err != nil {
				onLog(fmt.Sprintf("○ 海报重命名失败 %s: %v", f.Name, err))
			} else {
				onLog(fmt.Sprintf("✓ 海报 %s → %s", f.Name, newName))
				finalNames[f.Fid] = newName
			}
		}
	}

	// 整理完毕收拾源目录：整棵没有文件就删掉（进 115 回收站，可还原）。
	// 此前一律搬进冗余——冗余目录被空壳越堆越多，点进去什么都没有。
	// 注意不能只看直接子项：待整理常见 片名/Season 01/*.mkv，文件搬走后
	// 父目录里还挂着空的 Season 01，pruneOrMove 会递归判断整棵子树
	// 还有撞名等着用户选的文件留在源目录里：不收拾（有残留会被连同内容搬进冗余）
	if holdLeft {
		onLog(fmt.Sprintf("○ %s/ - 源目录里还有等着选的文件，先不收拾", dir.Name))
	} else if _, deferred := pruneOrMoveSettled(ops, dir.Fid, ctx.pruner.protectedSet(), cfg.Redundant, dir.Name+"/", goneFids, onLog); deferred {
		ctx.pruner.mark(dir.Fid, dir.Name+"/")
	}

	// ---- 一条龙落盘：STRM + 附属文件直接由整理写出 ----
	// 到这一步 targetDir / fid / pickcode / 最终文件名全都在手里，
	// 没有任何理由再让增量同步从生活事件里把它们反推一遍
	nameOf := func(f remoteFile) string {
		if n, ok := finalNames[f.Fid]; ok && n != "" {
			return n
		}
		return f.Name
	}
	movedFids := map[string]bool{}
	for _, rel := range movedRels {
		for _, fid := range groups[rel] {
			movedFids[fid] = true
		}
	}
	for _, fid := range metaFids {
		movedFids[fid] = true
	}
	var strmVideos, strmAssets []remoteFile
	recFiles := make([]orgRecordFile, 0, len(files))
	for _, f := range files {
		orig := f.Name
		f.Name = nameOf(f)
		kind := recordFileKind(f.Name)
		recFiles = append(recFiles, orgRecordFile{
			Fid: f.Fid, Name: f.Name, Orig: recordOrig(orig, f.Name), Dir: dir.Name + "/" + f.Path, Kind: kind,
			PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1, Variant: dup.variants[f.Fid],
		})
		if !movedFids[f.Fid] {
			continue // 广告/垃圾已进冗余，不落盘
		}
		if kind == "video" {
			strmVideos = append(strmVideos, f)
		} else if kind == "subtitle" || kind == "meta" {
			strmAssets = append(strmAssets, f)
		}
	}
	// 按季分组落盘：字幕与集 / 季 NFO 跟着自己所在的季，剧一级的 NFO / 封面单独落进标题目录。
	// 本地必须和网盘同一个布局，Emby 读的是本地
	strmCreated, assetsDL := 0, 0
	var titleAssets []remoteFile
	for _, f := range strmAssets {
		if _, ok := place.relOf[f.Fid]; !ok {
			titleAssets = append(titleAssets, f)
		}
	}
	for _, rel := range movedRels {
		var vs, as []remoteFile
		for _, f := range strmVideos {
			if place.relOf[f.Fid] == rel {
				vs = append(vs, f)
			}
		}
		for _, f := range strmAssets {
			if r, ok := place.relOf[f.Fid]; ok && r == rel {
				as = append(as, f)
			}
		}
		sc, dl := ctx.sink.commit(ops, media, rootRel, rel, vs, as)
		strmCreated += sc
		assetsDL += dl
	}
	if len(movedRels) > 0 && len(titleAssets) > 0 {
		_, dl := ctx.sink.commit(ops, media, rootRel, rootRel, nil, titleAssets)
		assetsDL += dl
	}
	landedAt := filepath.Join(ctx.sink.localRoot, filepath.FromSlash(ctx.sink.libRel(rootRel)))
	if len(movedRels) == 1 {
		landedAt = filepath.Join(ctx.sink.localRoot, filepath.FromSlash(ctx.sink.libRel(movedRels[0])))
	} else {
		landedAt += fmt.Sprintf("（%d 个季目录）", len(movedRels))
	}
	onLog(fmt.Sprintf("✓ %s/ - 落盘完成：STRM %d 个、附属 %d 个 → %s", dir.Name, strmCreated, assetsDL, landedAt))

	if moveErr != nil {
		// 搬到一半失败：已搬的几季照常落盘（上面），没搬的留在原处，整条记失败让用户重新整理补齐
		msg := fmt.Sprintf("只搬进了 %d/%d 个季目录，其余留在原处（%v），请点「重新整理」补齐", len(movedRels), len(place.dirs), moveErr)
		onLog(fmt.Sprintf("✗ %s/ - %s", dir.Name, msg))
		ctx.sink.note(&model.OrganizeRecord{
			Source: dir.Name + "/", SourceFid: dir.Fid, SourceKind: "dir",
			Status: "failed", Stage: "move", Message: msg,
			TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
			MediaType: media.MediaType, PosterPath: media.PosterPath,
			Category: category, TargetDir: rootRel, TargetCid: rootCid,
			Files: marshalRecordFiles(recFiles), VideoCount: len(strmVideos),
			TotalSize: sumSizes(strmVideos), StrmCreated: strmCreated,
		})
		return append(results, OrganizeResult{FileName: dir.Name + "/", Status: "failed", Message: msg})
	}

	// 记录到数据库
	recordMedia(media, category, targetDir+"/"+pathBase(newPath))
	ctx.sink.note(&model.OrganizeRecord{
		Source: dir.Name + "/", SourceFid: dir.Fid, SourceKind: "dir",
		Status: "success", Stage: "", Message: fmt.Sprintf("→ %s", targetDir),
		TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
		MediaType: media.MediaType, PosterPath: media.PosterPath,
		Category: category, TargetDir: rootRel, TargetCid: rootCid,
		Files: marshalRecordFiles(recFiles), VideoCount: len(strmVideos),
		TotalSize: sumSizes(strmVideos), StrmCreated: strmCreated,
	})

	// 入库成功通知：TMDB 封面 + 重命名信息 + 详情链接（企微图文卡 / TG 图片）
	// 入库文件统计（视频+字幕+NFO/封面；垃圾文件已移冗余不计）
	movedSet := map[string]bool{}
	for _, f := range mediaFids {
		movedSet[f] = true
	}
	for _, f := range metaFids {
		movedSet[f] = true
	}
	movedCount, movedBytes := 0, int64(0)
	for _, f := range files {
		if movedSet[f.Fid] {
			movedCount++
			movedBytes += f.Size
		}
	}
	// 集数区间按改名后的名字算：原名可能是全剧连续编号（S07E166），换算只体现在新名上
	notifyVideos := make([]remoteFile, len(videoFiles))
	for i, vf := range videoFiles {
		vf.Name = nameOf(vf)
		notifyVideos[i] = vf
	}
	notifyMediaStoredFull(media, category, notifyVideos, mainVideo.Name, movedCount, movedBytes)

	// 生成结果
	for _, vf := range videoFiles {
		results = append(results, OrganizeResult{
			FileName:  vf.Name,
			Status:    "success",
			TmdbID:    media.TmdbID,
			Title:     media.Title,
			Year:      media.Year,
			MediaType: media.MediaType,
			Category:  category,
			TargetDir: targetDir,
			Message:   fmt.Sprintf("→ %s (%s) [%s]", media.Title, media.Year, media.MediaType),
		})
	}
	onLog(fmt.Sprintf("✓ %s/ → %s (%s) [%s/%s] → %s", dir.Name, media.Title, media.Year, category, media.MediaType, targetDir))

	return results
}

// processSingleFileWithSiblings 散文件批量处理：识别第一个文件后，
// 同前缀的其他散文件共享识别结果（一部剧 24 集只需 1 次 TMDB 调用）
// 前缀判定：文件名去掉 EP/SxxExx/集数 部分后剩余部分相同
func processSingleFileWithSiblings(ctx *orgCtx, f remoteFile) []OrganizeResult {
	onLog := ctx.onLog
	// 先识别主文件
	result, rec := processSingleFile(ctx, f)
	if result.Status != "success" {
		return []OrganizeResult{result}
	}

	siblings := seriesSiblings(ctx, f)
	if len(siblings) == 0 {
		return []OrganizeResult{result} // 没有同前缀的其他文件
	}

	onLog(fmt.Sprintf("▣ 发现 %d 个同前缀散文件，共享识别结果批量处理", len(siblings)))

	// 构建与主文件相同的目标（分类/目录/媒体信息从 result 提取不行，
	// 需要重新构造——用主文件的 parsed 和 media）
	// 简化：直接用 processDir 逻辑处理剩余文件
	allResults := append([]OrganizeResult{result}, organizeSiblings(ctx, rec, result, siblings)...)
	successCount := 0
	for _, r := range allResults {
		if r.Status == "success" {
			successCount++
		}
	}

	onLog(fmt.Sprintf("✓ 散文件批量完成: 共 %d 个文件（成功 %d）", len(allResults), successCount))
	return allResults
}

// seriesSiblings 扫描根里与 f 同前缀的其他散视频（同一部剧的其他集）。
// 前缀判定：文件名去掉 EP/SxxExx/集数 部分后剩余部分相同；
// 已经在等人工确认、或本轮已被处理掉的不算
func seriesSiblings(ctx *orgCtx, f remoteFile) []remoteFile {
	mainPrefix := extractSeriesPrefix(f.Name)
	if mainPrefix == "" {
		return nil // 无法提取前缀，不批量处理
	}

	entries, _, err := ctx.ops.listEntries(ctx.cfg.Pending, 0)
	if err != nil {
		return nil // 列表失败，只处理主文件
	}

	var siblings []remoteFile
	for _, e := range entries {
		if fmt.Sprint(e["f"]) != "1" { // 只看文件
			continue
		}
		name := fmt.Sprint(e["n"])
		if name == f.Name {
			continue // 跳过主文件（已处理）
		}
		if classifyFile(name) != FileTypeVideo {
			continue
		}
		if extractSeriesPrefix(name) == mainPrefix {
			sib := remoteFile{
				Fid:  fmt.Sprint(e["fid"]),
				Name: name,
				Size: 0,
				Sha1: nilSprint(e["sha"]),
			}
			if ctx.handled[sib.Fid] || ctx.held[sib.Fid] != nil {
				continue
			}
			if pc := nilSprint(e["pc"]); pc != "" {
				sib.PickCode = pc // 散文件也要能触发补全探测（此前恒缺，静默跳过）
			}
			if sz, ok := e["s"].(float64); ok {
				sib.Size = int64(sz)
			}
			siblings = append(siblings, sib)
		}
	}
	return siblings
}

// seriesEpMarkRe 名字里的集号标记（S01E01 / EP01 / E01 / 第01集），前后不挨字母数字；第 1 组是标记本身
var seriesEpMarkRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(s\d{1,2}e\d{1,4}|ep?\d{2,4}|第\s*\d{1,4}\s*[集话話期])(?:$|[^a-z0-9])`)

// extractSeriesPrefix 提取剧集文件名的系列前缀（去掉 EP/SxxExx/集数部分）
// "BLJXD.2026.EP01.HD1080P..." → "BLJXD.2026"
// "Show.Name.S01E05.720p..." → "Show.Name"
func extractSeriesPrefix(name string) string {
	base := baseName(name)
	// 先在整个名字里找集号标记：只按「.」切段的话，「末路兼职 - S01E01 - 第01集.4K…」这种
	// 用空格和横线隔开的写法一段也认不出，前缀把集号带了进去，8 集各成一组、记录一集一条（2026-10-31 现场）
	if m := seriesEpMarkRe.FindStringSubmatchIndex(base); m != nil {
		return strings.TrimRight(base[:m[2]], " -._[(（【")
	}
	// 按 . 分割，找 EP/SxxExx 位置截断
	parts := strings.Split(base, ".")
	for i, part := range parts {
		upper := strings.ToUpper(part)
		// 匹配 EP01, E01, S01E05, S01E05E06 等
		if len(upper) >= 3 {
			if strings.HasPrefix(upper, "EP") && len(upper) <= 5 && isAllDigits(upper[2:]) {
				return strings.Join(parts[:i], ".")
			}
			if strings.HasPrefix(upper, "S") && strings.Contains(upper, "E") && len(upper) <= 10 {
				return strings.Join(parts[:i], ".")
			}
		}
		// 匹配纯数字段（可能是集数）
		if isAllDigits(part) && len(part) <= 3 && i > 0 {
			// 前一段不是年份（4位）则认为这是集数
			if !isAllDigits(parts[i-1]) || len(parts[i-1]) != 4 {
				return strings.Join(parts[:i], ".")
			}
		}
	}
	return base // 没找到 EP 标记，返回整个基名
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// organizeIdentifiedFile 用已识别的媒体信息处理单个散文件（跳过 TMDB 识别）
// organizeIdentifiedFile 用主文件的识别结果处理一个同前缀兄弟文件。
// 返回结果 + 本文件的记录条目 + 生成的 STRM 数（由调用方并进主记录）
// sibOutcome 同前缀散文件一集的整理结果。files 是这次搬动过的文件（入库或进「已存在」），
// 失败时为空 —— 失败的集还留在原地，下一轮会作为独立条目重新整理并留痕
type sibOutcome struct {
	result   OrganizeResult
	files    []orgRecordFile
	strm     int
	decision string // 判为已存在时的洗版判定（washNotBetter / washSameFile）
	holding  string // 判为已存在时搬进的 已存在/ 下的子目录
	// ask 判输了、停下来问要不要强制洗版（orgwashask.go）；video 是这一集本身
	ask   *washAskItem
	video remoteFile
}

func organizeIdentifiedFile(ctx *orgCtx, f remoteFile, mainResult OrganizeResult) sibOutcome {
	ops, cfg, replaceRules, onLog := ctx.ops, ctx.cfg, ctx.rules, ctx.onLog
	result := OrganizeResult{FileName: f.Name}
	fail := func(msg string) sibOutcome {
		return sibOutcome{result: OrganizeResult{FileName: f.Name, Status: "failed", Message: msg}}
	}

	// sha1 去重不再在这里抢答：它是一句全表查询，命中就直接跳过洗版且不打日志，
	// 用户配着 replace 只能看到「已存在」而无从解释。现在同一份文件的判定
	// 并进 decideWash（wash.go），由策略决定是「真的已存在」还是「位置不规范该让位」

	// 解析文件名获取季集号
	name := f.Name
	if len(replaceRules) > 0 {
		name = applyReplaceRules(name, replaceRules)
	}
	parsed := parseFileName(name)

	// 从主结果提取媒体信息
	// 重新调 recognize 太浪费——用 media 重建
	// 简化：直接构造目标路径
	media := &TmdbMedia{
		Title:     mainResult.Title,
		Year:      mainResult.Year,
		MediaType: mainResult.MediaType,
		TmdbID:    mainResult.TmdbID,
	}

	category := mainResult.Category
	parsed.Media = ctx.probeSessionFor(media).overlayFor(f, f.Name)                  // 与主文件同一个读取会话：同版本的兄弟集沿用
	newPath, targetDir, rootRel := singleFileTarget(media, category, parsed, f.Name) // 明写 S00Exx 的兄弟同样进特别篇目录
	holdingDir := recognizedHoldingDir(media, parsed, f.Name)
	if holdingDir == "" {
		holdingDir = sourceHoldingDir(f.Name, parsed.Title)
	}

	// 洗版判定：每集各判一次（主文件赢了不代表这一集也该顶掉库内的）
	force := ctx.washChoice == washChoiceForce
	switch decision, why, oldName := tryWashReplace(ops, cfg, ctx.libName(), media, probeJudgeName(copyJudgeName(f.Name, f.Path), parsed.Media), f.Size, f.Sha1, targetDir, targetDir+"/"+pathBase(newPath), force, onLog); decision {
	case washFailed:
		return fail("洗版旧版让位失败")
	case washReplaced:
		// 旧版已让位，落入下方正常入库
	case washNotBetter, washSameFile:
		if decision == washNotBetter && !copyAudioCovered(why) && ctx.washAsk(f.Fid, f.Name) {
			// 手动提交的、判输了：原地不动，由 organizeSiblings 汇成一条洗版待确认
			return sibOutcome{result: OrganizeResult{FileName: f.Name, Status: orgStatusAwaiting, Message: why},
				ask: &washAskItem{Fid: f.Fid, Name: f.Name, Old: oldName, Why: why}, video: f}
		}
		holdingCid, err := moveToHoldingDir(ops, cfg.Existing, holdingDir, []string{f.Fid})
		if err != nil {
			return fail("移到已存在失败: " + err.Error())
		}
		attachments := moveSiblingAttachments(ops, cfg.Pending, baseName(f.Name), "", holdingCid, false, onLog)
		msg := washExistsMsgWhy(decision, why) + "，已移到 已存在/" + holdingDir
		onLog(fmt.Sprintf("○ %s - %s", f.Name, msg))
		// 文件已经离开转存/待整理目录，必须带回快照交给调用方登记，
		// 否则记录页里查不到它去了哪（此前这里返回 nil，整批兄弟集的「已存在」无迹可寻）
		files := []orgRecordFile{{Fid: f.Fid, Name: f.Name, Kind: "video", PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1}}
		for _, a := range attachments {
			files = append(files, orgRecordFile{Fid: a.Fid, Name: a.Name, Kind: recordFileKind(a.Name), PickCode: a.PickCode, Sha1: a.Sha1})
		}
		return sibOutcome{result: OrganizeResult{FileName: f.Name, Status: "exists", Message: msg},
			files: files, decision: decision, holding: holdingDir}
	}

	// 兄弟集走独立整理入口，洗版允许共存后同样要在改名之前避开库内落点。
	if loadMediaCopiesConfig().configured {
		rowsOf := func(dir string) []model.SyncedFile { return libraryFilesOf(dir, ctx.libName()) }
		target := targetDir + "/" + pathBase(newPath)
		if clashes, _ := libraryClashes(map[string]string{f.Fid: target}, rowsOf, nil); len(clashes) > 0 {
			newPath = pathDir(newPath) + "/" + nextCopyName(pathBase(newPath), rowsOf(targetDir))
		}
	}
	targetCid, err := ops.ensurePath(ctx.libCid(), targetDir)
	if err != nil {
		return fail("创建目录失败: " + err.Error())
	}

	if err := ops.moveFiles(targetCid, []string{f.Fid}); err != nil {
		return fail("移动失败: " + err.Error())
	}

	// 重命名为标准名
	finalName := f.Name
	if stdName := pathBase(newPath); stdName != "" && stdName != f.Name {
		if err := ops.rename(f.Fid, stdName); err != nil {
			onLog(fmt.Sprintf("○ 重命名失败保持原名 %s: %v", f.Name, err))
		} else {
			onLog(fmt.Sprintf("✓ 重命名 %s → %s", f.Name, stdName))
			finalName = stdName
		}
	}

	// 一条龙落盘（与主文件同一个片目，sink 内部按 key 去重刮削目标）
	video := f
	video.Name = finalName
	strmCreated, _ := ctx.sink.commit(ops, media, rootRel, targetDir, []remoteFile{video}, nil)
	recFiles := []orgRecordFile{{Fid: f.Fid, Name: finalName, Orig: recordOrig(f.Name, finalName), Dir: f.Path,
		Kind: "video", PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1}}

	result.Category = category
	result.TargetDir = targetDir
	result.TmdbID = mainResult.TmdbID
	result.Title = mainResult.Title
	result.Year = mainResult.Year
	result.MediaType = mainResult.MediaType
	result.Status = "success"
	result.Message = fmt.Sprintf("→ %s (%s) [%s] → %s", mainResult.Title, mainResult.Year, category, targetDir)
	onLog(fmt.Sprintf("✓ %s → %s", f.Name, stdPath(newPath)))
	return sibOutcome{result: result, files: recFiles, strm: strmCreated}
}

// organizeSiblings 用主文件的识别结果整理同前缀的其他集。
// 入库的并进主文件那条记录（一部剧的 24 集是一个整理动作，不该刷出 24 行）；
// 判为已存在的另记一条 exists —— 和 processDir 的写法一致，不混进「成功」那条，
// 否则一条记录里成功和已存在搅在一起，看不出哪几集进了库
func organizeSiblings(ctx *orgCtx, rec *model.OrganizeRecord, main OrganizeResult, siblings []remoteFile) []OrganizeResult {
	var out []OrganizeResult
	var exists []sibOutcome
	var asked []remoteFile
	var askItems []washAskItem
	for _, sib := range siblings {
		ctx.handled[sib.Fid] = true
		o := organizeIdentifiedFile(ctx, sib, main)
		if o.ask != nil {
			asked, askItems = append(asked, o.video), append(askItems, *o.ask)
			continue
		}
		out = append(out, o.result)
		switch o.result.Status {
		case "success":
			ctx.sink.appendToRecord(rec, o.files, o.strm, sib.Size)
		case "exists":
			exists = append(exists, o)
		}
	}
	if er := siblingExistsRecord(main, rec, exists); er != nil {
		ctx.sink.note(er)
	}
	if len(asked) > 0 {
		// 判输的几集汇成一条洗版待确认（散文件：字幕在转存目录里同前缀，确认时 processSingleFile 会带上）
		media := &TmdbMedia{Title: main.Title, Year: main.Year, MediaType: main.MediaType, TmdbID: main.TmdbID}
		rootRel := main.TargetDir
		if rec != nil {
			media.PosterPath, rootRel = rec.PosterPath, rec.TargetDir
		}
		out = append(out, ctx.holdWash(asked[0].Name, asked[0].Fid, "file", media, main.Category, rootRel, asked, asked, askItems)...)
	}
	return out
}

// siblingExistsRecord 把判为已存在的兄弟集汇成一条 exists 记录（纯函数，便于单测）
func siblingExistsRecord(main OrganizeResult, rec *model.OrganizeRecord, exists []sibOutcome) *model.OrganizeRecord {
	var files []orgRecordFile
	sameFile := 0
	holding := ""
	for i, o := range exists {
		files = append(files, o.files...)
		if o.decision == washSameFile {
			sameFile++
		}
		if i == 0 {
			holding = o.holding
		} else if holding != o.holding {
			holding = "" // 各集进了不同子目录：文案里只说到「已存在」这一级
		}
	}
	if len(files) == 0 {
		return nil
	}
	reason := washExistsMsg(washNotBetter)
	stage := ""
	if sameFile == 0 {
		stage = orgStageWash
	}
	switch {
	case sameFile == len(exists):
		reason = washExistsMsg(washSameFile)
	case sameFile > 0:
		reason = "库内已有同一份文件或更优版本"
	}
	dest := "已存在"
	if holding != "" {
		dest += "/" + holding
	}
	er := &model.OrganizeRecord{
		Source: files[0].Name, SourceFid: files[0].Fid, SourceKind: "file",
		Status: "exists", Stage: stage, Message: fmt.Sprintf("%s，%d 个视频已移到 %s", reason, len(exists), dest),
		TmdbID: main.TmdbID, Title: main.Title, Year: main.Year, MediaType: main.MediaType,
		Category: main.Category, TargetDir: main.TargetDir,
		Files: marshalRecordFiles(files), VideoCount: len(exists),
	}
	if rec != nil {
		er.PosterPath = rec.PosterPath
	}
	return er
}

func stdPath(p string) string {
	return p
}

// processSingleFile 处理待整理目录下的顶层单独视频文件
// processSingleFile 处理一个散视频。第二个返回值是本次留下的整理记录：
// 同前缀的兄弟文件会并进同一条记录（一部剧 24 集不该刷出 24 行）
func processSingleFile(ctx *orgCtx, f remoteFile) (OrganizeResult, *model.OrganizeRecord) {
	ctx.sink.recog = recogMeta{}
	ctx.enterLib("") // 库由分类决定，先切回主库
	ops, cfg, tc, replaceRules, libAbs, onLog := ctx.ops, ctx.cfg, ctx.tc, ctx.rules, ctx.libAbs, ctx.onLog
	result := OrganizeResult{FileName: f.Name}
	self := []orgRecordFile{{Fid: f.Fid, Name: f.Name, Kind: recordFileKind(f.Name), PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1}}
	appendSelf := func(files []remoteFile) {
		for _, a := range files {
			self = append(self, orgRecordFile{Fid: a.Fid, Name: a.Name, Kind: recordFileKind(a.Name), PickCode: a.PickCode, Size: a.Size, Sha1: a.Sha1})
		}
	}
	fail := func(status, stage, msg string) (OrganizeResult, *model.OrganizeRecord) {
		ctx.sink.noteFail(f.Name, f.Fid, "file", status, stage, msg, self)
		return result, nil
	}

	// 应用替换规则
	name := f.Name
	if len(replaceRules) > 0 {
		name = applyReplaceRules(name, replaceRules)
	}
	// SHA1 去重移到 TMDB 识别后（需要 media 信息来计算目标目录）
	onLog(fmt.Sprintf("▶ 开始识别: %s", shortLogName(f.Name)))
	parsed := parseFileName(name)
	parsed.Source = f.Name // AI 增强识别要看原文
	ctx.sink.recog.key = recogKey(parsed)
	oldBase := baseName(f.Name)
	// 人工确认：同前缀的其他集一起挂在这条待确认记录上，确认时一并入库
	holdFiles := func() []orgRecordFile {
		out := append([]orgRecordFile(nil), self...)
		for _, sib := range seriesSiblings(ctx, f) {
			out = append(out, orgRecordFile{Fid: sib.Fid, Name: sib.Name, Kind: recordFileKind(sib.Name),
				PickCode: sib.PickCode, Size: sib.Size, Sha1: sib.Sha1})
		}
		return out
	}
	var media *TmdbMedia
	if ctx.forced != nil {
		media = ctx.forced
		onLog(fmt.Sprintf("✦ 人工确认: %s → %s (%s)", shortLogName(f.Name), media.Title, media.Year))
	} else {
		if parsed.Title == "" && parsed.TmdbID == 0 {
			if ctx.holdable() || cfg.Unrecognized != "" {
				return ctx.holdForConfirm(f.Name, f.Fid, "file", nil, parsed, f.Name, holdFiles(),
					"文件名提取不出片名，请手动指定 TMDB 条目"), nil
			}
			// 无法识别，按原文件的剧集前缀归档（附件随行，避免字幕变孤儿）
			holdingDir := sourceHoldingDir(f.Name, "")
			holdingCid, err := moveToHoldingDir(ops, cfg.Redundant, holdingDir, []string{f.Fid})
			if err != nil {
				result.Status = "failed"
				result.Message = "移到冗余失败: " + err.Error()
				onLog(fmt.Sprintf("✗ %s - %s", f.Name, result.Message))
				return fail("failed", "move", result.Message)
			}
			appendSelf(moveSiblingAttachments(ops, cfg.Pending, oldBase, "", holdingCid, false, onLog))
			result.Status = "failed"
			result.Message = "无法提取标题，已移到 冗余/" + holdingDir
			onLog(fmt.Sprintf("✗ %s - 无法提取标题，已移到 冗余/%s", f.Name, holdingDir))
			return fail("unrecognized", "recognize", result.Message)
		}

		// TMDB 识别
		var err error
		media, err = tc.recognize(parsed)
		if err != nil {
			// 瞬时错误（网络/限流）：留在待整理目录，下轮重试（移冗余会误分流好内容）
			result.Status = "failed"
			result.Message = "TMDB 暂时不可达，留在待整理: " + err.Error()
			onLog(fmt.Sprintf("○ %s - TMDB 暂时不可达（%v），留在待整理目录下轮重试", f.Name, err))
			return fail("failed", "recognize", "TMDB 暂时不可达，留在待整理目录下轮重试: "+err.Error())
		}
		if media == nil {
			if ctx.holdable() || cfg.Unrecognized != "" {
				return ctx.holdForConfirm(f.Name, f.Fid, "file", nil, parsed, f.Name, holdFiles(),
					"TMDB 未找到匹配条目，请手动指定"), nil
			}
			holdingDir := sourceHoldingDir(f.Name, parsed.Title)
			holdingCid, moveErr := moveToHoldingDir(ops, cfg.Redundant, holdingDir, []string{f.Fid})
			if moveErr != nil {
				result.Status = "failed"
				result.Message = "移到冗余失败: " + moveErr.Error()
				onLog(fmt.Sprintf("✗ %s - %s", f.Name, result.Message))
				return fail("failed", "move", result.Message)
			}
			appendSelf(moveSiblingAttachments(ops, cfg.Pending, oldBase, "", holdingCid, false, onLog))
			result.Status = "failed"
			result.Message = "TMDB 未找到匹配，已移到 冗余/" + holdingDir
			onLog(fmt.Sprintf("✗ %s - TMDB 未找到匹配，已移到 冗余/%s", f.Name, holdingDir))
			return fail("unrecognized", "recognize", result.Message)
		}

		onLog(fmt.Sprintf("✦ 识别成功: %s → %s (%s)", shortLogName(f.Name), media.Title, media.Year))
		ctx.sink.recog.markAI(media)
		if reason := ctx.aiHold(media); reason != "" {
			return ctx.holdForConfirm(f.Name, f.Fid, "file", media, parsed, f.Name, holdFiles(), reason), nil
		}
		if reason := ctx.twinHold(media); reason != "" {
			return ctx.holdForConfirm(f.Name, f.Fid, "file", media, parsed, f.Name, holdFiles(), reason), nil
		}
		if ctx.holdable() {
			return ctx.holdForConfirm(f.Name, f.Fid, "file", media, parsed, f.Name, holdFiles(), ""), nil
		}
	}

	// 剧集散文件没有集号（单独转存的特别篇）：按 TMDB 第 0 季集名对号，与目录条目同一套（specialmatch.go）
	if media.MediaType == "tv" && parsed.Episode == 0 {
		matchSpecialsTmdb(tc, media, map[string]*ParsedName{f.Fid: parsed}, map[string]string{f.Fid: f.Name}, onLog)
	}

	result.TmdbID = media.TmdbID
	result.Title = media.Title
	result.Year = media.Year
	result.MediaType = media.MediaType
	mediaCopy := *media
	media = &mediaCopy
	media.SortingSource = f.Name
	category, lerr := ctx.classify(media)
	if lerr != nil {
        if errors.Is(lerr,errSortingUnmatched)&&cfg.Unrecognized!=""{if e:=ops.moveFiles(cfg.Unrecognized,[]string{f.Fid});e==nil{return fail("unrecognized","classify","未命中整理策略，已移到未识别目录")}else{lerr=fmt.Errorf("转入未识别目录失败: %w",e)}}
		onLog(fmt.Sprintf("✗ %s - %v", f.Name, lerr))
		result.Status, result.Message = "failed", lerr.Error()
		return fail("failed", "move", lerr.Error())
	}
	libAbs = ctx.libAbs
	parsed.Media = ctx.probeSessionFor(media).overlayFor(f, f.Name) // 文件名没写的画质信息（mediaprobe.go）
	newPath, targetDir, rootRel := singleFileTarget(media, category, parsed, f.Name)
	holdingDir := recognizedHoldingDir(media, parsed, f.Name)
	if holdingDir == "" {
		holdingDir = sourceHoldingDir(f.Name, parsed.Title)
	}

	// 直接查网盘去重（不依赖本地缓存表）
	if checkByCloudSHA1(ops, media, cfg, libAbs, f.Sha1, parsed, f.Name) {
		holdingCid, err := moveToHoldingDir(ops, cfg.Existing, holdingDir, []string{f.Fid})
		if err != nil {
			result.Status = "failed"
			result.Message = "移到已存在失败: " + err.Error()
			return fail("failed", "move", result.Message)
		}
		appendSelf(moveSiblingAttachments(ops, cfg.Pending, oldBase, "", holdingCid, false, onLog))
		result.Status = "exists"
		result.Message = fmt.Sprintf("已存在: %s (%s)，已移到 已存在/%s", media.Title, media.Year, holdingDir)
		onLog(fmt.Sprintf("○ %s → 已存在: %s (%s) → 已存在/%s", f.Name, media.Title, media.Year, holdingDir))
		ctx.sink.note(&model.OrganizeRecord{
			Source: f.Name, SourceFid: f.Fid, SourceKind: "file",
			Status: "exists", Message: result.Message,
			TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
			MediaType: media.MediaType, PosterPath: media.PosterPath,
			Category: category, TargetDir: targetDir,
			Files: marshalRecordFiles(self),
		})
		return result, nil
	}

	// 洗版判定（此前只有目录条目走，待整理目录里是散文件时整段被跳过）
	force := ctx.washChoice == washChoiceForce
	if force {
		onLog("⚡ 已确认强制洗版：不看洗版策略，库里同一部电影 / 同一集原有的版本进 115 回收站")
	}
	switch decision, why, oldName := tryWashReplace(ops, cfg, ctx.libName(), media, probeJudgeName(copyJudgeName(f.Name, f.Path), parsed.Media), f.Size, f.Sha1, targetDir, targetDir+"/"+pathBase(newPath), force, onLog); decision {
	case washFailed:
		result.Status, result.Message = "failed", "洗版旧版让位失败"
		return fail("failed", "move", result.Message)
	case washReplaced:
		// 旧版已让位，落入下方正常入库
	case washNotBetter, washSameFile:
		if decision == washNotBetter && !copyAudioCovered(why) && ctx.washAsk(f.Fid, f.Name) {
			// 手动提交的、判输了：原地不动，停下来问（同前缀的兄弟集各自作为条目再判）
			res := ctx.holdWash(f.Name, f.Fid, "file", media, category, rootRel, []remoteFile{f}, []remoteFile{f},
				[]washAskItem{{Fid: f.Fid, Name: f.Name, Old: oldName, Why: why}})
			return res[0], nil
		}
		holdingCid, err := moveToHoldingDir(ops, cfg.Existing, holdingDir, []string{f.Fid})
		if err != nil {
			result.Status, result.Message = "failed", "移到已存在失败: "+err.Error()
			return fail("failed", "move", result.Message)
		}
		appendSelf(moveSiblingAttachments(ops, cfg.Pending, oldBase, "", holdingCid, false, onLog))
		msg := washExistsMsgWhy(decision, why) + "，已移到 已存在/" + holdingDir
		result.Status, result.Message = "exists", msg
		onLog(fmt.Sprintf("○ %s - %s", f.Name, msg))
		stage := ""
		if decision == washNotBetter {
			stage = orgStageWash
		}
		ctx.sink.note(&model.OrganizeRecord{
			Source: f.Name, SourceFid: f.Fid, SourceKind: "file",
			Status: "exists", Stage: stage, Message: msg,
			TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
			MediaType: media.MediaType, PosterPath: media.PosterPath,
			Category: category, TargetDir: targetDir,
			Files: marshalRecordFiles(self),
		})
		return result, nil
	}

	// 改名后和库里已有的那份同名（不是同一个文件、洗版也没把它换掉）：停下来问（orgdup.go）。
	// 散文件的同一集几份（粤语 / 英语）是一个一个整理的，后一个就落在这里 —— 不拦的话 115 会把它悄悄改成 xxx(1).mkv
	variant := ""
	{
		prefix, prefixGot := "", false
		rowsOf := func(dir string) []model.SyncedFile {
			if !prefixGot {
				prefix, prefixGot = ctx.libName(), true
			}
			return libraryFilesOf(dir, prefix)
		}
		target := targetDir + "/" + pathBase(newPath)
		if libClash, libTarget := libraryClashes(map[string]string{f.Fid: target}, rowsOf, nil); len(libClash) > 0 {
			ep := ""
			if parsed.Episode > 0 && media.MediaType == "tv" {
				ep = fmt.Sprintf("S%02d%s", parsed.Season, parsed.episodeTag())
			}
			st := matchWashStrategy(media.MediaType, category)
			f.CopyHint = probeJudgeName(copyJudgeName(f.Name, f.Path), parsed.Media)
			for i := range libClash {
				libClash[i].CopyHint = copyLedgerNames(media, rowsOf(targetDir))[libClash[i].Fid]
			}
			dup := settleCollisions([]remoteFile{f}, func(rf remoteFile) (string, string) {
				if t, ok := libTarget[rf.Fid]; ok {
					return t, ""
				}
				return target, ep
			}, func(n string) int {
				if n == f.Name {
					n = probeJudgeName(n, parsed.Media)
				}
				return washRankIn(st, n)
			}, ctx.dupChoice, libClash...)
			if len(dup.held) > 0 {
				groupsJSON, _ := json.Marshal(dup.held)
				msg := dupHoldMessage(dup.held)
				onLog(fmt.Sprintf("⏸ %s - %s（整理记录 → 待确认）", f.Name, msg))
				heldRec := &model.OrganizeRecord{
					Source: f.Name, SourceFid: f.Fid, SourceKind: "file", SourceCid: cfg.Pending,
					Status: orgStatusAwaiting, Stage: "confirm", Message: msg,
					TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
					MediaType: media.MediaType, PosterPath: media.PosterPath,
					Category: category, TargetDir: rootRel,
					Files: marshalRecordFiles(self), VideoCount: 1, TotalSize: f.Size,
					HoldDup: true, DupGroups: string(groupsJSON),
				}
				ctx.sink.note(heldRec)
				go notifyDupHold(heldRec)
				result.Status, result.Message = orgStatusAwaiting, msg
				return result, nil
			}
			// 「只留新的」「都不要」：库里那份先让位
			if err := dropLibraryCopies(ops, cfg, media, dup.libDrop, libTarget, rowsOf, onLog); err != nil {
				result.Status, result.Message = "failed", "库内同名的那份移到冗余失败: "+err.Error()
				return fail("failed", "move", result.Message)
			}
			if len(dup.keep) == 0 {
				// 「只留库里的」「都不要」（或其实是同一份文件）：新的移冗余，字幕跟着走
				holdingCid, err := moveToHoldingDir(ops, cfg.Redundant, holdingDir, []string{f.Fid})
				if err != nil {
					result.Status, result.Message = "failed", "移到冗余失败: "+err.Error()
					return fail("failed", "move", result.Message)
				}
				appendSelf(moveSiblingAttachments(ops, cfg.Pending, oldBase, "", holdingCid, false, onLog))
				msg := "同集多份：没留这一份，已移到 冗余/" + holdingDir
				result.Status, result.Message = "exists", msg
				onLog(fmt.Sprintf("○ %s - %s", f.Name, msg))
				ctx.sink.note(&model.OrganizeRecord{
					Source: f.Name, SourceFid: f.Fid, SourceKind: "file",
					Status: "exists", Message: msg,
					TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
					MediaType: media.MediaType, PosterPath: media.PosterPath,
					Category: category, TargetDir: targetDir,
					Files: marshalRecordFiles(self),
				})
				return result, nil
			}
			if variant = dup.variants[f.Fid]; variant != "" {
				newPath = pathDir(newPath) + "/" + withVariant(pathBase(newPath), variant) // 都留：库里那份不动，这份加 #B
			}
		}
	}

	targetCid, err := ops.ensurePath(ctx.libCid(), targetDir)
	if err != nil {
		result.Status = "failed"
		result.Message = "创建目录失败: " + err.Error()
		onLog(fmt.Sprintf("✗ %s - 创建目录失败: %v", f.Name, err))
		return fail("failed", "move", "创建目标目录失败: "+err.Error())
	}

	if err := ops.moveFiles(targetCid, []string{f.Fid}); err != nil {
		result.Status = "failed"
		result.Message = "移动文件失败: " + err.Error()
		onLog(fmt.Sprintf("✗ %s - 移动失败: %v", f.Name, err))
		return fail("failed", "move", "移动文件到媒体库失败: "+err.Error())
	}
	// 视频本体重命名为标准名
	finalName := f.Name
	if stdName := pathBase(newPath); stdName != "" && stdName != f.Name {
		if err := ops.rename(f.Fid, stdName); err != nil {
			onLog(fmt.Sprintf("○ 重命名失败保持原名 %s: %v", f.Name, err))
		} else {
			onLog(fmt.Sprintf("✓ 重命名 %s → %s", f.Name, stdName))
			finalName = stdName
		}
	}

	onLog(fmt.Sprintf("▣ 目标目录就绪: %s", category+"/"+strings.Split(newPath, "/")[0]))
	// 成功入库：附件随行并按视频新名重命名字幕（播放器按视频名匹配外挂字幕）
	newBase := baseName(pathBase(newPath))
	attachments := moveSiblingAttachments(ops, cfg.Pending, oldBase, newBase, targetCid, true, onLog)

	// 一条龙落盘
	video := f
	video.Name = finalName
	strmCreated, _ := ctx.sink.commit(ops, media, rootRel, targetDir, []remoteFile{video}, attachments)
	onLog(fmt.Sprintf("✓ %s - 落盘完成：STRM %d 个、附属 %d 个 → %s", f.Name, strmCreated, len(attachments),
		filepath.Join(ctx.sink.localRoot, filepath.FromSlash(ctx.sink.libRel(targetDir)))))

	recFiles := []orgRecordFile{{Fid: f.Fid, Name: finalName, Orig: recordOrig(f.Name, finalName), Dir: f.Path,
		Kind: "video", PickCode: f.PickCode, Size: f.Size, Sha1: f.Sha1, Variant: variant}}
	for _, a := range attachments {
		recFiles = append(recFiles, orgRecordFile{Fid: a.Fid, Name: a.Name, Kind: recordFileKind(a.Name), PickCode: a.PickCode, Sha1: a.Sha1})
	}
	rec := &model.OrganizeRecord{
		Source: f.Name, SourceFid: f.Fid, SourceKind: "file",
		Status: "success", Message: "→ " + targetDir,
		TmdbID: media.TmdbID, Title: media.Title, Year: media.Year,
		MediaType: media.MediaType, PosterPath: media.PosterPath,
		Category: category, TargetDir: rootRel, TargetCid: targetCid,
		Files: marshalRecordFiles(recFiles), VideoCount: 1,
		TotalSize: f.Size, StrmCreated: strmCreated,
	}
	ctx.sink.note(rec)

	recordMedia(media, category, targetDir+"/"+pathBase(newPath))
	// 入库卡片：散文件这条线此前一张都不发，同样一次入库，用户收不收得到
	// 通知全看内容是目录还是单文件
	notifyMediaStoredFull(media, category, []remoteFile{video}, finalName, 1+len(attachments), f.Size)
	result.Category = category
	result.TargetDir = targetDir
	result.Status = "success"
	result.Message = fmt.Sprintf("→ %s (%s) [%s/%s] → %s", media.Title, media.Year, category, media.MediaType, targetDir)
	onLog(fmt.Sprintf("✓ %s → %s (%s) [%s/%s] → %s", f.Name, media.Title, media.Year, category, media.MediaType, targetDir))

	return result, rec
}

// singleFileTarget 散文件的新路径（标题目录/…/文件名）、库内目标目录与标题目录。
// 第 0 季带集号的（明写 S00Exx、或按集名认出来的特别篇）进特别篇目录：
// 模板对第 0 季不插季目录，不改的话会平铺在标题目录里，与目录条目的口径（placeEntryFiles）不一致
func singleFileTarget(media *TmdbMedia, category string, parsed *ParsedName, name string) (newPath, targetDir, rootRel string) {
	base := categoryDir(media.MediaType, category)
	newPath = buildNewNameWithTemplate(media, parsed, name)
	targetDir = libSubPath(base, pathDir(newPath))
	rootRel = libSubPath(base, strings.SplitN(newPath, "/", 2)[0])
	if media.MediaType == "tv" && isSpecialEpisode(parsed) {
		targetDir = specialsRel(media, base, rootRel, parsed, name)
	}
	return newPath, targetDir, rootRel
}

// pathDir 取路径中的目录部分（最后一个 / 之前）
func pathDir(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[:idx]
	}
	return ""
}

// pathBase 取路径中的文件名部分（最后一个 / 之后）
func pathBase(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

// isEpisodeOnly 判断标题是否只是集数/编号（如 "ep01"、"E05"、"01"）
func isEpisodeOnly(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	if t == "" {
		return true
	}
	// ep01, e01, 01, 1
	cleaned := strings.TrimPrefix(strings.TrimPrefix(t, "ep"), "e")
	return isAllDigits(cleaned) && len(cleaned) <= 4
}

// modelSettingValue 读配置值：YAML 优先，DB 回退（配置由前端 SaveSetting 写入 YAML，
// 旧的仅读 DB 写法会永远读到空——替换规则/重命名模板等在整理执行时全部失效）
func modelSettingValue(key string) string {
	return settingValueCompat(key)
}

// shortLogName 日志用短名：剥掉发布站广告前缀（【…】块/域名@），超长截断。
// 纯粹为了日志可读——原始名在网盘里保持不变
func shortLogName(s string) string {
	s = reAdBracket.ReplaceAllString(s, "")
	s = reAdDomainTail.ReplaceAllString(s, "")
	s = strings.Trim(s, " .@")
	if r := []rune(s); len(r) > 46 {
		s = string(r[:46]) + "…"
	}
	return s
}

// sanitizeReleaseFilename 清洗文件名中的发布站广告前缀
// "4k688.com@START-622.mp4" → "START-622.mp4"
// "www.xxx.com@MIDV-001.mp4" → "MIDV-001.mp4"
func sanitizeReleaseFilename(name string) string {
	// 保留扩展名，只清洗基名
	ext := pathExt(name)
	base := baseName(name)

	// ===== 1. 网站域名类前缀 =====
	// "4k688.com@XXX-001" / "www.xxx.com@XXX-001" / "xxx.com-XXX-001"
	// @ 分隔符：取 @ 之后
	if idx := strings.LastIndex(base, "@"); idx >= 0 && idx < len(base)/2 {
		base = base[idx+1:]
	}
	// www.xxx.com 前缀
	base = reAdWwwPrefix.ReplaceAllString(base, "")
	// 纯域名前缀（4k688.com、avxxx.net 等）
	base = reAdDomPrefix.ReplaceAllString(base, "")

	// ===== 2. 括号类广告 =====
	// 【高清xxx网】【广告】等全角括号
	base = reAdBracket.ReplaceAllString(base, "")
	// (www.xxx.com) [4k688.com] 等半角括号（只清开头/结尾的，不清中间的标签）
	base = reAdParenHead.ReplaceAllString(base, "")
	base = reAdSquareHead.ReplaceAllString(base, "")

	// ===== 3. 文字类广告前缀/后缀 =====
	// "高清剧集网"、"破解版"、"完整版"、"中文字幕" 等常见前缀
	adPrefixes := []string{
		"高清剧集网", "高清网站", "最新地址", "永久地址", "官方网址",
		"破解版", "完整版", "无修正版", "高清版", "无码版", "有码版",
		"中文字幕", "无码破解", "字幕版", "4K修复版",
	}
	for _, ad := range adPrefixes {
		if strings.HasPrefix(base, ad) {
			base = strings.TrimPrefix(base, ad)
			// 清除前缀后面的分隔符
			base = strings.TrimLeft(base, "-_. ")
		}
	}

	// ===== 4. URL 参数类后缀 =====
	// "XXX-001?from=4k688" / "XXX-001 - www.4k688.com"
	base = reAdUrlTail.ReplaceAllString(base, "")
	base = reAdQueryTail.ReplaceAllString(base, "")

	// ===== 5. 多余分隔符 =====
	base = strings.Trim(base, "-_. ")
	for strings.Contains(base, "  ") {
		base = strings.ReplaceAll(base, "  ", " ")
	}
	base = strings.Trim(base, "-_. ")

	return base + ext
}

// 广告清洗与日志短名共享预编译正则，避免逐文件重复编译。
var (
	reAdBracket    = regexp.MustCompile(`【[^】]*】`)
	reAdDomainTail = regexp.MustCompile(`(?i)[a-z0-9.-]+\.[a-z]{2,}@`)
	reAdWwwPrefix  = regexp.MustCompile(`(?i)^www\.[a-z0-9.-]+\.(com|net|org|cc|xyz|me|tv|info)[-_.@]?`)
	// 后面只认 - _ @ 或结尾：点号分隔的话「Kill.Me.2019…」开头两个词会被当成域名剥掉
	reAdDomPrefix  = regexp.MustCompile(`(?i)^[a-z0-9]{2,15}\.(com|net|org|cc|xyz|me|tv|info)(?:[-_@]|$)`)
	reAdParenHead  = regexp.MustCompile(`(?i)^\(\s*(www\.)?[a-z0-9.-]+\.(com|net|cc|xyz)\s*\)[-_. ]*`)
	reAdSquareHead = regexp.MustCompile(`(?i)^\[\s*(www\.)?[a-z0-9.-]+\.(com|net|cc|xyz)\s*\][-_. ]*`)
	reAdUrlTail    = regexp.MustCompile(`[-_ ]+(www\.)?[a-z0-9.-]+\.(com|net|cc|xyz|me|tv)$`)
	reAdQueryTail  = regexp.MustCompile(`\?[a-z=&0-9]+$`)
)

// adDomainRegex 广告域名（清洗后仍任意位置出现即视为广告载体，判定走 hasAdDomain）
var adDomainRegex = regexp.MustCompile(`(?i)(?:https?://|www\.)?[a-z0-9][a-z0-9-]{1,15}\.(?:com|net|org|cc|xyz|me|tv|info|vip|top|app|club|site|online|icu|fun|win)\b`)

// hasAdDomain 名字里有没有广告域名。点分的 scene 命名里单词本身就像「标签.顶级域」：
// 2026-10-21 现场「Cyberpunk.Edgerunners.S02E02.2022.Give.Me.Another.Day…」的 Give.Me
// 被认成域名，整集当广告移进冗余。所以不带 www. / http 的，前面紧挨着点、
// 或后面还接着点分段的不算（真广告域名两头是括号、@、空格、中文之类）
func hasAdDomain(s string) bool {
	for _, loc := range adDomainRegex.FindAllStringIndex(s, -1) {
		st, e := loc[0], loc[1]
		m := strings.ToLower(s[st:e])
		if !strings.HasPrefix(m, "www.") && !strings.HasPrefix(m, "http") {
			if st > 0 && s[st-1] == '.' {
				continue
			}
			if e+1 < len(s) && s[e] == '.' && isASCIIAlnum(s[e+1]) {
				continue
			}
		}
		return true
	}
	return false
}

func isASCIIAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// adKeywords 广告文件常见关键词
var adKeywords = []string{
	"18+", "游戏大全", "最新地址", "永久地址", "永久导航", "网址导航", "导航网",
	"发布页", "发布器", "天天更新", "每周更新", "免费观看", "在线观看", "手机看片",
	"福利网", "福利社", "破解版", "高清资源网", "资源网", "看片网", "影片网",
	"电影网", "安卓版", "app版", "app下载", "磁力搜索", "同城约",
}

// containsAdKeyword 广告词检测（大小写不敏感）
func containsAdKeyword(s string) bool {
	lower := strings.ToLower(s)
	for _, kw := range adKeywords {
		if strings.Contains(lower, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

// isAdOnlyVideo 判断视频文件是否为纯广告/引流载体：
// 清洗发布站广告（【…】块/域名）后连片名都没剩下（文件名整体是广告），
// 或清洗后仍残留域名/广告词。"【更多无水印蓝光原盘请访问 www.BBQDDQ.com】.MP4"
// 清洗后为空 → 广告；"骗不了人的男人.Softie...mkv" 清洗后保留完整片名 → 正片
//
// 站点水印前缀 ≠ 广告本体："4k688.com@START-635.mp4" 开头的 4k688.com 只是
// 发布站水印（sanitizeReleaseFilename 能剥掉）。剥掉水印后剩干净片名的算
// 正片；剥不掉（域名在中间）或剥完剩广告词的（"18+游戏大全(996gg.cc)-…"、
// "4k688.com@免费观看…"）才是真广告
func isAdOnlyVideo(name string) bool {
	raw := baseName(name) // 无扩展名的基名
	cleaned := strings.TrimSpace(stripReleaseAds(raw))
	if cleaned == "" {
		return true
	}
	// 水印前缀判定必须喂完整文件名：sanitizeReleaseFilename 依赖 pathExt 找到真
	// 扩展名，传无扩展名基名时 "xxx.com@片名" 的域名会被误当扩展名保留
	trimmed := strings.TrimSpace(baseName(sanitizeReleaseFilename(name)))
	if t := strings.Trim(trimmed, ".-_ "); t != "" && trimmed != raw &&
		!hasAdDomain(t) && !containsAdKeyword(t) {
		return false // 水印前缀剥掉后是干净片名 → 正片
	}
	return hasAdDomain(cleaned) || containsAdKeyword(cleaned)
}

// tmdbImageBase TMDB 图片地址（读取 TMDB 配置卡保存的数据库配置，默认官方）
func tmdbImageBase() string {
	var cfg model.TmdbConfig
	if model.DB != nil && model.DB.First(&cfg).Error == nil && cfg.ImageApiUrl != "" {
		return strings.TrimRight(cfg.ImageApiUrl, "/")
	}
	return "https://image.tmdb.org"
}

// humanSizeBytes 字节数转可读大小
func humanSizeBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20: // MB 段
		return fmt.Sprintf("%d MB", n/(1<<20))
	default:
		return fmt.Sprintf("%d KB", n/1024)
	}
}

// episodeRangeStr 集数区间格式化：S01E01-E12 / S01E01-E03,E05,E07-E09
func episodeRangeStr(videoFiles []remoteFile) string {
	type epRec struct{ season, ep int }
	var eps []epRec
	for _, vf := range videoFiles {
		p := parseVideoInDir(vf, nil, nil)
		s := p.Season
		if s == 0 {
			s = 1
		}
		for _, e := range p.episodeList() { // 双集文件两集都算有
			eps = append(eps, epRec{s, e})
		}
	}
	if len(eps) == 0 {
		return ""
	}
	// 按季分组
	bySeason := map[int][]int{}
	for _, e := range eps {
		bySeason[e.season] = append(bySeason[e.season], e.ep)
	}
	parts := []string{}
	for se := 1; se <= 99; se++ {
		list, ok := bySeason[se]
		if !ok {
			continue
		}
		sort.Ints(list)
		// 连续段合并
		var segs [][2]int
		start, prev := list[0], list[0]
		for _, e := range list[1:] {
			if e == prev { // 双集文件与单集文件重叠（E01-E02 + E02）
				continue
			}
			if e == prev+1 {
				prev = e
				continue
			}
			segs = append(segs, [2]int{start, prev})
			start, prev = e, e
		}
		segs = append(segs, [2]int{start, prev})
		segStrs := make([]string, 0, len(segs))
		for _, sg := range segs {
			if sg[0] == sg[1] {
				segStrs = append(segStrs, fmt.Sprintf("E%02d", sg[0]))
			} else {
				segStrs = append(segStrs, fmt.Sprintf("E%02d-E%02d", sg[0], sg[1]))
			}
		}
		parts = append(parts, fmt.Sprintf("S%02d%s", se, strings.Join(segStrs, ",")))
	}
	return strings.Join(parts, " ")
}

// episodeRangeWithMissing 集数区间 + 缺集描述。
// 缺集 = TMDB 该季已播出、这一批与库里都没有的集；取不到播出信息时只返回区间。
func episodeRangeWithMissing(videoFiles []remoteFile, media *TmdbMedia) (string, string) {
	rng := episodeRangeStr(videoFiles)
	if rng == "" || media == nil || media.MediaType != "tv" || media.TmdbID == 0 {
		return rng, ""
	}
	// 解析出各集（复用分组解析）
	type epRec struct{ season, ep int }
	var eps []epRec
	for _, vf := range videoFiles {
		p := parseVideoInDir(vf, nil, nil)
		s := p.Season
		if s == 0 {
			s = 1
		}
		if media.SeasonNum > 0 {
			s = media.SeasonNum
		}
		for _, e := range p.episodeList() {
			eps = append(eps, epRec{s, e})
		}
	}
	if len(eps) == 0 {
		return rng, ""
	}
	season := eps[0].season
	for _, e := range eps {
		if e.season != season {
			return rng, "" // 多季合集：缺集只能逐季算，混在一起比就全错了
		}
	}
	tc, err := loadTmdbClient()
	if err != nil {
		return rng, ""
	}
	aired, err := tc.SeasonAiredEpisodes(media.TmdbID, season, time.Now())
	if err != nil || len(aired) == 0 {
		return rng, ""
	}
	have := map[int]bool{}
	for _, e := range eps {
		have[e.ep] = true
	}
	// 库里早就有的集也算有：追更时一次只进一两集，只拿这一批比，
	// 通知就成了「S01E194（缺 E01-E193）」（2026-10-08 现场）
	for k := range subHaveOf(model.DB, scanLedgerTitlesCached(), media.TmdbID, "tv").Eps {
		if k.S == season {
			have[k.E] = true
		}
	}
	missing := missingAired(aired, have)
	if len(missing) == 0 {
		return rng, ""
	}
	// 缺集描述：合并连续段；段太多时只报数量
	var segs [][2]int
	start, prev := missing[0], missing[0]
	for _, m := range missing[1:] {
		if m == prev+1 {
			prev = m
			continue
		}
		segs = append(segs, [2]int{start, prev})
		start, prev = m, m
	}
	segs = append(segs, [2]int{start, prev})
	if len(segs) > 4 {
		return rng, fmt.Sprintf("%d 集", len(missing))
	}
	parts := make([]string, 0, len(segs))
	for _, sg := range segs {
		if sg[0] == sg[1] {
			parts = append(parts, fmt.Sprintf("E%02d", sg[0]))
		} else {
			parts = append(parts, fmt.Sprintf("E%02d-E%02d", sg[0], sg[1]))
		}
	}
	return rng, strings.Join(parts, ",")
}

// missingAired 已播的集里没有的，升序
func missingAired(aired []int, have map[int]bool) []int {
	var out []int
	for _, e := range aired {
		if !have[e] {
			out = append(out, e)
		}
	}
	sort.Ints(out)
	return out
}

// notifyMediaStoredFull 整理入库 → 入库卡片（TMDB 封面 + 画质/文件数/集数）。
// Emby 扫描完成后 webhook 那条会并进同一张卡片，不会各推一条
func notifyMediaStoredFull(media *TmdbMedia, category string, videoFiles []remoteFile, mainVideoName string, movedCount int, movedBytes int64) {
 if !orgStepEnabled("notify"){return}
	if media == nil {
		return
	}
	typeLabel := "电影"
	if media.MediaType == "tv" {
		typeLabel = "剧集"
	}
	entry := mediaNotifEntry{
		Title: media.Title, Year: media.Year, Kind: typeLabel, Source: "organize",
		Category: category, Quality: qualityLabel(mainVideoName), Rating: media.VoteAverage,
		// 主演行：TMDB 详情里的演员（按 TMDB 顺序，卡片只取前 3 位）；
		// 国家地区和题材在入队前从 TMDB 元数据补齐，不依赖后续 Emby 回声。
		Actors: append([]string(nil), media.Cast...),
		// 文件数与集数在冲刷时按同一部的所有条目合起来算（finalizeOrg）
		orgMedia: media, orgVideos: append([]remoteFile(nil), videoFiles...),
		orgCount: movedCount, orgBytes: movedBytes,
	}
	// 洗版替换的说明挂到这部片的卡片上，不再单独推一条
	entry.Notes = washNotesFor(entry.mergeKey())
	if media.TmdbID != 0 && media.PosterPath != "" {
		entry.PosterURL = tmdbImageBase() + "/t/p/w500" + media.PosterPath
		// VICETK: TG 入库卡片首图用 TMDB 第一张背景图（fanart，用户模板规格）
		if media.BackdropPath != "" {
			entry.BackdropURL = tmdbImageBase() + "/t/p/w780" + media.BackdropPath
		}
		if media.MediaType == "tv" {
			entry.Link = fmt.Sprintf("https://www.themoviedb.org/tv/%d", media.TmdbID)
		} else {
			entry.Link = fmt.Sprintf("https://www.themoviedb.org/movie/%d", media.TmdbID)
		}
	}
	QueueMediaNotif(entry)
}

// qualityLabel 从文件名里提出给人看的画质标签：分辨率 + 特效 + 来源。
// 一个都认不出来就返回空，卡片上宁可不显示这一行
func qualityLabel(name string) string {
	if name == "" {
		return ""
	}
	ri := ParseResourceInfo(name)
	parts := make([]string, 0, 3)
	for _, v := range []string{ri.Pix, ri.Effect, ri.Type} {
		if v != "" {
			parts = append(parts, strings.ToUpper(v))
		}
	}
	return strings.Join(parts, " ")
}
