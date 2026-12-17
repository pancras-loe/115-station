package api

import("testing";"path/filepath")

func TestForceRewriteDoesNotRegisterExistingSTRMAsFresh(t *testing.T){
 root:=t.TempDir();f:=remoteFile{Path:"库/电影",Name:"片.mkv",PickCode:"testpc"}
 prev:=forceRewriteStrm.Load();defer forceRewriteStrm.Store(prev)
 forceRewriteStrm.Store(false)
 rel,wrote,e:=writeStrmNamed(root,"http://localhost:6060","",false,false,f,"片.strm");if e!=nil||!wrote{t.Fatal(rel,wrote,e)}
 dir:=filepath.Join(root,"库","电影");if got:=takeFreshStrms(dir);len(got)!=1{t.Fatal("首次创建应登记",got)}
 forceRewriteStrm.Store(true)
 _,wrote,e=writeStrmNamed(root,"http://localhost:6060","",false,false,f,"片.strm");if e!=nil||!wrote{t.Fatal(wrote,e)}
 if got:=takeFreshStrms(dir);len(got)!=0{t.Fatal("已有文件重写不应触发新入库探测",got)}
}
