package api

import (
	"115-station/internal/model"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScrapeLocaleRequestAndNFO(t *testing.T) {
	newTestDB(t, "locale-request.db")
	model.DB.Create(&model.Setting{Key: personFillSetting, Value: `{"max_cast":10}`})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("language") != "en-US" || req.URL.Query().Get("include_image_language") != "ja,en,null" {
			t.Errorf("wrong locale: %s", req.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"title":"English Title","release_date":"2020-01-01","overview":"English overview","credits":{"cast":[{"id":1,"name":"Actor","character":"Role"}]},"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":3,"certification":"PG"}]}]}}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	s := newScrapeSession(&TmdbClient{APIKey: "k", APIURL: srv.URL, httpClient: srv.Client()}, fileScrapeOpts{WriteNFO: true}, newFileScrapeWriter(nil, false, false), &fakeScrapeReporter{})
	r := &titleRun{s: s, t: scrapeTitle{Kind: "movie", Title: "Test", Dir: metaDest{Local: dir}}, tmdbID: 1, st: &titleScrapeStat{}, locale: scrapeLocale{Metadata: "en-US", Image: "ja-JP", Country: "US"}}
	r.run()
	b, err := os.ReadFile(filepath.Join(dir, "movie.nfo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "<mpaa>PG</mpaa>") || !strings.Contains(string(b), "<title>English Title</title>") || !strings.Contains(string(b), "<role>Role</role>") {
		t.Fatalf("NFO locale not applied: %s", b)
	}
}

func TestScrapeLocaleLibraryPriority(t *testing.T) {
	var libs []embyMediaFolder
	if err := json.Unmarshal([]byte(`[{"Name":"电影","Locations":["/media/movies"],"LibraryOptions":{"PreferredMetadataLanguage":"en-US","MetadataCountryCode":"us","PreferredImageLanguage":"ja-JP"}},{"Name":"子库","Locations":["/media/movies/kids"],"LibraryOptions":{"PreferredMetadataLanguage":"fr-FR","MetadataCountryCode":"FR","PreferredImageLanguage":"en-US"}}]`), &libs); err != nil {
		t.Fatal(err)
	}
	a := selectScrapeLocale("/media/movies/a/film.strm", libs)
	if a.Metadata != "en-US" || a.Country != "US" || a.Image != "ja-JP" {
		t.Fatalf("%+v", a)
	}
	b := selectScrapeLocale("/media/movies/kids/b", libs)
	if b.Metadata != "fr-FR" || b.Library != "子库" {
		t.Fatalf("%+v", b)
	}
	c := selectScrapeLocale("/media/movies-other/a", libs)
	if c.Metadata != "zh-CN" || c.Library != "" {
		t.Fatalf("prefix collision: %+v", c)
	}
	if selectScrapeLocale("/media/movies/a", libs) != a {
		t.Fatal("cross-library pollution")
	}
}

func TestScrapeImageLanguageIndependent(t *testing.T) {
	l := scrapeLocale{Metadata: "en-US", Image: "ja-JP"}
	langs := l.imageLanguages()
	if langs[0] != "ja" || langs[1] != "en" {
		t.Fatal(langs)
	}
	en, ja := "en", "ja"
	imgs := []tmdbImage{{FilePath: "/en.png", Lang: &en}, {FilePath: "/ja.png", Lang: &ja}}
	if got := pickTMDBImage(imgs, langs, ".png"); got != "/ja.png" {
		t.Fatal(got)
	}
}

func TestScrapeCertificationUsesCountry(t *testing.T) {
	body := []byte(`{"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":4,"certification":"R"},{"type":3,"certification":"PG-13"}]},{"iso_3166_1":"FR","release_dates":[{"type":3,"certification":"12"}]}]},"content_ratings":{"results":[{"iso_3166_1":"US","rating":"TV-14"}]}}`)
	if scrapeCertification(body, "US", "movie") != "PG-13" || scrapeCertification(body, "FR", "movie") != "12" || scrapeCertification(body, "US", "tv") != "TV-14" {
		t.Fatal("wrong region")
	}
	if scrapeCertification(body, "CN", "movie") != "" || scrapeCertification(body, "", "movie") != "" {
		t.Fatal("must not borrow another region")
	}
}
