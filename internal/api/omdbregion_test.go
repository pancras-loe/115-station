package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestOMDbRegionVerifiedFixtures(t *testing.T) {
	for _, tc := range []struct{ id, country, want string }{{"tt51199819", "Taiwan", "TW"}, {"tt50546087", "Taiwan", "TW"}, {"tt7698978", "Hong Kong", "HK"}, {"tt38277657", "China", "CN"}, {"tt34513736", "Japan", "JP"}} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"Response":"True","imdbID":"` + tc.id + `","Type":"series","Country":"` + tc.country + `","Language":"Mandarin"}`))
		}))
		info, e := fetchOMDbRegion(s.URL, "test", tc.id, "tv")
		s.Close()
		if e != nil || !reflect.DeepEqual(info.Codes, []string{tc.want}) {
			t.Fatal(tc.id, info, e)
		}
		m := &TmdbMedia{OrigCountry: []string{"CN"}, ProdCountry: []string{"CN"}}
		applyOMDbRegion(m, info)
		r := sortingRule{Enabled: true, MediaType: "tv", Countries: []string{tc.want}}
		m.MediaType = "tv"
		if !matchSortingRule(r, m) {
			t.Fatal("地区规则应使用补全结果", tc.id)
		}
	}
}
func TestOMDbFailurePreservesRegion(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Response":"False","Error":"Error getting data."}`))
	}))
	defer s.Close()
	info, e := fetchOMDbRegion(s.URL, "test", "tt36596607", "tv")
	if e == nil {
		t.Fatal("缺失数据必须失败")
	}
	m := &TmdbMedia{OrigCountry: []string{"TW"}}
	applyOMDbRegion(m, info)
	if !reflect.DeepEqual(m.OrigCountry, []string{"TW"}) {
		t.Fatal("失败不得推测大陆")
	}
	if len(omdbCodes("Taiwan, Unknown")) != 0 {
		t.Fatal("不完整地区不能覆盖")
	}
	if !reflect.DeepEqual(omdbCodes("China, Taiwan"), []string{"CN", "TW"}) {
		t.Fatal("应保留合拍地区")
	}
}
func TestOMDbRejectsWrongIdentity(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Response":"True","imdbID":"tt31158594","Type":"episode","Country":"Taiwan"}`))
	}))
	defer s.Close()
	if _, e := fetchOMDbRegion(s.URL, "test", "tt31158594", "tv"); e == nil {
		t.Fatal("不接受单集或编号不符")
	}
}
