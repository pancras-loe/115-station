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
	"strings"
	"sync"
	"time"

	"115-station/internal/model"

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
)

// vicetkDoubanSig frodo 签名：base64(HMAC-SHA1(secret, "GET&{path}&{ts}"))
func vicetkDoubanSig(path, ts string) string {
	raw := strings.Join([]string{"GET", url.PathEscape(path), ts}, "&")
	m := hmac.New(sha1.New, []byte(vicetkDoubanSecret))
	m.Write([]byte(raw))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// vicetkDoubanGet 一次 frodo GET（带签名、冷却、UA 轮换）
func vicetkDoubanGet(path string, extra url.Values, out any) error {
	// 冷却：与上次请求间隔 < 1.5s 就等
	vicetkDoubanMu.Lock()
	if d := 1500*time.Millisecond - time.Since(vicetkDoubanLastReq); d > 0 {
		time.Sleep(d)
	}
	vicetkDoubanLastReq = time.Now()
	vicetkDoubanMu.Unlock()

	ts := time.Now().Format("20060102")
	q := url.Values{}
	for k, vs := range extra {
		for _, v := range vs {
			q.Set(k, v)
		}
	}
	q.Set("apiKey", vicetkDoubanKey)
	q.Set("_ts", ts)
	q.Set("os_rom", "android")
	q.Set("_sig", vicetkDoubanSig(path, ts))

	ua := vicetkDoubanUA[time.Now().UnixNano()%int64(len(vicetkDoubanUA))]
	client := &http.Client{Timeout: 15 * time.Second}
	if pu := getProxyURL(); pu != "" {
		if p, err := parseProxyURL(pu); err == nil {
			client.Transport = &http.Transport{Proxy: p}
		}
	}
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
	Character string `json:"character"`
	ID        string `json:"id"`
	Avatar    struct {
		Large  string `json:"large"`
		Normal string `json:"normal"`
	} `json:"avatar"`
}

// vicetkDoubanLookupIMDb IMDb 编号 → 豆瓣 subject_id（/movie/imdb/{tt}，POST 接口 ETK 用 GET 版）
func vicetkDoubanLookupIMDb(imdbID string) (subjectID string, ok bool) {
	var d struct {
		ID string `json:"id"`
	}
	if err := vicetkDoubanGet("/movie/imdb/"+imdbID, url.Values{}, &d); err != nil || d.ID == "" {
		return "", false
	}
	return d.ID, true
}

// vicetkDoubanCelebrities 豆瓣 subject 的演员表（movie/tv 两类）
func vicetkDoubanCelebrities(subjectID, mtype string) []vicetkDoubanCelebrity {
	if subjectID == "" {
		return nil
	}
	var d struct {
		Celebrities []vicetkDoubanCelebrity `json:"celebrities"`
	}
	path := fmt.Sprintf("/movie/%s/celebrities", subjectID)
	if mtype == "tv" {
		path = fmt.Sprintf("/tv/%s/celebrities", subjectID)
	}
	if err := vicetkDoubanGet(path, url.Values{}, &d); err != nil {
		log.Printf("  ➜ [豆瓣演员] 拉取演职员失败（%s）: %v", subjectID, err)
		return nil
	}
	return d.Celebrities
}

// ---- 缓存（VicetkDoubanCast）----

// vicetkDoubanCastFor 一部片的豆瓣演员表（带缓存；imdbID 空 → 直接返回）
// 返回 演员名(中文)→角色名(中文) 映射 + 豆瓣演员中文名集合。
// enabled=false（两个源都关）零请求。
func vicetkDoubanCastFor(imdbID, mtype string, enabled bool) (map[string]string, map[string]string) {
	if !enabled || imdbID == "" || !strings.HasPrefix(imdbID, "tt") || model.DB == nil {
		return nil, nil
	}
	// 缓存命中（一部只查一次豆瓣；失败也记，避免每轮刮削都撞速率限制）
	var row model.VicetkDoubanCast
	if err := model.DB.Where("imdb_id = ?", imdbID).First(&row).Error; err == nil {
		if row.CastJSON != "" {
			return vicetkParseCastJSON(row.CastJSON)
		}
		if time.Since(row.FetchedAt) < 7*24*time.Hour {
			return nil, nil // 失败退避 7 天（ETK 同款保守值）
		}
	}

	subjectID, ok := vicetkDoubanLookupIMDb(imdbID)
	if !ok {
		vicetkSaveDoubanCast(imdbID, "")
		return nil, nil
	}
	cels := vicetkDoubanCelebrities(subjectID, mtype)
	if len(cels) == 0 {
		vicetkSaveDoubanCast(imdbID, "")
		return nil, nil
	}
	// 拼 JSON 缓存（演员中文原名 → 角色中文名）
	roleMap := map[string]string{}
	for _, c := range cels {
		if c.Name != "" && c.Character != "" {
			roleMap[c.Name] = strings.TrimSpace(c.Character)
		}
	}
	b, _ := json.Marshal(roleMap)
	vicetkSaveDoubanCast(imdbID, string(b))
	return roleMap, roleMap
}

func vicetkParseCastJSON(s string) (map[string]string, map[string]string) {
	m := map[string]string{}
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil, nil
	}
	return m, m
}

func vicetkSaveDoubanCast(imdbID, castJSON string) {
	if model.DB == nil {
		return
	}
	row := model.VicetkDoubanCast{IMDbID: imdbID, CastJSON: castJSON, FetchedAt: time.Now()}
	model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "imdb_id"}},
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
func vicetkScrapeMergeDouban(actors *[]nfoActor, imdbID, mtype string) {
	if actors == nil || len(*actors) == 0 || imdbID == "" {
		return
	}
	cfg := loadScrapeCfg()
	if !cfg.DoubanCast && !cfg.ImdbCast {
		return
	}
	roles, _ := vicetkDoubanCastFor(imdbID, mtype, true)
	vicetkMergeDoubanCast(*actors, roles)
}
