package api
import("testing";"115-station/internal/model")
func TestOrgStepsExternalTools(t *testing.T){
 newTestDB(t,"steps.db")
 model.DB.Create(&model.Setting{Key:"org-steps",Value:`{"rename":false,"strm":false,"move":false}`})
 name:=plannedVideoName(&TmdbMedia{},remoteFile{Name:"NameTool-S01E01.mkv"},nil,"");if name!="NameTool-S01E01.mkv"{t.Fatal(name)}
 for _,key:=range []string{"recognize","probe","classify","move","strm","scrape","emby","translate","cover","wall","notify"}{if !orgStepEnabled(key){t.Fatalf("固定步骤 %s 不应被旧配置关闭",key)}}
 if orgStepEnabled("rename"){t.Fatal("重命名应可跳过")}
 original:="超验骇客 (2014) {tmdb=157353}";if got:=unchangedEntryPath(original+"/","原始.1080p.mkv");got!=original+"/原始.1080p.mkv"{t.Fatal("禁用改名不能重建片目名称",got)}
 media:=&TmdbMedia{Title:"新片名",Year:"2014",MediaType:"tv"};pl:=placeEntryFiles(media,"剧集",original,original,[]remoteFile{{Fid:"v",Name:"原始.S02E01.mkv"}},nil,map[string]*ParsedName{"v":{Season:2,Episode:1}});if pl.relOf["v"]!=original{t.Fatal("禁用改名不能生成模板季目录",pl)}
 if !orgStepEnabled("wash"){t.Fatal("未配置的洗版默认运行")}
}
