package api

// VICETK：豆瓣（frodo API）+ IMDb 演员角色中文数据源（2026-11-27）
//
// ETK actor_utils.py / handler/douban.py 移植：
//   - frodo.douban.com/api/v2 的 HMAC-SHA1 签名（apikey + _ts + _sig）
//   - imdb → 豆瓣 subject_id（/movie/imdb/{id}）→ celebrities（/movie/{id}/celebrities）
//   - select_best_role 优先级：豆瓣中文角色名 > 已有中文 > 英文原文
//
// IMDb 来源说明：IMDb 官方 API 收费；frodo 的 /movie/imdb/{tt...} 本身就是
// 按 IMDb 编号反查豆瓣条目——所以「豆瓣 + IMDb」两个来源实际共用这条
// frodo 链路（IMDb 编号是入参），对用户呈现两个开关、一个实现。
//
// 结果缓存（VicetkDoubanCast，imdb_id 主键）：豆瓣接口有速率限制
// （code 1080）且冷却 1.5s，刮削一部查一次、命中缓存不再请求。

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

	"golang.org/x/net/html"
	"gorm.io/gorm/clause"
)

// ---- frodo 常量（ETK handler/douban.py 同款）----

const vicetkDoubanBase = "https://frodo.douban.com/api/v2"

const (
	vicetkDoubanKey    = "0dad551ec0f84ed02907ff5c42e8ec70"
	vicetkDoubanSecret = "bf7dddc7c9cfe6f7"
)

var vicetkDoubanUA = []string{
	"api-client/1 com.douban.frodo/7.22.0.beta9(231) Android/23 product/Mate 40 vendor/HUAWEI model/Mate 40 brand/Huawei  rom/android  network/wifi  platform/AndroidPad",
	"api-client/1 com.douban.frodo/7.18.0(230) Android/22 product/MI 9 vendor/Xiaomi model/MI 9 brand/Android  rom/miui6  network/wifi  platform/mobile nd/1",
}

// 豆瓣速率限制：全局互斥 + 1.5s 冷却（ETK _apply_cooldown 同款）
var (
	vicetkDoubanMu      sync.Mutex
	vicetkDoubanLastReq time.Time
    vicetkDoubanBlockedUntil time.Time
)

// vicetkDoubanSig frodo 签名：base64(HMAC-SHA1(secret, "GET&{path}&{ts}"))
func vicetkDoubanSig(path, ts string) string {
	raw := strings.Join([]string{"GET", url.PathEscape(path), ts}, "&")
	m := hmac.New(sha1.New, []byte(vicetkDoubanSecret))
	m.Write([]byte(raw))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// frodo 的参数名区分大小写，apiKey 会被视为未提供应用凭据。
func vicetkDoubanQuery(path string, extra url.Values, now time.Time) url.Values {
	q := url.Values{}
	for k, vs := range extra {
		q[k] = append([]string(nil), vs...)
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	q.Set("apikey", vicetkDoubanKey)
	q.Set("_ts", ts)
	q.Set("os_rom", "android")
	q.Set("_sig", vicetkDoubanSig("/api/v2"+path, ts))
	return q
}

// vicetkDoubanGet 一次 frodo GET（带签名、冷却和移动客户端标识）
func vicetkDoubanGet(path string, extra url.Values, out any) error {
	// 冷却：与上次请求间隔 < 1.5s 就等
	vicetkDoubanMu.Lock()
	if d := 1500*time.Millisecond - time.Since(vicetkDoubanLastReq); d > 0 {
		time.Sleep(d)
	}
	vicetkDoubanLastReq = time.Now()
	vicetkDoubanMu.Unlock()

	q := vicetkDoubanQuery(path, extra, time.Now())

	ua := vicetkDoubanUA[1] // 使用线上实测可查询影视条目的移动客户端标识
	client := &http.Client{Timeout: 15 * time.Second}
	if pu := getProxyURL(); pu != "" {
		if p, err := parseProxyURL(pu); err == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
	logTrace("  ➜ [豆瓣演员] GET %s", path)
	req, err := http.NewRequest(http.MethodGet, vicetkDoubanBase+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("豆瓣请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		// code 1080 = 速率限制（ETK 同款提示）
		return fmt.Errorf("豆瓣 HTTP %d: %.120s", resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}

// ---- 数据结构（frodo celebrities 响应，ETK _get_celebrities 同款字段）----

type vicetkDoubanCelebrity struct {
	Name      string `json:"name"`
	LatinName string `json:"latin_name"`
	Character string `json:"character"` // 常带「饰 」前缀（网页排版残留），vicetkCleanDoubanRole 剥掉
	ID        string `json:"id"`
	Job       string `json:"vicetk_job,omitempty"`
	Avatar    struct {
		Large  string `json:"large"`
		Normal string `json:"normal"`
	} `json:"avatar"`
}

// vicetkCleanDoubanRole 剥豆瓣 character 的「饰 / 配音 」前缀（网页排版用，NFO 里不要）
func vicetkCleanDoubanRole(s string) string {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "演员", "导演", "编剧", "配音", "声演", "actor", "actress", "cast", "director", "writer", "unknown", "n/a", "-":
		return ""
	}
	for _, p := range []string{"饰演", "饰", "配音", "声演"} {
		if strings.HasPrefix(s, p) {
			return strings.TrimSpace(strings.TrimPrefix(s, p))
		}
	}
	return s
}

// vicetkDoubanLookupIMDb 片名+年份 → 豆瓣 subject_id。
// frodo 搜索入口可能返回 need_login，subjects 失败时回退 movie。
// 两者均返回 {items:[{target:{id,title,year}}]}，结果仍须严格核对作品。
// title/year 从刮削流程传入（TMDB 详情里都有）。
func vicetkDoubanLookupByTitle(title, year, mtype string) (subjectID string, ok bool) {
	if title == "" {
		return "", false
	}
	var d struct {
		Items []struct {
			Target struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				URI   string `json:"uri"`
				Year  string `json:"year"`
			} `json:"target"`
		} `json:"items"`
	}
	path := "/search/subjects" // 两个 API 入口均可能限制匿名搜索，最终回退公开网页。
	q := url.Values{}
	q.Set("q", title)
	q.Set("count", "3")
	if err := vicetkDoubanGet(path, q, &d); err != nil {
		if fallbackErr := vicetkDoubanGet("/search/movie", q, &d); fallbackErr != nil {
			logTrace("  ➜ [豆瓣演员] 搜「%s」API 失败: %v；备用入口: %v", title, err, fallbackErr)
			return vicetkDoubanWebLookup(title, year, mtype)
		}
	}
	if len(d.Items) == 0 {
		log.Printf("  ➜ [豆瓣演员] 搜「%s」没有结果", title)
	}
	for _, it := range d.Items {
		if it.Target.ID != "" && personNameKey(it.Target.Title) == personNameKey(title) {
			if mtype == "tv" && !strings.Contains(it.Target.URI, "/tv/") {
				continue
			}
			if mtype == "movie" && strings.Contains(it.Target.URI, "/tv/") {
				continue
			}
			if year != "" && it.Target.Year != "" && it.Target.Year != year {
				continue // 严格匹配年份，避免将续作或重拍版资料混入。
			}
			return it.Target.ID, true
		}
	}
	return vicetkDoubanWebLookup(title, year, mtype)
}

// API 搜索受限时读取公开搜索；必须同时确认名称、年份、类型及唯一条目。
func vicetkDoubanWebLookup(title, year, kind string) (string, bool) {
    if doubanSearchBlocked(){return "",false}
	if year == "" {
		return "", false
	}
	vicetkDoubanMu.Lock()
	if d := 3*time.Second - time.Since(vicetkDoubanLastReq); d > 0 {
		time.Sleep(d)
	}
	vicetkDoubanLastReq = time.Now()
	vicetkDoubanMu.Unlock()
	client := &http.Client{Timeout: 15 * time.Second}
	if pu := getProxyURL(); pu != "" {
		if p, err := parseProxyURL(pu); err == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "https://www.douban.com/search?"+url.Values{"cat": {"1002"}, "q": {title}}.Encode(), nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("  ➜ [豆瓣演员] 公开搜索「%s」失败", title)
		return "", false
	}
	defer resp.Body.Close()
    if resp.StatusCode==http.StatusForbidden||resp.StatusCode==http.StatusTooManyRequests{
        vicetkDoubanMu.Lock();vicetkDoubanBlockedUntil=time.Now().Add(15*time.Minute);vicetkDoubanMu.Unlock()
        log.Printf("[豆瓣演员] 公开搜索访问受限（HTTP %d），暂停搜索15分钟；继续使用TMDB与已开启的AI翻译",resp.StatusCode)
        return "",false
    }
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if readErr != nil || resp.StatusCode != http.StatusOK {
		log.Printf("  ➜ [豆瓣演员] 公开搜索《%s》(%s/%s) HTTP %d，读取失败=%v", title, year, kind, resp.StatusCode, readErr != nil)
		return "", false
	}
	id, ok := vicetkDoubanParseSearch(strings.NewReader(string(body)), title, year, kind)
	log.Printf("  ➜ [豆瓣演员] 公开搜索《%s》(%s/%s)：%d 字节，匹配=%v", title, year, kind, len(body), ok)
	return id, ok
}

func vicetkDoubanParseSearch(reader io.Reader, title, year, kind string) (string, bool) {
	doc, err := html.Parse(reader)
	if err != nil || year == "" {
		return "", false
	}
	attr := func(n *html.Node, key string) string {
		for _, a := range n.Attr {
			if a.Key == key {
				return a.Val
			}
		}
		return ""
	}
	hasClass := func(n *html.Node, class string) bool {
		for _, c := range strings.Fields(attr(n, "class")) {
			if c == class {
				return true
			}
		}
		return false
	}
	var text func(*html.Node) string
	text = func(n *html.Node) string {
		if n.Type == html.TextNode {
			return n.Data
		}
		var b strings.Builder
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			b.WriteString(text(c))
		}
		return b.String()
	}
	ids := map[string]bool{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && hasClass(n, "result") {
			var name, heading, cast, id string
			var scan func(*html.Node)
			scan = func(c *html.Node) {
				if c.Data == "h3" {
					heading = text(c)
					for a := c.FirstChild; a != nil; a = a.NextSibling {
						if a.Type != html.ElementNode || a.Data != "a" {
							continue
						}
						name = strings.TrimSpace(text(a))
						u, e := url.Parse(attr(a, "href"))
						if e != nil {
							continue
						}
						if u.Hostname() == "www.douban.com" && u.Path == "/link2/" {
							u, e = url.Parse(u.Query().Get("url"))
							if e != nil {
								continue
							}
						}
						if u.Scheme != "https" || u.Hostname() != "movie.douban.com" {
							continue
						}
						parts := strings.Split(strings.Trim(u.Path, "/"), "/")
						if len(parts) == 2 && parts[0] == "subject" {
							if num, e := strconv.Atoi(parts[1]); e == nil && num > 0 {
								id = parts[1]
							}
						}
					}
				}
				if hasClass(c, "subject-cast") {
					cast = text(c)
				}
				for a := c.FirstChild; a != nil; a = a.NextSibling {
					scan(a)
				}
			}
			scan(n)
			parts := strings.Split(strings.TrimSpace(cast), "/")
			typeOK := (kind == "tv" && strings.Contains(heading, "[电视剧]")) || (kind == "movie" && strings.Contains(heading, "[电影]"))
			logTrace("[豆瓣演员] 公开匹配 name=%q year=%q type=%v id=%q", name, strings.TrimSpace(parts[len(parts)-1]), typeOK, id)
			if id != "" && typeOK && personNameKey(name) == personNameKey(title) && strings.TrimSpace(parts[len(parts)-1]) == year {
				ids[id] = true
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if len(ids) == 1 {
		for id := range ids {
			return id, true
		}
	}
	return "", false
}

// vicetkDoubanCelebrities 豆瓣 subject 的演员表（movie/tv 两类）
func vicetkDoubanCelebrities(subjectID, mtype string) []vicetkDoubanCelebrity {
	if subjectID == "" {
		return nil
	}
	var d struct {
		// frodo 实测返回 directors + actors（ETK 用的 celebrities 字段是老版本）；
		// 演员用 actors，导演也顺带带回（NFO director 中文名可后续用）
		Actors    []vicetkDoubanCelebrity `json:"actors"`
		Directors []vicetkDoubanCelebrity `json:"directors"`
	}
	path := fmt.Sprintf("/movie/%s/celebrities", subjectID)
	if mtype == "tv" {
		path = fmt.Sprintf("/tv/%s/celebrities", subjectID)
	}
	if err := vicetkDoubanGet(path, url.Values{}, &d); err != nil {
        if strings.Contains(err.Error(),"HTTP 404") {
            // 部分条目没有celebrities子接口；仅回退相同类型与同一ID详情，禁止跨类型碰运气。
            detailPath:=strings.TrimSuffix(path,"/celebrities")
            if e:=vicetkDoubanGet(detailPath,url.Values{},&d);e==nil&&len(d.Actors)+len(d.Directors)>0{
                log.Printf("[豆瓣演员] 条目%s演职员接口不可用，已从同条目详情取得资料",subjectID)
            }else{log.Printf("[豆瓣演员] 条目%s演职员资料暂不可用（404）；保留TMDB资料，缺失中文按AI开关补全",subjectID);return nil}
        } else {
            log.Printf("  ➜ [豆瓣演员] 拉取演职员失败（%s）: %v", subjectID, err)
            return nil
        }
	}
	for i := range d.Actors {
		d.Actors[i].Job = "Actor"
	}
	for i := range d.Directors {
		d.Directors[i].Job = "Director"
	}
	return append(d.Actors, d.Directors...)
}

// ---- 缓存（VicetkDoubanCast）----

// vicetkDoubanCastFor 一部片的豆瓣演员表（带缓存；IMDb 编号做缓存键）。
// 返回 演员名(中文)→角色名(中文) 映射。enabled=false（两个源都关）零请求。
// 查找链：IMDb/片名 → /search/movie → subject_id → celebrities（ actors 数组）。
func vicetkDoubanCastFor(imdbID, title, year, mtype string, enabled bool) map[string]string {
	if !enabled || (imdbID == "" && title == "") || model.DB == nil {
		return nil
	}
	if imdbID != "" && !strings.HasPrefix(imdbID, "tt") {
		imdbID = "" // 缓存键要求 tt 开头；TMDB 偶尔回空串
	}
	// 无 IMDb 编号没法做稳定缓存键——title+year 拼（撞键概率可忽略）
	cacheKey := imdbID
	if cacheKey == "" {
		cacheKey = "t:" + title + "|" + year
	}
	// 缓存命中（一部只查一次豆瓣；失败也记，避免每轮刮削都撞速率限制）
	var row model.VicetkDoubanCast
	if err := model.DB.Where("im_db_id = ?", cacheKey).First(&row).Error; err == nil {
		if row.CastJSON != "" {
			return vicetkParseCastJSON(row.CastJSON)
		}
		if time.Since(row.FetchedAt) < 7*24*time.Hour {
			return nil // 失败退避 7 天（ETK 同款保守值）
		}
	}

	subjectID, ok := vicetkDoubanLookupByTitle(title, year, mtype)
	if !ok {
		vicetkSaveDoubanCast(cacheKey, "")
		return nil
	}
	cels := vicetkDoubanCelebrities(subjectID, mtype)
	if len(cels) == 0 {
		vicetkSaveDoubanCast(cacheKey, "")
		return nil
	}
	// 拼 JSON 缓存（演员中文原名 → 角色中文名，剥「饰 」前缀）
	roleMap := map[string]string{}
	for _, c := range cels {
		if c.Name != "" && c.Character != "" {
			if role := vicetkCleanDoubanRole(c.Character); role != "" {
				roleMap[c.Name] = role
			}
		}
	}
	if len(roleMap) == 0 {
		vicetkSaveDoubanCast(cacheKey, "")
		return nil
	}
	b, _ := json.Marshal(roleMap)
	vicetkSaveDoubanCast(cacheKey, string(b))
	return roleMap
}

func vicetkParseCastJSON(s string) map[string]string {
	m := map[string]string{}
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

func vicetkSaveDoubanCast(imdbID, castJSON string) {
	if model.DB == nil {
		return
	}
	row := model.VicetkDoubanCast{IMDbID: imdbID, CastJSON: castJSON, FetchedAt: time.Now()}
	model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "im_db_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"cast_json", "fetched_at"}),
	}).Create(&row)
}

// ---- 合并逻辑（ETK select_best_role 移植）----

// vicetkMergeDoubanCast 把豆瓣中文名合进 NFO 演员表：
//   - 演员名：TMDB 中文名 / 原名命中豆瓣 → 用豆瓣中文名（保证和豆瓣页一致）
//   - 角色名：优先级 = 豆瓣中文角色 > 已有中文角色（AI 翻译过）> 英文原文
func vicetkMergeDoubanCast(actors []nfoActor, doubanRoles map[string]string) {
	if len(actors) == 0 || len(doubanRoles) == 0 {
		return
	}
	// 豆瓣按演员中文名做键；NFO 里 Name 可能是 TMDB 中文名或英文原名。
	// 匹配策略：精确命中中文名，或去空格后命中。
	lookup := map[string]string{}
	for k, v := range doubanRoles {
		lookup[strings.ReplaceAll(k, " ", "")] = v
		lookup[k] = v
	}
	changed := 0
	for i := range actors {
		name := strings.TrimSpace(actors[i].Name)
		role, ok := lookup[name]
		if !ok {
			role, ok = lookup[strings.ReplaceAll(name, " ", "")]
		}
		if !ok {
			continue
		}
		// select_best_role：豆瓣中文角色名优先，但不覆盖已有的非空中文（AI 已翻过且豆瓣为空时）
		cur := strings.TrimSpace(actors[i].Role)
		if role != "" && (cur == "" || !hasHan(cur)) {
			actors[i].Role = role
			changed++
		}
	}
	if changed > 0 {
		log.Printf("  ➜ [豆瓣演员] 已回填 %d / %d 条演员的豆瓣中文角色名", changed, len(actors))
	}
}

// vicetkScrapeMergeDouban 刮削主流程的挂钩：读开关（scrape.douban_cast / imdb_cast），
// 任一开就查豆瓣并合并。豆瓣未开/未命中时零请求零改动。
func vicetkScrapeMergeDouban(actors *[]nfoActor, imdbID, title, year, mtype string) {
	if actors == nil || len(*actors) == 0 {
		return
	}
	cfg := loadScrapeCfg()
	if !cfg.DoubanCast && !cfg.ImdbCast {
		return
	}
	if title == "" && imdbID == "" {
		return
	}
	cels := vicetkDoubanPeopleFor(title, year, mtype)
	for i := range *actors {
		a := &(*actors)[i]
		if c, ok := vicetkMatchDouban(cels, a.Name); ok {
			if doubanActorNameUsable(c) {
				a.Name = c.Name
			}
			if role := vicetkCleanDoubanRole(c.Character); hasHan(role) {
				a.Role = role
			}
			if a.Thumb == "" {
				a.Thumb = doubanAvatar(c)
			}
		}
	}
}

func doubanAvatar(c vicetkDoubanCelebrity) string {
	if c.Avatar.Large != "" {
		return c.Avatar.Large
	}
	return c.Avatar.Normal
}

// doubanActorNameUsable 角色只是职称时保留 TMDB 姓名，留给中文化阶段处理。
func doubanActorNameUsable(c vicetkDoubanCelebrity) bool {
	return hasHan(c.Name) && hasHan(vicetkCleanDoubanRole(c.Character))
}

// mergeCastSources 先保留 TMDB 名额，再按豆瓣顺序补缺；最终按豆瓣相对顺序排列，
// 不在豆瓣中的 TMDB 人物保持原顺序附后。0 表示不限数量。
func mergeCastSources(cast []tmdbCastMember, cels []vicetkDoubanCelebrity, limit int) ([]tmdbCastMember, []vicetkDoubanCelebrity) {
	base := make([]tmdbCastMember, 0, len(cast))
	ids, names := map[int]bool{}, map[string]bool{}
	for _, c := range cast {
		key := personNameKey(c.Name)
		if key == "" || (c.ID > 0 && ids[c.ID]) || (c.ID == 0 && names[key]) {
			continue
		}
		ids[c.ID], names[key] = true, true
		c.Character = vicetkCleanDoubanRole(c.Character)
		base = append(base, c)
		if limit > 0 && len(base) >= limit {
			break
		}
	}
	used := make([]bool, len(base))
	var out []tmdbCastMember
	var extras []vicetkDoubanCelebrity
	for _, d := range cels {
		if d.Job == "Director" || strings.EqualFold(strings.TrimSpace(d.Character), "导演") || strings.EqualFold(strings.TrimSpace(d.Character), "director") {
			continue
		}
		matched := false
		for i, c := range base {
			m, ok := vicetkMatchDouban(cels, c.Name)
			if ok && personNameKey(m.Name) == personNameKey(d.Name) && m.ID == d.ID {
				matched = true
				if !used[i] {
					out = append(out, c)
					used[i] = true
				}
			}
		}
		if matched || d.Job == "Legacy" || strings.TrimSpace(d.Name) == "" || names[personNameKey(d.Name)] {
			continue
		}
		// 歧义姓名不能作为另一个人补入。
		if _, ok := vicetkMatchDouban(cels, d.Name); !ok {
			continue
		}
		if limit > 0 && len(base)+len(extras) >= limit {
			continue
		}
		names[personNameKey(d.Name)] = true
		extras = append(extras, d)
		out = append(out, tmdbCastMember{Name: d.Name, Character: vicetkCleanDoubanRole(d.Character)})
	}
	for i, c := range base {
		if !used[i] {
			out = append(out, c)
		}
	}
	return out, cels
}

// 豆瓣在 nfoActorsOf 内的 AI 翻译之前合并，避免已知中文角色仍请求 AI。
func nfoActorsWithDouban(cast []tmdbCastMember, title, year, kind string) []nfoActor {
	cels := vicetkDoubanPeopleFor(title, year, kind)
	limit := defaultPersonFillCfg().MaxCast
	if v := settingValueCompat(personFillSetting); v != "" {
		cfg := defaultPersonFillCfg()
		if json.Unmarshal([]byte(v), &cfg) == nil {
			limit = normalizePersonFillCfg(cfg).MaxCast
		}
	}
	cast, cels = mergeCastSources(cast, cels, limit)
	for i := range cast {
		if c, ok := vicetkMatchDouban(cels, cast[i].Name); ok {
			if doubanActorNameUsable(c) {
				cast[i].Name = c.Name
			}
			if role := vicetkCleanDoubanRole(c.Character); hasHan(role) {
				cast[i].Character = role
			}
		}
	}
	actors := nfoActorsOf(cast)
	for i := range actors {
		original := cast[i].Name
		if c, ok := vicetkMatchDouban(cels, original, actors[i].Name); ok {
			if doubanActorNameUsable(c) {
				actors[i].Name = c.Name
			}
			if role := vicetkCleanDoubanRole(c.Character); hasHan(role) {
				actors[i].Role = role
			}
			if actors[i].Thumb == "" {
				actors[i].Thumb = doubanAvatar(c)
			}
		}
	}
	return actors
}

func nfoCrewNamesWithDouban(crew []tmdbCrewMember, keep func(tmdbCrewMember) bool, title, year, kind string) []string {
	cels := vicetkDoubanPeopleFor(title, year, kind)
	// 逐人保留原有缓存选择，再用同一作品的唯一匹配覆盖中文名。
	seen := map[int]bool{}
	var out []string
	for _, c := range crew {
		if c.Name == "" || !keep(c) || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		names := nfoCrewNames([]tmdbCrewMember{c}, keep)
		if len(names) == 0 {
			continue
		}
		name := names[0]
		if d, ok := vicetkMatchDouban(cels, c.Name, name); ok && hasHan(d.Name) {
			name = d.Name
		}
		out = append(out, name)
	}
	return out
}

// 保留完整人物资料，v2键避免旧的角色字典/失败缓存掩盖头像数据。
func doubanSearchBlocked()bool{vicetkDoubanMu.Lock();defer vicetkDoubanMu.Unlock();return time.Now().Before(vicetkDoubanBlockedUntil)}

func vicetkDoubanPeopleFor(title, year, kind string) []vicetkDoubanCelebrity {
    if doubanSearchBlocked(){return nil}
	cfg := loadScrapeCfg()
	if (!cfg.DoubanCast && !cfg.ImdbCast) || model.DB == nil || title == "" {
		return nil
	}
	key := "v2:" + kind + ":" + title + "|" + year
	var row model.VicetkDoubanCast
	if model.DB.Where("im_db_id = ?", key).First(&row).Error == nil && time.Since(row.FetchedAt) < 7*24*time.Hour {
		var c []vicetkDoubanCelebrity
		if json.Unmarshal([]byte(row.CastJSON), &c) == nil {
			// 老缓存没有演员/导演来源，仍可补已有人物，但不用于新增演员。
			for i := range c {
				if c[i].Job == "" {
					c[i].Job = "Legacy"
				}
			}
			return c
		}
	}
	id, ok := vicetkDoubanLookupByTitle(title, year, kind)
	if !ok {
		return nil // 请求失败不能形成七天的无结果缓存；本轮缓存由 runner 负责。
	}
	c := vicetkDoubanCelebrities(id, kind)
	if len(c) == 0 {
		return nil
	}
	b, _ := json.Marshal(c)
	vicetkSaveDoubanCast(key, string(b))
	return c
}

// 季作品只补整剧已列出、且原剧豆瓣没有的人物；不同季同名保留歧义，交给唯一匹配拒绝。
func doubanSeasonAdditions(base, season []vicetkDoubanCelebrity, listed []embyPersonRef) []vicetkDoubanCelebrity {
	var out []vicetkDoubanCelebrity
	for _, c := range season {
		wanted := false
		for _, p := range listed {
			if personNameKey(p.Name) == personNameKey(c.Name) || (c.LatinName != "" && personNameKey(p.Name) == personNameKey(c.LatinName)) {
				wanted = true
				break
			}
		}
		if !wanted {
			continue
		}
		exists := false
		for _, b := range base {
			if personNameKey(b.Name) == personNameKey(c.Name) || (c.LatinName != "" && personNameKey(b.LatinName) == personNameKey(c.LatinName)) {
				exists = true
				break
			}
		}
		if !exists {
			out = append(out, c)
		}
	}
	return out
}

// 仅匹配已确认作品中的唯一姓名/外文名，不全站盲猜同名人物。
func vicetkMatchDouban(cels []vicetkDoubanCelebrity, names ...string) (vicetkDoubanCelebrity, bool) {
	var found vicetkDoubanCelebrity
	n := 0
	for _, c := range cels {
		matched := false
		for _, name := range names {
			k := personNameKey(name)
			if k != "" && (k == personNameKey(c.Name) || k == personNameKey(c.LatinName)) {
				matched = true
			}
		}
		if matched {
			found = c
			n++
		}
	}
	return found, n == 1
}

func fetchDoubanAvatar(raw string) ([]byte, error) {
	return cachedPersonImage("douban-person", raw, func() ([]byte, error) {
		return downloadDoubanAvatar(raw)
	})
}

func downloadDoubanAvatar(raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".doubanio.com") {
		return nil, fmt.Errorf("无效豆瓣头像地址")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	if pu := getProxyURL(); pu != "" {
		if p, e := parseProxyURL(pu); e == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
	req, _ := http.NewRequest(http.MethodGet, raw, nil)
	req.Header.Set("Referer", "https://movie.douban.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("豆瓣头像下载失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("豆瓣头像 HTTP %d", resp.StatusCode)
	}
	return readImageBody(resp.Body, 10<<20)
}
