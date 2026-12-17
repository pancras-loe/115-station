package api
import("testing";"encoding/json";"bytes")
func TestSeedPeoplePreservesLocalizedAliasAndRole(t *testing.T){
 for _,provider:=range []map[string]any{{"tmdb":"1240922"},{"Tmdb":float64(1240922)},nil}{
  original:=map[string]any{"Id":"42","Type":"Actor","Name":"邱泽","Role":"饰 周亦白"};if provider!=nil{original["ProviderIds"]=provider}
  people:=[]any{original};before,_:=json.Marshal(people)
  credits:=&titleCredits{cast:[]tmdbCastMember{{ID:1240922,Name:"邱澤",Character:"Chou Yi-bai"}},entries:[]creditEntry{{ID:1240922,Names:[]string{"邱澤","邱泽"},Group:"cast"}},zh:map[int]string{}}
  for i:=0;i<2;i++{people=seedTMDBPeople(people,credits);after,_:=json.Marshal(people);if !bytes.Equal(before,after){t.Fatalf("round %d changed existing Chinese actor: %s",i,after)}}
 }
}
