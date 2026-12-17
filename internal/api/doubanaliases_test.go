package api
import("testing";"reflect")
func TestDoubanSearchAliases(t *testing.T){m:=&TmdbMedia{Title:"踩过界",OriginalTitle:"踩過界",Names:[]string{"盲侠大律师","踩过界","第 1 季","Legal Mavericks","盲侠大律师"}};want:=[]string{"踩過界","盲侠大律师"};if got:=doubanSearchAliases("踩过界",m);!reflect.DeepEqual(got,want){t.Fatal(got)}}
func TestGenericSeasonName(t *testing.T){for _,s:=range []string{"第 1 季","第一季","Season 2","Specials"}{if !genericSeasonName(s){t.Fatal(s)}};if genericSeasonName("盲侠大律师"){t.Fatal("作品名不得过滤")}}
