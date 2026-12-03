package api

// VICETK: 自动建库（从网盘目录结构一键导入媒体库 + 本地目录镜像）
//
// 场景：网盘上已经有按「电影/动作-惊险」「动漫连番/日韩动漫」这种两级分类组织好的
// 目录树（历史积累或手工整理）。上游建库要逐个库手填名称/115目录/本地目录/转存/
// 分类方案五个字段，多库用户操作成本高。
//
// 本定制提供 POST /media-libs/auto-import：
//	{ "cid": "<网盘目录cid>", "account": 0, "preview": false }
//
// 行为：
//  1. 列出该目录下的第一层子目录 → 每个自动建一个媒体库（名字 = 目录名，115 目录 = 该子目录，
//     本地目录 = mediaRoot() 下的同名目录，转存留空走全局统一待整理 vicetk.shared_pending）；
//  2. 列出每个库的第二层子目录 → 自动生成「每库一套」分类方案（方案名 = 库名），
//     规则 Name = 二级目录名（库内相对路径）；没有二级子目录的库（如「动漫电影」）
//     不建方案、片目平铺；
//  3. 本地目录镜像：mediaRoot()/库名/二级分类/ 逐级 MkdirAll，与网盘结构一致；
//  4. 片目层的启发式识别（不当作分类往下钻）：目录名带 {tmdb=NNN} / (2010) 年份标记，
//     或目录里直接放着视频文件。
//
// 与定制①的衔接：建库时转存目录留空（全局 vicetk.shared_pending 接管投递），
// vicetk.type_lib_map 按库名自动注册（片目按识别落库）。

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"115-station/internal/model"

	"github.com/gin-gonic/gin"
)

// vicetkHandler 拿一个可写配置的 Handler。Settings 写入统一走它。
// api 包里没有全局 cfg，从 notifyConfigSource（SetupRoutes 时注入的同一个 Config）借。
var vicetkHandler = func() *Handler {
	if notifyConfigSource == nil || model.DB == nil {
		return nil
	}
	return &Handler{DB: model.DB, Config: notifyConfigSource}
}

// vicetkTmdbDirRe 片目目录的启发式识别：{tmdb=123} / (2010) / [tmdb-123]
var vicetkTmdbDirRe = regexp.MustCompile(`\{tmdb[-=]\s*\d+\}|\(\s*(19|20)\d{2}\s*\)|\[\s*tmdb[-=]\s*\d+\s*\]`)

// vicetkIsTitleDir 这个目录是不是「片目目录」（不再往下当分类）：
// 命中 tmdb/年份标记，或目录里直接躺着视频文件。
func vicetkIsTitleDir(name string, children []dirEntry) bool {
	if vicetkTmdbDirRe.MatchString(name) {
		return true
	}
	for _, c := range children {
		if !c.IsDir && vicetkIsVideoFile(c.Name) {
			return true
		}
	}
	return false
}

// vicetkIsVideoFile 视频扩展名判断（启发式用，够用即可）
func vicetkIsVideoFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".wmv", ".flv", ".mov", ".m2ts", ".ts", ".rmvb", ".strm", ".iso":
		return true
	}
	return false
}

// vicetkDirChildren 列一个 115 目录的直接子项（复用 listPendingTopLevel 的字段抽取）
func vicetkDirChildren(h *Handler, acct uint, cid string) ([]dirEntry, error) {
	ops, err := h.opsFor(acct)
	if err != nil {
		return nil, err
	}
	return listPendingTopLevel(ops, cid)
}

// vicetkLibPlan 自动建库的预览与执行共用：扫出的结构
type vicetkLibPlan struct {
	Name      string   `json:"name"`        // 库名（= 一级目录名）
	Cid       string   `json:"cid"`         // 115 cid
	PanPath   string   `json:"pan_path"`    // 网盘完整路径（/ESrtm/电影）——存进 Library.Path，卡片映射行直接显示
	Cats      []string `json:"cats"`        // 二级分类目录名（空 = 不分类）
	TitleDirs int      `json:"title_dirs"`  // 识别出的片目目录数（信息展示用）
}

// vicetkScanLibPlan 扫描选定网盘目录，产出建库计划：
// 第一层 = 库；第二层 = 分类（片目层不往下钻）。
// rootPath：选定目录的网盘路径（/ESrtm），拼进 plan.PanPath 存库 Path（卡片映射行显示用）
func vicetkScanLibPlan(h *Handler, acct uint, rootCid, rootPath string) ([]vicetkLibPlan, error) {
	roots, err := vicetkDirChildren(h, acct, rootCid)
	if err != nil {
		return nil, fmt.Errorf("列网盘目录失败: %w", err)
	}
	rootPath = strings.TrimRight(strings.TrimSpace(rootPath), "/")
	var plans []vicetkLibPlan
	for _, r := range roots {
		if !r.IsDir {
			continue // 顶层散文件不建库
		}
		plan := vicetkLibPlan{Name: r.Name, Cid: r.Cid, PanPath: path.Join(rootPath, r.Name)}
		children, err := vicetkDirChildren(h, acct, r.Cid)
		if err != nil {
			log.Printf("[VICETK自动建库] ○ 列「%s」的子目录失败，按无分类库导入: %v", r.Name, err)
			plans = append(plans, plan)
			continue
		}
		for _, c := range children {
			if !c.IsDir {
				continue
			}
			grand, gerr := vicetkDirChildren(h, acct, c.Cid)
			if gerr == nil && vicetkIsTitleDir(c.Name, grand) {
				plan.TitleDirs++ // 二级本身就是片目（库不分类，片目平铺在库根）
				continue
			}
			plan.Cats = append(plan.Cats, c.Name) // 正常二级分类
		}
		sort.Strings(plan.Cats)
		plans = append(plans, plan)
	}
	return plans, nil
}

// vicetkEnsureLocalMirror 本地目录镜像：mediaRoot()/库名/分类/… 逐级创建（只建骨架不写文件）
func vicetkEnsureLocalMirror(plan vicetkLibPlan) error {
	base := filepath.Join(mediaRoot(), plan.Name)
	if err := os.MkdirAll(base, 0o777); err != nil {
		return err
	}
	for _, cat := range plan.Cats {
		if err := os.MkdirAll(filepath.Join(base, cat), 0o777); err != nil {
			return err
		}
	}
	return nil
}

// vicetkEnsureLibScheme 给一个库建「按目录名分流」的分类方案并挂到库上。
// 方案名 = 库名；规则 Name = 二级目录名（库内相对路径），movie/tv 两个类型各写一份。
// 条件用 custom_regex 匹配「片目目录名以分类名开头」（历史结构里分类目录与片目
// 无强关联时匹配不到，落到兜底；真正可靠的分流是库本身 + vicetk.type_lib_map）。
func vicetkEnsureLibScheme(lib *model.Library, cats []string) error {
	if len(cats) == 0 {
		return nil // 不分类
	}
	// 方案名已存在（重跑 auto-import / 上轮半途而废的残留）：复用那份，别撞 UNIQUE
	scheme := model.CategoryScheme{Name: lib.Name}
	if err := model.DB.Where("name = ?", lib.Name).FirstOrCreate(&scheme).Error; err != nil {
		return err
	}
	// 挂到库上的那份要独享规则：复用残留时清掉旧规则重写（重跑场景规则可能已过时）
	if scheme.ID > 0 {
		model.DB.Where("scheme_id = ?", scheme.ID).Delete(&model.CategoryRule{})
	}
	for i, cat := range cats {
		base := model.CategoryRule{
			Name:        libSubPath(cat),
			SchemeID:    scheme.ID,
			CustomRegex: "^" + regexp.QuoteMeta(cat),
			Priority:    i + 1,
		}
		mv := base
		mv.MediaType = "movie"
		model.DB.Create(&mv)
		tv := base
		tv.MediaType = "tv"
		model.DB.Create(&tv)
	}
	lib.SchemeID = scheme.ID
	return nil
}

// VicetkAutoImportMediaLibs POST /media-libs/auto-import
// preview=true 只返回计划不执行。
func (h *Handler) VicetkAutoImportMediaLibs(c *gin.Context) {
	var req struct {
		Cid     string `json:"cid"`     // 115 cid（网盘模式）
		Account uint   `json:"account"` // 115 账号（网盘模式）
		Preview bool   `json:"preview"`
		// LocalRoot VICETK: 本地目录模式（vicetklocal.go）——传容器内本地绝对路径（如 /media）
		// 时扫本地文件树建 local 库；与 cid 二选一，同传时以 cid 为准
		LocalRoot string `json:"local_root"`
		// Kind VICETK: 本地模式建的库类型（local）；网盘模式固定 strm
		MaxDepth int `json:"max_depth"` // 分类目录往下钻的层数上限（默认 3：库/分类/子分类）
		// RootPath VICETK: 选定目录的网盘显示路径（/ESrtm）——存进每个库的 Path，
		// 卡片映射行显示 [☁]/ESrtm/电影 → [💾]/media/电影（不用 cid 兜底显示）
		RootPath string `json:"root_path"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && err.Error() != "EOF" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误：" + err.Error()})
		return
	}
	if req.MaxDepth < 2 {
		req.MaxDepth = 3
	}
	var plans []vicetkLibPlan
	isLocal := strings.TrimSpace(req.Cid) == "" && strings.TrimSpace(req.LocalRoot) != ""
	if isLocal {
		root := filepath.Join(mediaRoot(), strings.TrimPrefix(strings.TrimSpace(req.LocalRoot), mediaRoot()))
		var err error
		plans, err = vicetkScanPlanLocal(root, req.MaxDepth)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	} else {
		if strings.TrimSpace(req.Cid) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请选择网盘目录或填本地目录"})
			return
		}
		var err error
		plans, err = vicetkScanLibPlan(h, req.Account, req.Cid, req.RootPath)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
	}
	if len(plans) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "这个目录下没有子目录可建库"})
		return
	}
	if req.Preview {
		c.JSON(http.StatusOK, gin.H{"plans": plans})
		return
	}

	// 执行：批量建库（转存留空走全局 vicetk.shared_pending）+ 分类方案 + 本地镜像
	libs := loadLibraries()
	created, skipped := 0, 0
	var problems []string
	for _, p := range plans {
		cid, kind := p.Cid, ""
		if isLocal {
			cid, kind = vicetkLocalLibCid(p.Name), vicetkLibKindLocal // local 库占位 cid（vicetklocal.go）
		}
		if existing := vicetkLibByCid(libs, cid); existing != nil {
			skipped++
			problems = append(problems, fmt.Sprintf("「%s」已存在（目录相同），跳过", p.Name))
			continue
		}
		l := model.Library{
			Name: p.Name, Account: req.Account, Cid: cid, Kind: kind,
			Path: p.PanPath, // VICETK: 存网盘完整路径，卡片映射行显示用
			Local: "", Scrape: libScrapeAuto, // VICETK: 留空 = 跟随网盘目录名（libDirName 解析）
			Sort: len(libs) + 1,
			// 转存留空：全局统一待整理目录（vicetk.shared_pending）接管投递
		}
		if err := vicetkEnsureLibScheme(&l, p.Cats); err != nil {
			problems = append(problems, fmt.Sprintf("「%s」建分类方案失败: %v", p.Name, err))
			continue
		}
		if !isLocal { // local 库目录本来就在磁盘上，不镜像
			if err := vicetkEnsureLocalMirror(p); err != nil {
				problems = append(problems, fmt.Sprintf("「%s」本地目录创建失败: %v", p.Name, err))
				continue
			}
		}
		libs = append(libs, l)
		created++
	}
	if err := h.saveMediaLibs(libs); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// VICETK: local 库建完顺手扫一遍入台账（海报墙/刮削立即可用，vicetklocal.go）
	if isLocal {
		for _, l := range libs {
			if l.Kind == vicetkLibKindLocal {
				if a, o, err := vicetkScanLocalLib(l); err == nil {
					log.Printf("[VICETK本地库] ✓ 「%s」入台账：新增 %d、失效 %d", l.Name, a, o)
				}
			}
		}
	}
	vicetkRefreshTypeLibMap(libs)

	log.Printf("[VICETK自动建库] ✓ 从网盘导入 %d 个库（跳过 %d 已存在），分类方案与本地目录已同步创建", created, skipped)
	c.JSON(http.StatusOK, gin.H{
		"created": created, "skipped": skipped, "problems": problems,
		"libs": h.mediaLibsNow(),
	})
}

// vicetkRefreshTypeLibMap 按库名重建媒体类型映射（简单口径：名称含 电视/剧/TV/连番/番 → tv，
// 其余 → movie）。用户之后可在设置里手改。
func vicetkRefreshTypeLibMap(libs []model.Library) {
	m := map[string]string{}
	for _, l := range libs {
		n := l.Name
		isTV := strings.Contains(n, "电视") || strings.Contains(n, "剧") ||
			strings.Contains(strings.ToUpper(n), "TV") || strings.Contains(n, "连番") || strings.Contains(n, "番")
		if isTV {
			m["tv"] = n
		} else if _, ok := m["movie"]; !ok {
			m["movie"] = n
		}
	}
	if len(m) == 0 {
		return
	}
	b, _ := json.Marshal(m)
	if h2 := vicetkHandler(); h2 != nil {
		_ = h2.Config.SaveSetting(vicetkTypeLibMapSetting, string(b))
	}
}

// vicetkLibByCid 按 115 cid 找已有库
func vicetkLibByCid(libs []model.Library, cid string) *model.Library {
	for i := range libs {
		if libs[i].Cid == cid {
			return &libs[i]
		}
	}
	return nil
}
