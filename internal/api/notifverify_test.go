package api
import("testing";"os";"path/filepath";"net/http";"net/http/httptest")
func TestNotificationLocalMediaRequiresPlayableProduct(t *testing.T){
 dir:=t.TempDir();os.WriteFile(filepath.Join(dir,"poster.jpg"),[]byte("image"),0644);if notificationLocalMedia(dir){t.Fatal("图片不能作为入库产物")};os.WriteFile(filepath.Join(dir,"movie.strm"),nil,0644);if notificationLocalMedia(dir){t.Fatal("空STRM不能成功")};os.WriteFile(filepath.Join(dir,"movie.strm"),[]byte("http://local/video"),0644);if !notificationLocalMedia(dir){t.Fatal("有效STRM应确认")}
}
func TestNotificationEmbyFailureIsNotDeleted(t *testing.T){
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(503)}));defer server.Close()
 if _,e:=notificationEmbyPaths(embyRefreshCfg{ServerURL:server.URL,APIKey:"test"});e==nil{t.Fatal("Emby不可达不能当作删除成功")}
}
func TestNotificationPathsRequireExactBoundary(t *testing.T){
 actual:=[]string{"/media/film-other/video.strm"};if notificationPathState("/media/film",actual,true){t.Fatal("路径前缀不能误匹配")};actual=append(actual,"/media/film/video.strm");if !notificationPathState("/media/film",actual,true){t.Fatal("子项存在意味着目录尚未清理")};if notificationPathState("/media/film",actual,false){t.Fatal("文件需要精确匹配")}
}
