package api

import("fmt";"log")

func organizePresyncResult(sum *incrSummary,err error)error{
 if err!=nil{return fmt.Errorf("整理前增量同步失败，未开始整理: %w",err)}
 if sum==nil{return fmt.Errorf("整理前增量同步未返回结果，未开始整理")}
 if sum.Interrupted||!sum.Consumed||sum.PendingLeft>0{return fmt.Errorf("整理前增量同步尚未完成（剩余待处理 %d 条），本轮暂停整理",sum.PendingLeft)}
 return nil
}
func(h *Handler)syncBeforeOrganize()error{
 cloud:=false;for _,l:=range loadLibraries(){if !vicetkIsLocalLib(l){cloud=true;break}};if !cloud{return nil}
 log.Printf("[整理] ▶ 前置增量同步：先处理媒体库移出、删除及改名，再进行整理")
 sum,err:=h.executeIncrementalSync(h.incrParamsFromConfig());if e:=organizePresyncResult(sum,err);e!=nil{return e}
 log.Printf("[整理] ✓ 前置增量同步完成，开始整理待整理目录")
 return nil
}
