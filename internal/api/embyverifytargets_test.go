package api

import("reflect";"testing";"time")
func TestEmbyVerifyIngestStorageParentUsesLibraryChildren(t *testing.T){
 f:=newFakeEmby(t,[]string{"/mnt/share1/ESrtm/电影"},false);f.childHit=true
 setupEmbyRefreshCfg(t,f.srv.URL,t.TempDir());embyVerifyDelays=[]time.Duration{0,time.Millisecond,2*time.Millisecond}
 cfg,_:=loadEmbyRefreshCfg();embyVerifyIngest(cfg,[]string{"/mnt/share1"})
 if len(f.parentQ)!=1||f.parentQ[0]!="lib1"{t.Fatal("应按实际库ID确认内容",f.parentQ)}
 if len(f.itemPathQ)!=2{t.Fatal("父路径展开后不应继续重复查询父路径",f.itemPathQ)}
}
func TestEmbyVerifyTargetsStorageParent(t *testing.T){
 got:=embyVerifyTargets("/mnt/share1",[]string{"/mnt/share1/ESrtm/电影","/mnt/share1/ESrtm/剧集","/mnt/share10/其他"})
 want:=[]string{"/mnt/share1/ESrtm/电影","/mnt/share1/ESrtm/剧集"};if !reflect.DeepEqual(got,want){t.Fatalf("父目录不能作为影视条目回查: %v",got)}
}
func TestEmbyVerifyTargetsExactFilePreserved(t *testing.T){p:="/mnt/share1/剧集/新剧/E02.strm";got:=embyVerifyTargets(p,[]string{"/mnt/share1/剧集"});if !reflect.DeepEqual(got,[]string{p}){t.Fatal(got)}}
func TestEmbyVerifyTargetsUnrelatedExcluded(t *testing.T){if got:=embyVerifyTargets("/mnt/share1",[]string{"/mnt/share10/电影"});len(got)!=0{t.Fatal(got)}}
