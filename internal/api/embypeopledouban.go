package api

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"115-station/internal/model"
)

// ==================== 豆瓣演职员补源（可选，默认关闭） ====================
//
// 当 TMDB 缺中文人名或角色名时，优先从豆瓣拉取该片演职员表兜底，减少 AI 翻译消耗且译名更地道。
// 防护策略：
//   - 默认关闭（personFillCfg.DoubanCast）；
//   - 全局请求节流（≥ 1.2s/次）+ 403/429 自动熔断 15 分钟，熔断期间直接跳过并回退 TMDB/AI；
//   - 结果落 SQLite（model.DoubanCastCache）：成功缓存 30 天，未命中/失败按 6h → 24h → 7d 退避；
//   - 主片名未命中时，用 TMDB 原名/别称再试一次，命中后回存到主片名缓存键复用。

type doubanCelebrity struct {
	Name      string `json:"name"`       // 中文名
	LatinName string `json:"latin_name"` // 英文/外文原名
	Role      string `json:"role"`       // 清洗后的中文角色名（不含「饰 」前缀）
	Job       string `json:"job"`        // Actor / Director / Writer
}

const (
	doubanFrodoBase   = "https://frodo.douban.com/api/v2"
	doubanFrodoAPIKey = "0dad551ec0f84ed02907ff5c42e8ec70"
	doubanFrodoSecret = "bf7dddc7c9cfe6f7"
	doubanMinInterval = 1200 * time.Millisecond
	doubanBlockWindow = 15 * time.Minute
	doubanCacheTTL    = 30 * 24 * time.Hour
)

var (
	doubanMu           sync.Mutex
	doubanLastReq      time.Time
	doubanBlockedUntil time.Time
	doubanHTTP         = &http.Client{Timeout: 15 * time.Second}
	doubanRoleCleanRe  = regexp.MustCompile(`^(?:饰|饰演|配音|声演)\s*[:：]?\s*`)
	doubanWebSubjRe    = regexp.MustCompile(`subject/(\d+)/`)
)

// errDoubanBlocked 豆瓣触发 403/429 熔断
var errDoubanBlocked = errors.New("豆瓣访问受限，已暂停 15 分钟")

// doubanFetchHook 测试注入（默认走实际网络请求）
var doubanFetchHook = fetchDoubanCastRemote

func doubanIsBlocked() bool {
	doubanMu.Lock()
	defer doubanMu.Unlock()
	return time.Now().Before(doubanBlockedUntil)
}

func doubanTripBlock(status int) {
	doubanMu.Lock()
	wasBlocked := time.Now().Before(doubanBlockedUntil)
	doubanBlockedUntil = time.Now().Add(doubanBlockWindow)
	doubanMu.Unlock()
	if !wasBlocked {
		log.Printf("[豆瓣补源] 触发访问受限（HTTP %d），暂停 15 分钟；期间自动回退 TMDB 与 AI 翻译", status)
	}
}

func doubanPace() {
	doubanMu.Lock()
	if d := doubanMinInterval - time.Since(doubanLastReq); d > 0 {
		time.Sleep(d)
	}
	doubanLastReq = time.Now()
	doubanMu.Unlock()
}

func doubanFrodoSig(apiPath, ts string) string {
	mac := hmac.New(sha1.New, []byte(doubanFrodoSecret))
	mac.Write([]byte("GET&" + url.QueryEscape(apiPath) + "&" + ts))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func doubanFrodoGet(apiPath string, params url.Values, out any) (int, error) {
	if doubanIsBlocked() {
		return 0, errDoubanBlocked
	}
	doubanPace()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if params == nil {
		params = url.Values{}
	}
	params.Set("apikey", doubanFrodoAPIKey)
	params.Set("_sig", doubanFrodoSig("/api/v2"+apiPath, ts))
	params.Set("_ts", ts)
	params.Set("os_rom", "android")

	req, err := http.NewRequest(http.MethodGet, doubanFrodoBase+apiPath+"?"+params.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "api-client/1 com.douban.frodo/7.22.0.beta9(231) Android/23")
	resp, err := doubanHTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		doubanTripBlock(resp.StatusCode)
		return resp.StatusCode, errDoubanBlocked
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

// cleanDoubanRole 清洗豆瓣角色字段（去掉「饰 / 饰演」前缀、多余空白，繁转简）
func cleanDoubanRole(raw string) string {
	s := strings.TrimSpace(toSimplified(raw))
	s = doubanRoleCleanRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	// 豆瓣有时写成 "演员 饰 角色名"
	if i := strings.Index(s, " 饰 "); i >= 0 {
		s = strings.TrimSpace(s[i+len(" 饰 "):])
	}
	return s
}

func fetchDoubanSubjectID(title, year, kind string) (string, error) {
	q := url.Values{"q": {title}, "type": {kind}, "count": {"10"}}
	var resp struct {
		Subjects struct {
			Items []struct {
				TargetType string `json:"target_type"`
				Target     struct {
					ID    string `json:"id"`
					Title string `json:"title"`
					Year  string `json:"year"`
				} `json:"target"`
			} `json:"items"`
		} `json:"subjects"`
	}
	if _, err := doubanFrodoGet("/search/weixin", q, &resp); err == nil {
		wantKey := personNameKey(title)
		for _, it := range resp.Subjects.Items {
			if it.Target.ID == "" {
				continue
			}
			if kind != "" && it.TargetType != "" && it.TargetType != kind {
				continue
			}
			if year != "" && it.Target.Year != "" && it.Target.Year != year {
				continue
			}
			if personNameKey(it.Target.Title) == wantKey || strings.Contains(personNameKey(it.Target.Title), wantKey) {
				return it.Target.ID, nil
			}
		}
		// 若有精确年份匹配，取第一条同类型结果
		if year != "" {
			for _, it := range resp.Subjects.Items {
				if it.Target.ID != "" && it.Target.Year == year && (it.TargetType == "" || it.TargetType == kind) {
					return it.Target.ID, nil
				}
			}
		}
	} else if errors.Is(err, errDoubanBlocked) {
		return "", err
	}

	// 备选：豆瓣 suggest 公开接口（需年份或精确标题校验）
	if doubanIsBlocked() {
		return "", errDoubanBlocked
	}
	doubanPace()
	u := "https://movie.douban.com/j/subject_suggest?q=" + url.QueryEscape(title)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0 Safari/537.36")
	httpResp, err := doubanHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode == http.StatusForbidden || httpResp.StatusCode == http.StatusTooManyRequests {
		doubanTripBlock(httpResp.StatusCode)
		return "", errDoubanBlocked
	}
	if httpResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("suggest HTTP %d", httpResp.StatusCode)
	}
	var items []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Year  string `json:"year"`
		Type  string `json:"type"`
		URL   string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, 1<<20)).Decode(&items); err != nil {
		return "", err
	}
	wantKey := personNameKey(title)
	for _, it := range items {
		if year != "" && it.Year != "" && it.Year != year {
			continue
		}
		if personNameKey(it.Title) != wantKey {
			continue
		}
		id := it.ID
		if id == "" {
			if m := doubanWebSubjRe.FindStringSubmatch(it.URL); m != nil {
				id = m[1]
			}
		}
		if id != "" {
			return id, nil
		}
	}
	return "", nil
}

func fetchDoubanCastRemote(title, year, kind string) ([]doubanCelebrity, error) {
	subjectID, err := fetchDoubanSubjectID(title, year, kind)
	if err != nil || subjectID == "" {
		return nil, err
	}
	type rawPerson struct {
		Name      string `json:"name"`
		LatinName string `json:"latin_name"`
		Character string `json:"character"`
		Roles     []string `json:"roles"`
	}
	var d struct {
		Actors    []rawPerson `json:"actors"`
		Directors []rawPerson `json:"directors"`
		Writers   []rawPerson `json:"writers"`
	}
	basePath := "/movie/" + subjectID
	if kind == "tv" {
		basePath = "/tv/" + subjectID
	}
	status, err := doubanFrodoGet(basePath+"/celebrities", url.Values{}, &d)
	if err != nil {
		if status == http.StatusNotFound {
			// 部分条目无 /celebrities 子接口，回退同类型同 ID 详情页
			if _, e2 := doubanFrodoGet(basePath, url.Values{}, &d); e2 != nil {
				return nil, e2
			}
		} else {
			return nil, err
		}
	}
	var out []doubanCelebrity
	appendGroup := func(list []rawPerson, job string) {
		for _, p := range list {
			zh := cleanPersonName(toSimplified(p.Name))
			latin := strings.TrimSpace(p.LatinName)
			if zh == "" && latin == "" {
				continue
			}
			role := cleanDoubanRole(p.Character)
			if role == "" && len(p.Roles) > 0 {
				role = cleanDoubanRole(p.Roles[0])
			}
			out = append(out, doubanCelebrity{
				Name:      zh,
				LatinName: latin,
				Role:      role,
				Job:       job,
			})
		}
	}
	appendGroup(d.Actors, "Actor")
	appendGroup(d.Directors, "Director")
	appendGroup(d.Writers, "Writer")
	return out, nil
}

// ---- 缓存读写与匹配 ----

func doubanCastCacheKey(kind, title, year string) string {
	return strings.ToLower(kind) + ":" + strings.ToLower(strings.TrimSpace(title)) + "|" + strings.TrimSpace(year)
}

func loadDoubanCastCache(key string) (cels []doubanCelebrity, hit bool) {
	if model.DB == nil {
		return nil, false
	}
	var row model.DoubanCastCache
	if model.DB.First(&row, "cache_key = ?", key).Error != nil {
		return nil, false
	}
	now := time.Now()
	if row.Data != "" {
		if now.Sub(row.UpdatedAt) < doubanCacheTTL {
			var out []doubanCelebrity
			if json.Unmarshal([]byte(row.Data), &out) == nil {
				return out, true
			}
		}
		return nil, false
	}
	if row.NextAt.After(now) {
		return nil, true
	}
	return nil, false
}

func saveDoubanCastCache(key, kind, title, year string, cels []doubanCelebrity) {
	if model.DB == nil {
		return
	}
	now := time.Now()
	var row model.DoubanCastCache
	if model.DB.First(&row, "cache_key = ?", key).Error != nil {
		row = model.DoubanCastCache{CacheKey: key, Kind: kind}
	}
	row.Title = truncateStr(title, 250)
	row.Year = truncateStr(year, 16)
	row.UpdatedAt = now
	if len(cels) > 0 {
		if b, err := json.Marshal(cels); err == nil {
			row.Data = string(b)
			row.Tries = 0
			row.NextAt = time.Time{}
		}
	} else {
		row.Data = ""
		row.Tries++
		row.NextAt = now.Add(aiTransRetryAfter(row.Tries))
	}
	model.DB.Save(&row)
}

// doubanCastOf 取一部片目的豆瓣演职员表（本轮内存缓存 → SQLite 缓存 → 远端拉取 + TMDB 别名兜底）
func (r *personRunner) doubanCastOf(t embyTitleItem) []doubanCelebrity {
	if !r.cfg.DoubanCast || strings.TrimSpace(t.Name) == "" {
		return nil
	}
	kind := "movie"
	if t.Type == "Series" {
		kind = "tv"
	}
	year := ""
	if t.ProductionYear > 0 {
		year = strconv.Itoa(t.ProductionYear)
	}
	key := doubanCastCacheKey(kind, t.Name, year)
	if r.doubanCache == nil {
		r.doubanCache = map[string][]doubanCelebrity{}
	}
	if cels, ok := r.doubanCache[key]; ok {
		return cels
	}
	if cels, hit := loadDoubanCastCache(key); hit {
		r.doubanCache[key] = cels
		return cels
	}
	if doubanIsBlocked() {
		return nil
	}
	cels, err := doubanFetchHook(t.Name, year, kind)
	if err != nil && errors.Is(err, errDoubanBlocked) {
		return nil
	}
	// 主名称未命中时，用 TMDB 原名/中文名别名试一次，命中后回存主名称缓存键
	if len(cels) == 0 && r.tc != nil && !doubanIsBlocked() {
		if id, e := strconv.Atoi(providerID(t.ProviderIds, "Tmdb")); e == nil && id > 0 {
			if media, e := r.tc.getByTmdbID(id, kind == "tv"); e == nil && media != nil {
				for _, alt := range []string{media.OriginalTitle, media.Title} {
					alt = strings.TrimSpace(alt)
					if alt == "" || strings.EqualFold(alt, t.Name) {
						continue
					}
					if doubanIsBlocked() {
						break
					}
					got, e2 := doubanFetchHook(alt, year, kind)
					if e2 != nil && errors.Is(e2, errDoubanBlocked) {
						return nil
					}
					if len(got) > 0 {
						cels = got
						vlog("[豆瓣补源] 《%s》通过别名《%s》命中 %d 位演职员", t.Name, alt, len(cels))
						break
					}
				}
			}
		}
	}
	saveDoubanCastCache(key, kind, t.Name, year, cels)
	r.doubanCache[key] = cels
	return cels
}

// matchDoubanPerson 按人名（中文名或外文原名归一比对）匹配豆瓣演职员
func matchDoubanPerson(cels []doubanCelebrity, name, embyType string) (doubanCelebrity, bool) {
	want := personNameKey(name)
	if want == "" || len(cels) == 0 {
		return doubanCelebrity{}, false
	}
	wantGroup := creditGroupOf(embyType)
	var fallback doubanCelebrity
	hasFallback := false
	for _, c := range cels {
		if personNameKey(c.Name) != want && personNameKey(c.LatinName) != want {
			continue
		}
		if wantGroup == "" || creditGroupOf(c.Job) == wantGroup {
			return c, true
		}
		if !hasFallback {
			fallback, hasFallback = c, true
		}
	}
	return fallback, hasFallback
}
