package api

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// seriesEpisodes retains season boundaries when a batch contains several seasons.
type seriesEpisodes map[int][]int

func (s seriesEpisodes) merge(season int, eps []int, other seriesEpisodes) {
	add := func(n int, values []int) {
		if _, ok := s[n]; !ok {
			s[n] = nil
		}
		for _, v := range values {
			if v <= 0 {
				continue
			}
			found := false
			for _, old := range s[n] {
				if old == v {
					found = true
					break
				}
			}
			if !found {
				s[n] = append(s[n], v)
			}
		}
	}
	if season > 0 {
		add(season, eps)
	}
	for n, values := range other {
		add(n, values)
	}
}

func (s seriesEpisodes) label() string {
	var seasons []int
	for n := range s {
		seasons = append(seasons, n)
	}
	sort.Ints(seasons)
	if len(seasons) == 0 {
		return ""
	}
	var labels, ranges []string
	for i := 0; i < len(seasons); {
		j := i
		for j+1 < len(seasons) && seasons[j+1] == seasons[j]+1 {
			j++
		}
		label := fmt.Sprintf("S%02d", seasons[i])
		if j > i {
			label += fmt.Sprintf("-S%02d", seasons[j])
		}
		labels = append(labels, label)
		i = j + 1
	}
	for _, n := range seasons {
		span := epSpanLabel(s[n])
		if span == "" {
			continue
		}
		prefix := fmt.Sprintf("S%02d", n)
		parts := strings.Split(span, ",")
		for _, p := range parts {
			if strings.HasPrefix(p, "E") {
				ranges = append(ranges, prefix+p)
			} else {
				ranges = append(ranges, prefix+" "+p)
			}
		}
	}
	if len(ranges) > 0 {
		labels = append(labels, strings.Join(ranges, "、"))
	}
	return strings.Join(labels, "，")
}

// notificationEchoKeys records episode identities rather than suppressing an entire season.
func (e mediaNotifEntry) notificationEchoKeys() []string {
	if e.Kind != "剧集" {
		if k := e.mergeKey(); k != "" {
			return []string{k}
		}
		return nil
	}
	seasons := seriesEpisodes{}
	seasons.merge(0, nil, e.Seasons)
	if len(seasons) == 0 {
		seasons.merge(e.Season, e.Eps, nil)
	}
	base := "tv:" + strings.ToLower(strings.TrimSpace(e.Title))
	keys := []string{base}
	for s, eps := range seasons {
		season := fmt.Sprintf("%s|s%d", base, s)
		keys = append(keys, season)
		for _, ep := range eps {
			keys = append(keys, fmt.Sprintf("%s|e%d", season, ep))
		}
	}
	// Incoming episode events only consult episode keys; container events consult their own key.
	if e.Season > 0 && len(e.Eps) > 0 && len(e.Seasons) == 0 {
		keys = nil
		for _, ep := range e.Eps {
			keys = append(keys, fmt.Sprintf("%s|s%d|e%d", base, e.Season, ep))
		}
	}
	return keys
}

// seriesRoot finds the stable series directory even after Emby has deleted it.
func seriesRoot(p string) string {
	p = strings.TrimRight(filepathToSlash(p), "/")
	if p == "" {
		return ""
	}
	if strings.EqualFold(path.Ext(p), ".strm") || videoExts[strings.ToLower(pathExt(p))] {
		p = path.Dir(p)
	}
	for cur := p; cur != "." && cur != "/" && cur != ""; cur = path.Dir(cur) {
		if id, _ := extractTmdbID(path.Base(cur)); id > 0 {
			return cur
		}
	}
	if strings.EqualFold(path.Ext(p), ".strm") || strings.EqualFold(path.Ext(p), ".mkv") || strings.EqualFold(path.Ext(p), ".mp4") {
		p = path.Dir(p)
	}
	if pn := parseFileName(path.Base(p)); pn != nil && pn.Season > 0 && !pn.IsMovieTitle() {
		p = path.Dir(p)
	}
	return p
}

func seriesTypeLine(countries, genres []string) string {
	parts := append([]string(nil), countries...)
	parts = append(parts, "剧集")
	if len(genres) > 0 {
		parts = append(parts, strings.Join(genres, "、"))
	}
	return strings.Join(parts, "，")
}

// fillMediaTypes also covers organize-only cards before an Emby event arrives.
func (e *mediaNotifEntry) fillMediaTypes() {
	countries, genres := notificationMediaTypes(e.orgMedia)
	if len(e.Countries) == 0 {
		e.Countries = countries
	}
	if len(e.Genres) == 0 {
		e.Genres = genres
	}
}

func notificationMediaTypes(m *TmdbMedia) ([]string, []string) {
	if m == nil {
		return nil, nil
	}
	countryNames := map[string]string{"CN": "中国", "HK": "中国香港", "TW": "中国台湾", "MO": "中国澳门", "US": "美国", "GB": "英国", "JP": "日本", "KR": "韩国", "FR": "法国", "DE": "德国", "CA": "加拿大", "AU": "澳大利亚", "TH": "泰国", "IN": "印度"}
	genreNames := map[int]string{16: "动画", 35: "喜剧", 18: "剧情", 80: "犯罪", 99: "纪录", 10751: "家庭", 10759: "动作冒险", 10762: "儿童", 9648: "悬疑", 10763: "新闻", 10764: "真人秀", 10765: "科幻奇幻", 10766: "肥皂剧", 10767: "脱口秀", 10768: "战争政治", 37: "西部", 28: "动作", 12: "冒险", 14: "奇幻", 27: "恐怖", 10749: "爱情", 878: "科幻", 53: "惊悚", 10402: "音乐", 36: "历史", 10752: "战争"}
	countries := m.OrigCountry
	if len(countries) == 0 {
		countries = m.ProdCountry
	}
	var cs, gs []string
	for _, c := range countries {
		if v := countryNames[c]; v != "" {
			c = v
		}
		if !containsStr(cs, c) {
			cs = append(cs, c)
		}
	}
	for _, id := range m.GenreIDs {
		if v := genreNames[id]; v != "" && !containsStr(gs, v) {
			gs = append(gs, v)
		}
	}
	return cs, gs
}
