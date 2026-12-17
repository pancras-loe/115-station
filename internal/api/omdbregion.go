package api

import (
	"115-station/internal/model"
	"encoding/json"
	"fmt"
	"gorm.io/gorm/clause"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type omdbRegion struct {
	IMDbID   string    `json:"imdb_id"`
	Country  string    `json:"country_raw"`
	Language string    `json:"language_raw"`
	Codes    []string  `json:"codes"`
	Source   string    `json:"source"`
	Status   string    `json:"status"`
	Checked  time.Time `json:"checked_at"`
}

var omdbLock sync.Mutex
var imdbPattern = regexp.MustCompile(`^tt\d{7,12}$`)
var omdbHTTP = &http.Client{Timeout: 10 * time.Second}

func omdbKey() string {
	if v := strings.TrimSpace(os.Getenv("OMDB_API_KEY")); v != "" {
		return v
	}
	p := os.Getenv("OMDB_API_KEY_FILE")
	if p == "" {
		p = "/app/omdb-api.key"
	}
	b, e := os.ReadFile(p)
	if e == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}
func omdbCodes(raw string) []string {
	names := map[string]string{"china": "CN", "mainland china": "CN", "taiwan": "TW", "hong kong": "HK", "macao": "MO", "macau": "MO", "japan": "JP", "south korea": "KR", "united states": "US", "united kingdom": "GB", "france": "FR", "germany": "DE", "italy": "IT", "spain": "ES", "india": "IN", "thailand": "TH", "canada": "CA", "australia": "AU", "russia": "RU", "singapore": "SG", "malaysia": "MY"}
	out := []string{}
	for _, s := range strings.Split(raw, ",") {
		v := names[strings.ToLower(strings.TrimSpace(s))]
		if v == "" {
			return nil
		}
		found := false
		for _, x := range out {
			if x == v {
				found = true
			}
		}
		if !found {
			out = append(out, v)
		}
	}
	return out
}
func fetchOMDbRegion(endpoint, key, id, kind string) (omdbRegion, error) {
	out := omdbRegion{IMDbID: id, Source: "omdb", Status: "unavailable", Checked: time.Now()}
	q := url.Values{"apikey": {key}, "i": {id}, "r": {"json"}}
	resp, err := omdbHTTP.Get(endpoint + "?" + q.Encode())
	if err != nil {
		return out, fmt.Errorf("OMDb 网络请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return out, fmt.Errorf("OMDb HTTP %d", resp.StatusCode)
	}
	var d struct {
		Response, Error, Country, Language, Type string
		IMDbID                                   string `json:"imdbID"`
	}
	if json.NewDecoder(resp.Body).Decode(&d) != nil {
		return out, fmt.Errorf("OMDb 响应解析失败")
	}
	if d.Response != "True" {
		return out, fmt.Errorf("OMDb 未返回有效条目")
	}
	want := "movie"
	if kind == "tv" {
		want = "series"
	}
	if d.IMDbID != id || d.Type != want {
		return out, fmt.Errorf("OMDb 编号或条目类型不符")
	}
	out.Country = d.Country
	out.Language = d.Language
	out.Codes = omdbCodes(d.Country)
	if len(out.Codes) > 0 {
		out.Status = "confirmed"
	}
	return out, nil
}
func lookupOMDbRegion(id, kind string) omdbRegion {
	if !imdbPattern.MatchString(id) {
		return omdbRegion{Status: "missing_imdb"}
	}
	omdbLock.Lock()
	defer omdbLock.Unlock()
	cacheKey := "omdb-region:" + kind + ":" + id
	if model.DB != nil {
		var row model.Setting
		if model.DB.Where("key = ?", cacheKey).First(&row).Error == nil {
			var data omdbRegion
			if json.Unmarshal([]byte(row.Value), &data) == nil {
				ttl := 24 * time.Hour
				if data.Status == "confirmed" {
					ttl = 30 * 24 * time.Hour
				}
				if time.Since(data.Checked) < ttl {
					return data
				}
			}
		}
	}
	key := omdbKey()
	if key == "" {
		return omdbRegion{IMDbID: id, Status: "not_configured"}
	}
	out, _ := fetchOMDbRegion("https://www.omdbapi.com/", key, id, kind)
	if model.DB != nil {
		b, _ := json.Marshal(out)
		row := model.Setting{Key: cacheKey, Value: string(b)}
		model.DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&row)
	}
	return out
}
func needsOMDb(m *TmdbMedia) bool {
	return m.OrigLanguage == "zh" || m.OrigLanguage == "cmn" || m.OrigLanguage == "cn" || m.OrigLanguage == "yue"
}
func applyOMDbRegion(m *TmdbMedia, info omdbRegion) {
	m.IMDbID = info.IMDbID
	m.RegionSource = info.Source
	m.RegionStatus = info.Status
	m.IMDbCountry = info.Country
	if info.Status == "confirmed" {
		m.OrigCountry = append([]string(nil), info.Codes...)
		m.ProdCountry = append([]string(nil), info.Codes...)
	}
}
func (tc *TmdbClient) enrichOMDb(m *TmdbMedia) {
	if m == nil || tc == nil || !needsOMDb(m) {
		return
	}
	if m.IMDbID == "" {
		b, e := tc.get(fmt.Sprintf("/%s/%d/external_ids", m.MediaType, m.TmdbID), nil)
		if e == nil {
			var d struct {
				ID string `json:"imdb_id"`
			}
			json.Unmarshal(b, &d)
			m.IMDbID = d.ID
		}
	}
	applyOMDbRegion(m, lookupOMDbRegion(m.IMDbID, m.MediaType))
}

// 分类前补全，覆盖搜索缓存命中的老元数据；无密钥时不引入网络调用。
func enrichRegionForSorting(m *TmdbMedia) {
	if m == nil || !needsOMDb(m) || m.RegionStatus != "" || omdbKey() == "" {
		return
	}
	tc, e := loadTmdbClient()
	if e == nil {
		tc.enrichOMDb(m)
	}
}
func regionNFO(tc *TmdbClient, body []byte, id int, kind string) (string, []string) {
	var d struct {
		Language string `json:"original_language"`
		IMDbID   string `json:"imdb_id"`
		External struct {
			IMDbID string `json:"imdb_id"`
		} `json:"external_ids"`
		Origin     []string         `json:"origin_country"`
		Production []tmdbISOCountry `json:"production_countries"`
	}
	json.Unmarshal(body, &d)
	m := &TmdbMedia{TmdbID: id, MediaType: kind, OrigLanguage: d.Language, IMDbID: d.IMDbID, OrigCountry: d.Origin, ProdCountry: isoCountries(d.Production)}
	if m.IMDbID == "" {
		m.IMDbID = d.External.IMDbID
	}
	tc.enrichOMDb(m)
	codes := m.OrigCountry
	if len(codes) == 0 {
		codes = m.ProdCountry
	}
	labels := []string{}
	names := map[string]string{"CN": "中国大陆", "TW": "中国台湾", "HK": "中国香港", "MO": "中国澳门"}
	for _, c := range codes {
		if n := names[c]; n != "" {
			labels = append(labels, n)
		} else {
			labels = append(labels, c)
		}
	}
	return m.IMDbID, labels
}
