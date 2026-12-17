package api

import (
	"encoding/json"
 "errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 整理策略按媒体库所选方案保存。旧 YAML 只在首次读取时迁移，之后不再参与执行。
type sortingRule struct {
	TargetCID     string   `json:"target_cid,omitempty"`
	TargetAccount uint     `json:"target_account,omitempty"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Dir           string   `json:"dir_name"`
	Enabled       bool     `json:"enabled"`
	MediaType     string   `json:"media_type"`
	MatchMode     string   `json:"match_mode"`
	Watching      string   `json:"watching_status"`
	Actors        []string `json:"actors"`
	Genres        []string `json:"genres"`
 GenreMatch string `json:"genre_match"`
 ExcludeGenres []string `json:"exclude_genres"`
	Countries     []string `json:"countries"`
	Languages     []string `json:"languages"`
	Studios       []string `json:"studios"`
	Keywords      []string `json:"keywords"`
	Ratings       []string `json:"ratings"`
	Extensions    []string `json:"file_extensions"`
	YearMin       int      `json:"year_min"`
	YearMax       int      `json:"year_max"`
	RuntimeMin    int      `json:"runtime_min"`
	RuntimeMax    int      `json:"runtime_max"`
	MinRating     float64  `json:"min_rating"`
	// 迁移保留旧规则全部匹配条件，防止打开页面改变原分类结果。
	Legacy       *model.CategoryRule `json:"legacy,omitempty"`
	ActorIDs     []string            `json:"actor_ids,omitempty"`
	ActorOptions []map[string]string `json:"actor_options,omitempty"`
}

func (h *Handler) CreateBoundSorting(c *gin.Context) {
	var req struct {
		Name  string `json:"name"`
		LibID uint   `json:"lib_id"`
	}
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"error": "参数无效"})
		return
	}
	name, err := checkSchemeName(req.Name, 0)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	tx := h.DB.Begin()
	var lib model.Library
	if tx.First(&lib, req.LibID).Error != nil {
		tx.Rollback()
		c.JSON(400, gin.H{"error": "请选择媒体库"})
		return
	}
	if lib.SchemeID != 0 {
		tx.Rollback()
		c.JSON(409, gin.H{"error": "此媒体库已有策略，请先移除原方案"})
		return
	}
	s := model.CategoryScheme{Name: name}
	if err = tx.Create(&s).Error; err == nil {
		err = tx.Model(&lib).Update("scheme_id", s.ID).Error
	}
	if err == nil {
		err = saveSortingPolicy(tx, s.ID, sortingPolicy{Rules: []sortingRule{}, Revision: 1})
	}
	if err != nil {
		tx.Rollback()
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	if err = tx.Commit().Error; err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	forgetSchemes()
	forgetLibraries()
	c.JSON(200, gin.H{"id": s.ID})
}
func (h *Handler) RemoveBoundSorting(c *gin.Context) {
	id, _ := strconv.ParseUint(c.Param("id"), 10, 32)
	if id == 0 {
		c.JSON(400, gin.H{"error": "方案无效"})
		return
	}
	tx := h.DB.Begin()
	err := tx.Model(&model.Library{}).Where("scheme_id = ?", id).Update("scheme_id", 0).Error
	if err == nil {
		err = tx.Where("scheme_id = ?", id).Delete(&model.CategoryRule{}).Error
	}
	if err == nil {
		err = tx.Delete(&model.CategoryScheme{}, id).Error
	}
	if err == nil {
		err = tx.Where("key = ?", sortingKey(uint(id))).Delete(&model.Setting{}).Error
	}
	if err != nil {
		tx.Rollback()
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	if err = tx.Commit().Error; err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	forgetLibraries()
	forgetSchemes()
	forgetClassifyRules()
	c.JSON(200, gin.H{"removed": true})
}

const globalSortingKey = "sorting-global-scheme"

func globalSortingScheme(db *gorm.DB) uint {
	if db == nil {
		return 0
	}
	var row model.Setting
	if db.Where("key = ?", globalSortingKey).First(&row).Error != nil {
		return 0
	}
	id, _ := strconv.ParseUint(row.Value, 10, 32)
	return uint(id)
}
func (h *Handler) ActivateGlobalSorting(c *gin.Context) {
	var req struct {
		ID uint `json:"id"`
	}
	if c.ShouldBindJSON(&req) != nil || req.ID == 0 {
		c.JSON(400, gin.H{"error": "请选择规则方案"})
		return
	}
	var scheme model.CategoryScheme
	if h.DB.First(&scheme, req.ID).Error != nil {
		c.JSON(404, gin.H{"error": "方案不存在"})
		return
	}
	row := model.Setting{Key: globalSortingKey, Value: strconv.FormatUint(uint64(req.ID), 10)}
	if err := h.DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&row).Error; err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"id": req.ID})
}
func (h *Handler) GetGlobalSorting(c *gin.Context) {
	c.JSON(200, gin.H{"id": globalSortingScheme(h.DB)})
}

// 全局直达目录规则优先于媒体库方案；未命中保留原转存流程。
func (c *orgCtx) globalSortingTarget(m *TmdbMedia) (string, bool, error) {
	// 方案按来源媒体库绑定；全局设置保留存档但不再参与路由。
	id := uint(0)
	for _, lib := range loadLibraries() {
		if lib.Account == c.cfg.Account && lib.Cid == c.cfg.Library {
			id = lib.SchemeID
			break
		}
	}
	if id == 0 {
        if c.cfg.LibID!=0{return "",true,errSortingUnmatched}
		return "", false, nil
	}
	p, ok, err := readSortingPolicy(model.DB, id)
	if err != nil {
		return "", true, err
	}
	if !ok {
        if c.cfg.LibID!=0{return "",true,errSortingUnmatched}
		return "", false, nil
	}
	for _, r := range p.Rules {
		if !matchSortingRule(r, m) {
			continue
		}
		if r.TargetCID == "" {
			return "", true, fmt.Errorf("规则「%s」尚未选择直接目标目录，请先编辑保存", r.Name)
		}
		if r.TargetAccount != c.cfg.Account {
			return "", true, fmt.Errorf("规则「%s」目标与转存来源不在同一账号，已停止搬移", r.Name)
		}
		if r.TargetCID == c.cfg.Pending {
			return "", true, fmt.Errorf("规则目标不能是转存来源目录")
		}
		// 如目标在已登记媒体库下，保留库根和库内分类路径以沿用同步/刮削链。
		var chosen *model.Library
		for _, lib := range loadLibraries() {
			root := strings.TrimSuffix(lib.Path, "/")
			if lib.Account == r.TargetAccount && root != "" && (r.Dir == root || strings.HasPrefix(r.Dir, root+"/")) {
				if chosen == nil || len(root) > len(strings.TrimSuffix(chosen.Path, "/")) {
					v := lib
					chosen = &v
				}
			}
		}
		if chosen != nil {
			c.enterLib(chosen.Cid)
			category := strings.TrimPrefix(strings.TrimPrefix(r.Dir, strings.TrimSuffix(chosen.Path, "/")), "/")
			if category == "" {
				category = categoryFlat
			}
			return boundCollectionCategory(category,m,chosen.ID), true, nil
		}
		if c.sink.curNames == nil {
			c.sink.curNames = map[string]string{}
		}
		c.sink.curNames[c.sinkCid(r.TargetCID)] = strings.Trim(r.Dir, "/")
		c.enterLib(r.TargetCID)
		c.sink.libID = 0
		c.sink.acct = r.TargetAccount
		return categoryFlat, true, nil
	}
	return "", true, errSortingUnmatched
}

var errSortingUnmatched = errors.New("未命中整理策略，请移入未识别目录")

type sortingPolicy struct {
	Rules    []sortingRule `json:"rules"`
	Revision int64         `json:"revision"`
}

var sortingMu sync.Mutex

func sortingKey(scheme uint) string { return fmt.Sprintf("sorting-policy-%d", scheme) }
func readSortingPolicy(db *gorm.DB, scheme uint) (sortingPolicy, bool, error) {
	p := sortingPolicy{Rules: []sortingRule{}}
	if db == nil {
		return p, false, nil
	}
	var row model.Setting
	err := db.Where("key = ?", sortingKey(scheme)).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	err = json.Unmarshal([]byte(row.Value), &p)
	return p, true, err
}
func saveSortingPolicy(db *gorm.DB, scheme uint, p sortingPolicy) error {
	b, e := json.Marshal(p)
	if e != nil {
		return e
	}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&model.Setting{Key: sortingKey(scheme), Value: string(b)}).Error
}
func migrateSortingPolicy(db *gorm.DB, scheme uint) (sortingPolicy, error) {
	p, ok, err := readSortingPolicy(db, scheme)
	if err != nil || ok {
		return p, err
	}
	var rows []model.CategoryRule
	if err = db.Where("scheme_id = ?", scheme).Order("media_type, priority, id").Find(&rows).Error; err != nil {
		return p, err
	}
	for i := range rows {
		r := rows[i]
		p.Rules = append(p.Rules, sortingRule{ID: fmt.Sprintf("legacy-%d", r.ID), Name: r.Name, Dir: r.Name, Enabled: true, MediaType: r.MediaType, MatchMode: "and", Legacy: &r})
	}
	p.Revision = 1
	return p, saveSortingPolicy(db, scheme, p)
}
func validateSortingRules(rules []sortingRule) error {
	ids := map[string]bool{}
	for i, r := range rules {
		if r.ID == "" || ids[r.ID] {
			return fmt.Errorf("第 %d 条规则 ID 为空或重复", i+1)
		}
		ids[r.ID] = true
		if strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Dir) == "" {
			return fmt.Errorf("第 %d 条需填写规则名称和目标目录", i+1)
		}
		if (r.TargetCID == "" && strings.HasPrefix(r.Dir, "/")) || strings.Contains(r.Dir, "\\") || strings.Contains(r.Dir, ":") {
			return fmt.Errorf("%s：目标目录必须为库内相对路径", r.Name)
		}
		for _, s := range strings.Split(r.Dir, "/") {
			if s == ".." || s == "." {
				return fmt.Errorf("%s：目标目录含非法路径", r.Name)
			}
		}
		if r.MediaType != "movie" && r.MediaType != "tv" && r.MediaType != "all" {
			return fmt.Errorf("%s：媒体类型无效", r.Name)
		}
		if r.MatchMode != "and" && r.MatchMode != "or" {
			return fmt.Errorf("%s：匹配逻辑无效", r.Name)
		}
		if r.Watching != "" && r.Watching != "all" && r.Watching != "watching" {
			return fmt.Errorf("%s：追剧状态无效", r.Name)
		}
		if r.MinRating < 0 || r.MinRating > 10 || r.YearMin < 0 || r.YearMax < 0 || r.RuntimeMin < 0 || r.RuntimeMax < 0 {
			return fmt.Errorf("%s：数值范围无效", r.Name)
		}
		if r.YearMax > 0 && r.YearMin > r.YearMax || r.RuntimeMax > 0 && r.RuntimeMin > r.RuntimeMax {
			return fmt.Errorf("%s：范围起点不能大于终点", r.Name)
		}
	}
	return nil
}
func (h *Handler) GetSortingPolicy(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 32)
	if e != nil || id == 0 {
		c.JSON(400, gin.H{"error": "策略方案无效"})
		return
	}
	var scheme model.CategoryScheme
	if h.DB.First(&scheme, uint(id)).Error != nil {
		c.JSON(404, gin.H{"error": "策略方案不存在"})
		return
	}
	sortingMu.Lock()
	p, e := migrateSortingPolicy(h.DB, uint(id))
	sortingMu.Unlock()
	if e != nil {
		c.JSON(500, gin.H{"error": e.Error()})
		return
	}
	c.JSON(200, p)
}
func (h *Handler) SaveSortingPolicy(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 32)
	if e != nil || id == 0 {
		c.JSON(400, gin.H{"error": "策略方案无效"})
		return
	}
	var scheme model.CategoryScheme
	if h.DB.First(&scheme, uint(id)).Error != nil {
		c.JSON(404, gin.H{"error": "策略方案不存在"})
		return
	}
	var p sortingPolicy
	if c.ShouldBindJSON(&p) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "规则格式无效"})
		return
	}
	var bound []model.Library
	h.DB.Where("scheme_id = ?", id).Find(&bound)
	if len(bound) > 0 {
		for _, r := range p.Rules {
			if r.TargetCID == "" {
				continue
			}
			valid := false
			for _, lib := range bound {
				root := strings.TrimSuffix(lib.Path, "/")
				if r.TargetAccount == lib.Account && root != "" && (r.Dir == root || strings.HasPrefix(r.Dir, root+"/")) {
					valid = true
				}
			}
			if !valid {
				c.JSON(400, gin.H{"error": "目标目录必须位于绑定媒体库内，账号不可变更"})
				return
			}
		}
	}
	if e = validateSortingRules(p.Rules); e != nil {
		c.JSON(400, gin.H{"error": e.Error()})
		return
	}
	sortingMu.Lock()
	defer sortingMu.Unlock()
	old, _, e := readSortingPolicy(h.DB, uint(id))
	if e != nil {
		c.JSON(500, gin.H{"error": e.Error()})
		return
	}
	if old.Revision != p.Revision {
		c.JSON(409, gin.H{"error": "策略已被其他窗口修改，请刷新后重试"})
		return
	}
	// 旧条件只允许原样保留，编辑窗口转换为新字段后清空 legacy。
	for i := range p.Rules {
		if p.Rules[i].Legacy != nil {
			found := false
			for _, r := range old.Rules {
				if r.ID == p.Rules[i].ID && r.Legacy != nil {
					p.Rules[i].Legacy = r.Legacy
					found = true
					break
				}
			}
			if !found {
				c.JSON(400, gin.H{"error": "不能新增旧格式条件"})
				return
			}
		}
	}
	p.Revision++
	if e = saveSortingPolicy(h.DB, uint(id), p); e != nil {
		c.JSON(500, gin.H{"error": e.Error()})
		return
	}
	c.JSON(200, p)
}

// SortingOptions 使用现有服务端 TMDB 配置，前端无需持有密钥。
func (h *Handler) SortingOptions(c *gin.Context) {
	tc, err := loadTmdbClient()
	if err != nil {
		c.JSON(502, gin.H{"error": err.Error()})
		return
	}
	kind := c.Query("kind")
	q := strings.TrimSpace(c.Query("q"))
	endpoint := ""
	params := map[string]string{}
	switch kind {
	case "actors":
		endpoint = "/search/person"
		params["query"] = q
	case "studios":
		endpoint = "/search/company"
		params["query"] = q
	case "keywords":
		endpoint = "/search/keyword"
		params["query"] = q
	case "countries":
		endpoint = "/configuration/countries"
	case "languages":
		endpoint = "/configuration/languages"
	case "movie_genres":
		endpoint = "/genre/movie/list"
	case "tv_genres":
		endpoint = "/genre/tv/list"
	default:
		c.JSON(400, gin.H{"error": "选项类型无效"})
		return
	}
	if (kind == "actors" || kind == "studios" || kind == "keywords") && q == "" {
		c.JSON(200, gin.H{"data": []any{}})
		return
	}
	b, err := tc.get(endpoint, params)
	if err != nil {
		c.JSON(502, gin.H{"error": "选项搜索失败，请稍后重试"})
		return
	}
	var rows []map[string]any
	if kind == "countries" || kind == "languages" {
		json.Unmarshal(b, &rows)
	} else {
		var raw struct {
			Results []map[string]any `json:"results"`
			Genres  []map[string]any `json:"genres"`
		}
		json.Unmarshal(b, &raw)
		rows = raw.Results
		if strings.HasSuffix(kind, "genres") {
			rows = raw.Genres
		}
	}
	out := []map[string]string{}
	for _, row := range rows {
		s := func(k string) string { v, _ := row[k].(string); return v }
		label := s("name")
		value := label
		if kind == "countries" {
			label = s("native_name")
			if label == "" {
				label = s("english_name")
			}
			value = s("iso_3166_1")
			switch value {
			case "HK":
				label = "中国香港"
			case "TW":
				label = "中国台湾"
			case "MO":
				label = "中国澳门"
			}
		}
		if kind == "languages" {
			label = s("name")
			if label == "" {
				label = s("english_name")
			}
			value = s("iso_639_1")
		}
		if strings.HasSuffix(kind, "genres") {
			value = fmt.Sprint(row["id"])
		}
		option := map[string]string{"label": label, "value": value}
		if kind == "actors" {
			option["value"] = fmt.Sprint(row["id"])
			if p := s("profile_path"); p != "" {
				option["image"] = "https://image.tmdb.org/t/p/w92" + p
			}
			known, _ := row["known_for"].([]any)
			names := []string{}
			for _, v := range known {
				if m, ok := v.(map[string]any); ok {
					n, _ := m["title"].(string)
					if n == "" {
						n, _ = m["name"].(string)
					}
					names = append(names, n)
				}
			}
			option["hint"] = strings.Join(names, "、")
		}
		out = append(out, option)
	}
	c.JSON(200, gin.H{"data": out})
}

func sortingAny(want, have []string) bool {
	for _, w := range want {
		for _, v := range have {
			if strings.EqualFold(strings.TrimSpace(w), strings.TrimSpace(v)) {
				return true
			}
		}
	}
	return false
}
func sortingText(want, have []string) bool {
	for _, w := range want {
		for _, v := range have {
			if w != "" && strings.Contains(strings.ToLower(v), strings.ToLower(w)) {
				return true
			}
		}
	}
	return false
}
func matchSortingRule(r sortingRule, m *TmdbMedia) bool {
	if !r.Enabled || r.MediaType != "all" && r.MediaType != m.MediaType {
		return false
	}
    if sortingAny(r.ExcludeGenres,intStrings(m.GenreIDs)){return false}
	if r.Legacy != nil {
		ok, _ := matchCategoryDir(r.Legacy, m)
		return ok
	}
	var checks []bool
	add := func(want, have []string, text bool) {
		if len(want) > 0 {
			if text {
				checks = append(checks, sortingText(want, have))
			} else {
				checks = append(checks, sortingAny(want, have))
			}
		}
	}
    if r.GenreMatch=="all"&&len(r.Genres)>0{all:=true;for _,genre:=range r.Genres{if !sortingAny([]string{genre},intStrings(m.GenreIDs)){all=false;break}};checks=append(checks,all)}else{add(r.Genres, intStrings(m.GenreIDs), false)}
	add(r.Countries, append(append([]string{}, m.OrigCountry...), m.ProdCountry...), false)
	add(r.Languages, nonEmpty(m.OrigLanguage), false)
	add(r.Actors, m.Cast, true)
	add(r.Keywords, append(catTitleHay(m), m.Keywords...), true)
	// 详情只在规则确实需要时读取，沿用 TMDB 会话缓存。
	if len(r.ActorIDs) > 0 || len(r.Studios) > 0 || len(r.Ratings) > 0 || r.RuntimeMin > 0 || r.RuntimeMax > 0 || r.Watching == "watching" {
		facts := sortingDetailsOf(m)
		add(r.ActorIDs, facts.ActorIDs, false)
		add(r.Studios, facts.Studios, true)
		add(r.Ratings, facts.Ratings, false)
		if r.RuntimeMin > 0 || r.RuntimeMax > 0 {
			checks = append(checks, facts.Runtime > 0 && (r.RuntimeMin == 0 || facts.Runtime >= r.RuntimeMin) && (r.RuntimeMax == 0 || facts.Runtime <= r.RuntimeMax))
		}
		if r.Watching == "watching" {
			checks = append(checks, m.MediaType == "tv" && (facts.Status == "Returning Series" || facts.Status == "In Production" || facts.Status == "Planned"))
		}
	}
	if len(r.Extensions) > 0 {
		have := strings.TrimPrefix(strings.ToLower(path.Ext(m.SortingSource)), ".")
		want := make([]string, len(r.Extensions))
		for i, e := range r.Extensions {
			want[i] = strings.TrimPrefix(strings.ToLower(e), ".")
		}
		add(want, []string{have}, false)
	}
	if r.YearMin > 0 || r.YearMax > 0 {
		y, _ := strconv.Atoi(m.Year)
		checks = append(checks, y > 0 && (r.YearMin == 0 || y >= r.YearMin) && (r.YearMax == 0 || y <= r.YearMax))
	}
	if r.MinRating > 0 {
		checks = append(checks, m.VoteAverage >= r.MinRating)
	}
	if len(checks) == 0 {
		return true
	}
	for _, ok := range checks {
		if r.MatchMode == "or" && ok {
			return true
		}
		if r.MatchMode != "or" && !ok {
			return false
		}
	}
	return r.MatchMode != "or"
}
func sortingLayoutRules(db *gorm.DB) []model.CategoryRule {
	if db == nil {
		return nil
	}
	var settings []model.Setting
	db.Where("key LIKE ?", "sorting-policy-%").Find(&settings)
	var out []model.CategoryRule
	for _, row := range settings {
		id, err := strconv.ParseUint(strings.TrimPrefix(row.Key, "sorting-policy-"), 10, 32)
		if err != nil {
			continue
		}
		var p sortingPolicy
		if json.Unmarshal([]byte(row.Value), &p) != nil {
			continue
		}
		for _, r := range p.Rules {
			types := []string{r.MediaType}
			if r.MediaType == "all" {
				types = []string{"movie", "tv"}
			}
			for _, mt := range types {
				out = append(out, model.CategoryRule{SchemeID: uint(id), MediaType: mt, Name: r.Dir})
			}
		}
		for _, mt := range []string{"movie", "tv"} {
			out = append(out, model.CategoryRule{SchemeID: uint(id), MediaType: mt, Name: libSubPath(mediaTypeCategory(mt), "未分类")})
		}
	}
	return out
}

func sortingPolicyActive(cfg *OrgConfig) bool {
	if cfg != nil && cfg.Flat {
		return false
	}
	scheme := primarySchemeID()
	if cfg != nil && cfg.SchemeID != 0 {
		scheme = cfg.SchemeID
	}
	_, ok, err := readSortingPolicy(model.DB, scheme)
	return ok && err == nil
}

func sortingTarget(scheme uint, m *TmdbMedia) (string, bool) {
	p, ok, e := readSortingPolicy(model.DB, scheme)
	if !ok || e != nil {
		return "", false
	}
	for _, r := range p.Rules {
		if matchSortingRule(r, m) {
			if r.Legacy != nil {
				_, series := matchCategoryDir(r.Legacy, m)
				copy := *r.Legacy
				copy.Name = r.Dir
				return catRuleDir(&copy, series), true
			}
			return libSubPath(r.Dir), true
		}
	}
	return libSubPath(mediaTypeCategory(m.MediaType), "未分类"), true
}

type sortingFacts struct {
	Studios, Ratings, ActorIDs []string
	Runtime                    int
	Status                     string
}

var sortingFactsMu sync.Mutex
var sortingFactsCache = map[string]struct {
	facts sortingFacts
	at    time.Time
}{}

func sortingDetailsOf(m *TmdbMedia) sortingFacts {
	key := fmt.Sprintf("%s/%d", m.MediaType, m.TmdbID)
	sortingFactsMu.Lock()
	v, ok := sortingFactsCache[key]
	sortingFactsMu.Unlock()
	if ok && time.Since(v.at) < 30*time.Minute {
		return v.facts
	}
	var facts sortingFacts
	if m.TmdbID <= 0 {
		return facts
	}
	tc, e := loadTmdbClient()
	if e != nil {
		return facts
	}
	b, e := tc.get("/"+key, map[string]string{"append_to_response": "release_dates,content_ratings,credits"})
	if e != nil {
		return facts
	}
	var raw struct {
		Credits struct {
			Cast []struct {
				ID int `json:"id"`
			} `json:"cast"`
		} `json:"credits"`
		Runtime   int    `json:"runtime"`
		Episode   []int  `json:"episode_run_time"`
		Status    string `json:"status"`
		Companies []struct {
			Name string `json:"name"`
		} `json:"production_companies"`
		Ratings struct {
			Results []struct {
				Rating string `json:"rating"`
			}
		} `json:"content_ratings"`
		Dates struct {
			Results []struct {
				Dates []struct {
					Rating string `json:"certification"`
				} `json:"release_dates"`
			}
		} `json:"release_dates"`
	}
	if json.Unmarshal(b, &raw) != nil {
		return facts
	}
	facts.Runtime = raw.Runtime
	if facts.Runtime == 0 && len(raw.Episode) > 0 {
		facts.Runtime = raw.Episode[0]
	}
	facts.Status = raw.Status
	for _, actor := range raw.Credits.Cast {
		facts.ActorIDs = append(facts.ActorIDs, strconv.Itoa(actor.ID))
	}
	for _, c := range raw.Companies {
		facts.Studios = append(facts.Studios, c.Name)
	}
	for _, r := range raw.Ratings.Results {
		facts.Ratings = append(facts.Ratings, r.Rating)
	}
	for _, r := range raw.Dates.Results {
		for _, d := range r.Dates {
			facts.Ratings = append(facts.Ratings, d.Rating)
		}
	}
	sortingFactsMu.Lock()
	sortingFactsCache[key] = struct {
		facts sortingFacts
		at    time.Time
	}{facts, time.Now()}
	sortingFactsMu.Unlock()
	return facts
}
