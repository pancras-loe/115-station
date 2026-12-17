package api

import("context";"os";"strings";"time";"log")

func localProbeEligible(cfg embyRefreshCfg,it embyExtractItem)bool{
 sources:=it.probeSources(cfg.PathMapping);if len(sources)==0{return false}
 for _,src:=range sources{if strings.Contains(src.Path,"://")||strings.EqualFold(pathExt(src.Path),".strm"){return false};local:=embyPathToLocal(cfg.PathMapping,src.Path);st,e:=os.Stat(local);if e!=nil||!st.Mode().IsRegular()||!isVideoName(local){return false}}
 return true
}
func probeLocalItems(cfg embyRefreshCfg,items []embyExtractItem,jobs []uint,manual,auto bool){
 err:=runPipelineBatch(context.Background(),len(items),4,func(i int)error{
  it:=items[i];if stopRequestedGlobal()||(!auto&&len(jobs)>0&&embyExtractAllCanceled(jobs)){probeReportCanceled(jobs,1);return nil}
  unlock:=lockMediaPath("probe:"+it.ID);defer unlock()
  if ok,_:=embyExtractClaim(it.ID,it.label(),time.Now(),manual);!ok{probeReportItem(jobs,probeHeldItem(it));return nil}
  ok,msg:=true,""
  for _,src:=range it.probeSources(cfg.PathMapping){one,why,_:=embyExtractOne(cfg,it,src);if !one{ok=false;msg=joinProbeErr(msg,why)}}
  embyExtractSettle(it.ID,ok,msg);if ok{probeReportOK(jobs)}else{entry:=probeHeldItem(it);entry.Kind=probeItemFailed;probeReportItem(jobs,entry)};return nil
 });if err!=nil{log.Printf("[本地探测] 批量处理失败: %v",err)}
}
