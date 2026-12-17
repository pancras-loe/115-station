package api

import (
	"115-station/internal/model"
	"testing"
)

func TestDeletedRecordedTitleBoundary(t *testing.T){
 newTestDB(t,"deleted-boundary.db");lib:=model.Library{Name:"ESrtm",Cid:"root",Path:"/ESrtm",Local:"ESrtm"};model.DB.Create(&lib)
 model.DB.Create(&model.OrganizeRecord{LibID:lib.ID,TargetDir:"电影/动作/波斯王子 (2010)",Status:"success"})
 if !recordedDeletedTitle("ESrtm/电影/动作/波斯王子 (2010)"){t.Fatal("已清台账的精确整理片目仍应允许删除通知")}
 for _,p:=range []string{"ESrtm","ESrtm/电影/动作","别的库/电影/动作/波斯王子 (2010)"}{if recordedDeletedTitle(p){t.Fatal("不应放行宽目录或别的库",p)}}
}
func TestCustomTaggedTitleAlsoQueuesScrape(t *testing.T) {
	layout := libCategoryLayout{libs: []layoutLib{{local: "ESrtm", cats: map[string]string{"电影/动作": "movie"}}}}
	p := "ESrtm/任意新分类/夏日的么么茶(2000){tmdb=20585}"
	keys, outside := syncScrapeKeys(layout, []string{p + "/movie.strm"})
	if outside != 0 || len(keys) != 1 || keys[0] != p {
		t.Fatalf("keys=%v outside=%d", keys, outside)
	}
}

func TestIncrementalTitleBoundary(t *testing.T) {
	l := buildLibCategoryLayout([]model.CategoryRule{{Name: "电影/动作", MediaType: "movie"}, {Name: "剧集/国产", MediaType: "tv"}})
	for _, p := range []string{"库/电影/动作/甲 (2020)", "库/剧集/国产/乙/Season 01", "ESrtm/自定义电影/夏日的么么茶(2000){tmdb=20585}", "ESrtm/自定义剧集/新剧{tmdb=123}/Season 01"} {
		if !incrTitleBoundary(l, p) {
			t.Errorf("title rejected: %s", p)
		}
	}
	for _, p := range []string{"", "库", "库/电影", "库/电影/动作", "库/剧集/国产", "ESrtm/自定义电影"} {
		if incrTitleBoundary(l, p) {
			t.Errorf("wide scope accepted: %s", p)
		}
	}
}
