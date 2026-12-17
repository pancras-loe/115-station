package api
import("testing";"errors")
func TestOrganizePresyncMustFinish(t *testing.T){
 if organizePresyncResult(&incrSummary{Consumed:true},nil)!=nil{t.Fatal("同步完成应继续整理")}
 for _,s:=range []*incrSummary{nil,{}, {Consumed:true,PendingLeft:1},{Consumed:true,Interrupted:true}}{if organizePresyncResult(s,nil)==nil{t.Fatal("未完成不能开始搬移",s)}}
 if organizePresyncResult(&incrSummary{Consumed:true},errors.New("network"))==nil{t.Fatal("同步失败必须暂停整理")}
}
