package api
import("testing";"os";"path/filepath";"115-station/internal/model")
func TestFullRepairPreservesValidMetadataAndArchivesStale(t *testing.T){
 newTestDB(t,"full-repair.db");h:=&Handler{DB:model.DB};root:=t.TempDir();p:=fullParams{LocalPath:root,Repair:true};valid:="库/电影/有效{tmdb=1}";stale:="库/电影/失效{tmdb=2}"
 for _,rel:=range []string{valid+"/v.strm",valid+"/movie.nfo",valid+"/meta.json",stale+"/v.strm",stale+"/poster.jpg","其他库/movie.strm"}{local:=filepath.Join(root,filepath.FromSlash(rel));os.MkdirAll(filepath.Dir(local),0755);os.WriteFile(local,[]byte("original"),0644)}
 h.DB.Create(&model.SyncedFile{FileID:"old",RelPath:stale+"/v.strm"});backup,_,err:=h.prepareFullRepair(p,"库",nil,nil,true);if err!=nil{t.Fatal(err)}
 if err=h.finishFullRepair(p,"库",backup,map[string]bool{valid+"/v.strm":true});err!=nil{t.Fatal(err)}
 for _,rel:=range []string{valid+"/movie.nfo",valid+"/meta.json","其他库/movie.strm"}{if _,err=os.Stat(filepath.Join(root,filepath.FromSlash(rel)));err!=nil{t.Fatal("有效或其他库数据不应改动",rel,err)}}
 if _,err=os.Stat(filepath.Join(root,filepath.FromSlash(stale)));!os.IsNotExist(err){t.Fatal("失效目录应移除",err)}
 if _,err=os.Stat(filepath.Join(backup,"stale/电影/失效{tmdb=2}/poster.jpg"));err!=nil{t.Fatal("刮削图片必须可恢复",err)}
}
func TestFullRepairRejectsIncompleteBeforeChangingFiles(t *testing.T){
 newTestDB(t,"repair-incomplete.db");h:=&Handler{DB:model.DB};root:=t.TempDir();p:=fullParams{LocalPath:root,Repair:true,Rebuild:true}
 if _,_,e:=h.prepareFullRepair(p,"库",nil,nil,false);e==nil{t.Fatal("扫描不完整必须停止")}
 if _,e:=os.Stat(filepath.Join(root,".sync-recovery"));!os.IsNotExist(e){t.Fatal("不完整不得开始修改")}
}
func TestFullRebuildArchivesRatherThanDeletes(t *testing.T){
 newTestDB(t,"repair-rebuild.db");h:=&Handler{DB:model.DB};root:=t.TempDir();local:=filepath.Join(root,"库/title/meta.json");os.MkdirAll(filepath.Dir(local),0755);os.WriteFile(local,[]byte("manual"),0644)
 backup,_,e:=h.prepareFullRepair(fullParams{LocalPath:root,Rebuild:true},"库",nil,nil,true);if e!=nil{t.Fatal(e)}
 b,e:=os.ReadFile(filepath.Join(backup,"files/title/meta.json"));if e!=nil||string(b)!="manual"{t.Fatal("重建前备份必须完整",e)}
}
