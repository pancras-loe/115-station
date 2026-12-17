package api
import("os";"path/filepath";"testing";"115-station/internal/model")
func TestLocalRenameLedger(t *testing.T){
 newTestDB(t,"local-rename.db");root:=t.TempDir();old:=filepath.Join(root,"old.strm");next:=filepath.Join(root,"new.strm");os.WriteFile(old,[]byte("https://example.invalid/video.mkv"),0600);info,_:=os.Stat(old);if localRenameIdentity(localFileSignature(info))==""{t.Skip("当前平台不提供设备号和inode，保留增删检测")}
 lib:=model.Library{Name:"改名库",Local:"rename-lib",Kind:"local",SyncMode:"local",LocalPaths:root};model.DB.Create(&lib);forgetLibraries();if _,_,e:=vicetkScanLocalLib(lib);e!=nil{t.Fatal(e)};var before model.SyncedFile;model.DB.First(&before)
 os.WriteFile(filepath.Join(root,"old.nfo"),[]byte("<movie/>"),0600);if e:=os.Rename(old,next);e!=nil{t.Fatal(e)};a,o,e:=vicetkScanLocalLib(lib);if e!=nil||a!=0||o!=0{t.Fatal(a,o,e)};var after model.SyncedFile;model.DB.First(&after);if before.ID!=after.ID||after.RelPath==before.RelPath||after.OrphanAt!=nil{t.Fatal("改名未保留原台账",after)};if _,e=os.Stat(filepath.Join(root,"new.nfo"));e!=nil{t.Fatal(e)}
}
func TestLocalRenameSidecars(t *testing.T){
 dir:=t.TempDir();old:=filepath.Join(dir,"old.mkv");next:=filepath.Join(dir,"new.mkv")
 for _,suffix:=range []string{".nfo",".json",".mediainfo.json"}{if e:=os.WriteFile(filepath.Join(dir,"old"+suffix),[]byte(suffix),0600);e!=nil{t.Fatal(e)}}
 os.WriteFile(filepath.Join(dir,"movie.nfo"),[]byte("generic"),0600)
 if e:=renameLocalSidecars(old,next);e!=nil{t.Fatal(e)}
 for _,suffix:=range []string{".nfo",".json",".mediainfo.json"}{b,e:=os.ReadFile(filepath.Join(dir,"new"+suffix));if e!=nil||string(b)!=suffix{t.Fatal(e)};if _,e:=os.Stat(filepath.Join(dir,"old"+suffix));!os.IsNotExist(e){t.Fatal("旧名未移除")}}
 if _,e:=os.Stat(filepath.Join(dir,"movie.nfo"));e!=nil{t.Fatal("通用NFO被改动")}
}
func TestLocalRenameConflict(t *testing.T){dir:=t.TempDir();os.WriteFile(filepath.Join(dir,"old.nfo"),[]byte("old"),0600);os.WriteFile(filepath.Join(dir,"new.nfo"),[]byte("existing"),0600);if renameLocalSidecars(filepath.Join(dir,"old.strm"),filepath.Join(dir,"new.strm"))==nil{t.Fatal("必须拒绝覆盖")};b,_:=os.ReadFile(filepath.Join(dir,"new.nfo"));if string(b)!="existing"{t.Fatal("目标被覆盖")}}
