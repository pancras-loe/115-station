package api
import "testing"
func TestOrganizeCollectionEnabledRouting(t *testing.T){
 enableCopyConfig(t,`{"create_collection":true}`)
 organizeCollectionCache.Store(277,organizeCollectionInfo{ID:99,Name:"黑夜传说"});defer organizeCollectionCache.Delete(277)
 got:=organizeCollectionCategory("电影/科幻-奇幻",&TmdbMedia{TmdbID:277,Title:"黑夜传说",MediaType:"movie"})
 if got!="电影/科幻-奇幻/黑夜传说(系列)"{t.Fatal(got)}
}
func TestBoundCollectionSharedAcrossGenres(t *testing.T){
 enableCopyConfig(t,`{"create_collection":true}`)
 for _,id:=range []int{277,12437}{organizeCollectionCache.Store(id,organizeCollectionInfo{ID:2326,Name:"黑夜传说"});defer organizeCollectionCache.Delete(id)}
 a:=boundCollectionCategory("电影/科幻-奇幻",&TmdbMedia{TmdbID:277,MediaType:"movie"},7)
 b:=boundCollectionCategory("电影/恐怖-惊悚",&TmdbMedia{TmdbID:12437,MediaType:"movie"},7)
 if a!="电影/科幻-奇幻/黑夜传说(系列)"||b!=a{t.Fatalf("同合集须同落点: %s / %s",a,b)}
}
func TestOrganizeCollectionPath(t *testing.T){
 for _,name:=range []string{"国际机场","国际机场（系列）","国际机场(系列)","国际机场 Collection"}{got:=appendOrganizeCollection("电影/恐怖-惊悚","movie",organizeCollectionInfo{ID:1,Name:name});if got!="电影/恐怖-惊悚/国际机场(系列)"{t.Fatal(got)}}
 if got:=appendOrganizeCollection("剧集","tv",organizeCollectionInfo{ID:1,Name:"测试"});got!="剧集"{t.Fatal(got)}
 if got:=appendOrganizeCollection("电影","movie",organizeCollectionInfo{});got!="电影"{t.Fatal(got)}
}
