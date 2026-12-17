package api
import("testing";"115-station/internal/model";"github.com/gin-gonic/gin";"net/http/httptest";"strings";"fmt")
func TestManualCategoryEndpointRestrictions(t *testing.T){
 newTestDB(t,"manual-category.db");lib:=model.Library{Name:"ESrtm",Cid:"root",Path:"/ESrtm",SchemeID:7};model.DB.Create(&lib)
 saveSortingPolicy(model.DB,7,sortingPolicy{Rules:[]sortingRule{{Name:"奇幻",Enabled:true,MediaType:"movie",Dir:"/ESrtm/电影/科幻-奇幻",TargetCID:"fantasy"},{Name:"外部",Enabled:true,MediaType:"movie",Dir:"/其他目录",TargetCID:"outside"}}})
 rec:=model.OrganizeRecord{LibID:lib.ID,TmdbID:522921,MediaType:"movie",Stage:"classify",Status:"unrecognized"};model.DB.Create(&rec)
 h:=&Handler{DB:model.DB};router:=gin.New();router.GET("/records/:id/category",h.AssignRecordCategory);router.POST("/records/:id/category",h.AssignRecordCategory)
 call:=func(method,body string)*httptest.ResponseRecorder{w:=httptest.NewRecorder();req:=httptest.NewRequest(method,fmt.Sprintf("/records/%d/category",rec.ID),strings.NewReader(body));req.Header.Set("Content-Type","application/json");router.ServeHTTP(w,req);return w}
 w:=call("GET","");if w.Code!=200||!strings.Contains(w.Body.String(),"电影/科幻-奇幻")||strings.Contains(w.Body.String(),"其他目录"){t.Fatal(w.Code,w.Body.String())}
 if w=call("POST",`{"category":"../外部"}`);w.Code!=400{t.Fatal("非法分类必须拒绝",w.Code)}
 model.DB.Model(&rec).Update("status","success");if w=call("GET","");w.Code!=400{t.Fatal("已入库不能指定",w.Code)}
}

func TestManualCategoryEligibility(t *testing.T){
 for _,s:=range []string{"failed","unrecognized"}{r:=&model.OrganizeRecord{TmdbID:522921,MediaType:"movie",Stage:"classify",Status:s};if !canAssignRecordCategory(r){t.Fatal("分类未匹配必须允许指定")};r.Stage="recognize";if canAssignRecordCategory(r){t.Fatal("识别失败不允许指定分类")}}
 for _,r:=range []*model.OrganizeRecord{nil,{TmdbID:1,MediaType:"movie",Stage:"classify",Status:"success"},{MediaType:"movie",Stage:"classify",Status:"unrecognized"}}{if canAssignRecordCategory(r){t.Fatal("不适用记录必须拒绝")}}
}
