package api

import (
 "fmt"
 "log"
 "time"
 "io/fs"
 "net/url"
 "os"
 "path/filepath"
 "strconv"
 "strings"
)

func confirmedIngestNotifications(items []mediaNotifEntry)[]mediaNotifEntry{
 cfg,ok:=loadEmbyRefreshCfg();var actual []string;var err error
 if ok&&cfg.enabled(){actual,err=notificationEmbyPaths(cfg)}else{err=fmt.Errorf("Emby未配置或未启用，无法确认入库")}
 var ready,pending []mediaNotifEntry
 for _,e:=range items{why:=err;if why==nil{why=verifyIngestNotification(e,cfg,actual)};if why==nil{ready=append(ready,e);continue};e.VerifyAttempts++;log.Printf("[通知] 入库成功待确认 %s（第%d次）: %v",e.Title,e.VerifyAttempts,why);if e.VerifyAttempts<20{pending=append(pending,e)}else{log.Printf("[通知] 入库确认超时：%s，不发送成功通知",e.Title)}}
 if len(pending)>0{mediaNotif.mu.Lock();mediaNotif.items=append(mediaNotif.items,pending...);if mediaNotif.timer==nil{mediaNotif.timer=time.AfterFunc(30*time.Second,FlushMediaNotif)};mediaNotif.mu.Unlock()}
 return ready
}

// 查询失败与无条目严格区分；分页完整读取后才能证明删除完成。
func notificationEmbyPaths(cfg embyRefreshCfg)([]string,error){
 var paths []string
 for start:=0;start<50000;start+=500{
  var page struct{Items []struct{Path string `json:"Path"`} `json:"Items"`;Total *int `json:"TotalRecordCount"`}
  if e:=embyGetJSONAny(cfg.ServerURL,cfg.APIKey,"/Items",url.Values{"Recursive":{"true"},"Fields":{"Path"},"StartIndex":{strconv.Itoa(start)},"Limit":{"500"}},&page);e!=nil{return nil,fmt.Errorf("Emby状态回查失败: %w",e)}
  for _,i:=range page.Items{if i.Path!=""{paths=append(paths,embyDelKey(i.Path))}}
  if len(page.Items)==0||(page.Total!=nil&&start+len(page.Items)>=*page.Total){return paths,nil}
 }
 return nil,fmt.Errorf("Emby状态回查超过分页上限，不能确认完成")
}
func verifyDeleteNotification(c deleteCard)error{
 if e:=verifyLocalDeleteGone(localMediaRoot(),c.LocalDeletePath);e!=nil{return e}
 cfg,ok:=loadEmbyRefreshCfg();if !ok||!cfg.enabled(){return fmt.Errorf("Emby未配置，无法确认清理完成")}
 actual,e:=notificationEmbyPaths(cfg);if e!=nil{return e}
 expected:=embyPathOf(cfg,c.LocalDeletePath);if expected==""{return fmt.Errorf("删除路径无法映射到Emby")}
 if notificationPathState(expected,actual,c.LocalDeleteDir){return fmt.Errorf("本地已清理，但Emby仍有对应条目: %s",expected)}
 return nil
}
func notificationLocalMedia(local string)bool{
 st,e:=os.Stat(local);if e!=nil{return false}
 valid:=func(p string)bool{st,e:=os.Stat(p);if e!=nil||!st.Mode().IsRegular()||st.Size()==0{return false};return strings.EqualFold(filepath.Ext(p),".strm")||isVideoName(p)}
 if !st.IsDir(){return valid(local)}
 found:=false
 _=filepath.WalkDir(local,func(p string,d fs.DirEntry,e error)error{if e!=nil{return e};if !d.IsDir()&&valid(p){found=true;return fs.SkipAll};return nil})
 return found
}
func notificationPathState(expected string,actual []string,descendants bool)bool{
 key:=embyDelKey(expected);if key==""{return false}
 for _,p:=range actual{if p==key||(descendants&&strings.HasPrefix(p,key+"/")){return true}}
 return false
}
func verifyIngestNotification(e mediaNotifEntry,cfg embyRefreshCfg,actual []string)error{
 if len(e.Paths)==0{return fmt.Errorf("缺少本地同步产物路径")}
 for _,p:=range e.Paths{
  rel,err:=filepath.Rel(localMediaRoot(),p);if err!=nil||rel=="."||rel==".."||strings.HasPrefix(rel,".."+string(filepath.Separator)){return fmt.Errorf("本地路径不在媒体根内: %s",p)}
  if !notificationLocalMedia(p){return fmt.Errorf("本地媒体产物缺失或无效: %s",p)}
  st,_:=os.Stat(p);if !notificationPathState(embyPathOf(cfg,p),actual,st!=nil&&st.IsDir()){return fmt.Errorf("Emby尚未识别对应路径: %s",p)}
 }
 return nil
}
