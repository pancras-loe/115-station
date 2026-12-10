package api

import (
	"encoding/json"
	"strconv"
	"strings"
)

// 每次刮削任务读取一次媒体库设置，片目按最长目录前缀各自选择。
type scrapeLocale struct {
	Metadata string `json:"PreferredMetadataLanguage"`
	Country  string `json:"MetadataCountryCode"`
	Image    string `json:"PreferredImageLanguage"`
	Library  string `json:"-"`
}

func selectScrapeLocale(path string, libs []embyMediaFolder) scrapeLocale {
	out := scrapeLocale{Metadata: "zh-CN", Image: "zh-CN"}
	path = strings.TrimRight(strings.ReplaceAll(path, "\\", "/"), "/")
	best := -1
	for _, lib := range libs {
		for _, loc := range lib.Locations {
			loc = strings.TrimRight(strings.ReplaceAll(loc, "\\", "/"), "/")
			if loc == "" || !(path == loc || strings.HasPrefix(path, loc+"/")) || len(loc) <= best {
				continue
			}
			best = len(loc)
			out = lib.LibraryOptions
			out.Library = lib.Name
			if strings.TrimSpace(out.Metadata) == "" {
				out.Metadata = "zh-CN"
			}
			if strings.TrimSpace(out.Image) == "" {
				out.Image = "zh-CN"
			}
			out.Country = strings.ToUpper(strings.TrimSpace(out.Country))
		}
	}
	return out
}

func (l scrapeLocale) imageLanguages() []string {
	lang := strings.ToLower(strings.Split(strings.ReplaceAll(l.Image, "_", "-"), "-")[0])
	if lang == "" {
		lang = "zh"
	}
	out := []string{lang}
	if lang != "en" {
		out = append(out, "en")
	}
	return append(out, "")
}

func (r *titleRun) localizedCrew(crew []tmdbCrewMember, keep func(tmdbCrewMember) bool, title, year, kind string) []string {
	if r.locale.Metadata == "" || strings.HasPrefix(strings.ToLower(r.locale.Metadata), "zh") {
		return nfoCrewNamesWithDouban(crew, keep, title, year, kind)
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range crew {
		if c.Name != "" && keep(c) && !seen[c.Name] {
			seen[c.Name] = true
			out = append(out, c.Name)
		}
	}
	return out
}

func (r *titleRun) localizedActors(cast []tmdbCastMember, title, year, kind string) []nfoActor {
	if r.locale.Metadata == "" || strings.HasPrefix(strings.ToLower(r.locale.Metadata), "zh") {
		return nfoActorsWithDouban(cast, title, year, kind)
	}
	cfg := defaultPersonFillCfg()
	if v := settingValueCompat(personFillSetting); v != "" {
		_ = json.Unmarshal([]byte(v), &cfg)
	}
	cast, _ = mergeCastSources(cast, nil, normalizePersonFillCfg(cfg).MaxCast)
	out := make([]nfoActor, 0, len(cast))
	for _, c := range cast {
		order := len(out)
		a := nfoActor{Name: c.Name, Role: c.Character, Type: "Actor", Order: &order}
		if c.ID > 0 {
			a.TmdbID = strconv.Itoa(c.ID)
		}
		if c.ProfilePath != "" {
			a.Thumb = tmdbImageURL(tmdbImageBase(), "h632", c.ProfilePath)
		}
		out = append(out, a)
	}
	return out
}

// 只采用指定地区实际发布的认证；源站缺失时留空，不借用其他地区分级。
func scrapeCertification(body []byte, country, kind string) string {
	if country == "" {
		return ""
	}
	var d struct {
		Releases struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Dates   []struct {
					Certification string `json:"certification"`
					Type          int    `json:"type"`
				} `json:"release_dates"`
			} `json:"results"`
		} `json:"release_dates"`
		Ratings struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Rating  string `json:"rating"`
			} `json:"results"`
		} `json:"content_ratings"`
	}
	if json.Unmarshal(body, &d) != nil {
		return ""
	}
	if kind == "tv" {
		for _, r := range d.Ratings.Results {
			if strings.EqualFold(r.Country, country) {
				return strings.TrimSpace(r.Rating)
			}
		}
	} else {
		for _, r := range d.Releases.Results {
			if !strings.EqualFold(r.Country, country) {
				continue
			}
			fallback := ""
			for _, date := range r.Dates {
				cert := strings.TrimSpace(date.Certification)
				if cert == "" {
					continue
				}
				if date.Type == 3 {
					return cert
				}
				if fallback == "" {
					fallback = cert
				}
			}
			return fallback
		}
	}
	return ""
}
