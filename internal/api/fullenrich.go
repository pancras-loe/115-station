package api

import (
 "fmt"
 "encoding/json"
 "sort"
 "log"
 "115-station/internal/model"
)

// 全量任务内顺序执行补全；不等待同队列子任务，避免持锁等待造成死锁。
func (h *Handler) enrichAfterFull(job *model.TaskJob) (notes []string, partial bool) {
 defer forgetLocalTitles()
 forgetLocalTitles()
 ledger:=posterLedgerTitles(true)
 keys:=make([]string,0,len(ledger));targets:=[]personTarget{};seen:=map[string]bool{}
 for key,e:=range ledger{keys=append(keys,key);t:=personTarget{Kind:e.MediaType,TmdbID:e.TmdbID,Title:e.Title,Year:e.Year};if t.TmdbID>0&&(t.Kind=="movie"||t.Kind=="tv")&&!seen[t.key()]{seen[t.key()]=true;targets=append(targets,t)}}
 sort.Strings(keys)
 sort.Slice(targets,func(i,j int)bool{return targets[i].key()<targets[j].key()})
 if len(keys)==0{return []string{"元数据补全：无可处理片目"},false}
 stage:=func(name string,fn func()(jobOutcome,error)){
  if jobStopRequested(){notes=append(notes,name+"：已停止");return}
  setJobProgress(name,progressKeep,progressKeep,"");log.Printf("[全量补全] 开始：%s",name)
  out,err:=fn();if err!=nil{partial=true;notes=append(notes,name+"失败："+err.Error())}else{partial=partial||out.Partial||out.Canceled;notes=append(notes,name+"："+out.Message)}
  log.Printf("[全量补全] %s",notes[len(notes)-1])
 }
 opts:=loadScrapeCfg().opts();opts.Force=false;opts.Upload=false;opts.Probe=false
 stage("媒体元数据与演员素材补全",func()(jobOutcome,error){
  b:=*job;raw,err:=json.Marshal(jobParams{Local:&localScrapeParams{Keys:keys,Scrape:opts,FullSyncTail:true}});if err!=nil{return jobOutcome{},err};b.Params=string(raw)
  return execScrapeJob(h,&b)
 })
 if jobStopRequested(){return notes,true}
 if len(targets)>0{
  stage("演职员资料补全（中文化遵循配置）",func()(jobOutcome,error){r,err:=newPersonRunner(h);if err!=nil{return jobOutcome{},err};return execPersonTargets(r,job,targets)})
 }
 forgetLocalTitles();notes=append(notes,"VICETK海报墙：已清除旧缓存，下次读取最新数据")
 if jobStopRequested(){return notes,true}
 stage("Emby媒体库封面生成与推送",func()(jobOutcome,error){
  n,names,skipped,err:=h.runCoverGen();return jobOutcome{Message:fmt.Sprintf("更新%d个媒体库 %v；跳过 %v",n,names,skipped)},err
 })
 return notes,partial
}
