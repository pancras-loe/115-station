package api

import(
 "encoding/json"
 "fmt"
 "io/fs"
 "log"
 "os"
 "path"
 "path/filepath"
 "strings"
 "time"
 "115-station/internal/model"
)

func managedRepairFile(p string)bool{switch strings.ToLower(filepath.Ext(p)){case ".strm",".nfo",".json",".jpg",".jpeg",".png",".webp",".srt",".ass",".ssa",".vtt":return true};return false}
// 先完成扫描，所有受影响文件移入同文件系统恢复区，不先清空整库。
func(h *Handler)prepareFullRepair(p fullParams,name string,videos,assets []remoteFile,complete bool)(string,map[string]bool,error){
 if !complete||name==""{return "",nil,fmt.Errorf("全量修复要求媒体库清单完整且本地根明确，未清理数据")}
 expected:=map[string]bool{}
 for _,f:=range videos{for _,v:=range strmRelCandidates(path.Join(f.Path,f.Name)){expected[v]=true}}
 for _,f:=range assets{expected[path.Join(f.Path,f.Name)]=true}
 root:=filepath.Clean(p.LocalPath);lib:=filepath.Join(root,filepath.FromSlash(name));rel,e:=filepath.Rel(root,lib);if e!=nil||rel=="."||rel==".."||strings.HasPrefix(rel,".."+string(filepath.Separator)){return "",nil,fmt.Errorf("无效媒体库修复范围")}
 backup:=filepath.Join(root,".sync-recovery",time.Now().Format("20060102-150405.000000000"),filepath.FromSlash(name))
 if e=os.MkdirAll(backup,0755);e!=nil{return "",nil,e}
 var rows []model.SyncedFile;if e=h.DB.Where("rel_path LIKE ? ESCAPE '\\'",likeEscape(name)+"/%").Find(&rows).Error;e!=nil{return "",nil,e}
 data,_:=json.MarshalIndent(rows,"","  ");if e=os.WriteFile(filepath.Join(backup,"ledger-backup.json"),data,0600);e!=nil{return "",nil,e}
 files,scanErr:=scanLocalTree(lib);if scanErr!=nil&&!os.IsNotExist(scanErr){return backup,nil,scanErr}
 snapshot,_:=json.Marshal(files);if e=os.WriteFile(filepath.Join(backup,"local-scan.json"),snapshot,0600);e!=nil{return backup,nil,e}
 log.Printf("[全量修复] 网盘清单与本地扫描完成：库=%s 视频=%d 附属=%d 本地文件=%d 本地并发=%d（无固定间隔）",name,len(videos),len(assets),len(files),localWorkerCount())
 if p.Rebuild{
  var jobs []func()error;for _,local:=range files{local:=local;if !managedRepairFile(local){continue};jobs=append(jobs,func()error{r,err:=filepath.Rel(lib,local);if err!=nil{return err};dst:=filepath.Join(backup,"files",r);if err=os.MkdirAll(filepath.Dir(dst),0755);err!=nil{return err};return os.Rename(local,dst)})};e=runLocalJobs(jobs)
  if e!=nil&&!os.IsNotExist(e){return backup,nil,e}
  // 同库重建，备份已写入；保留其他库、账号及配置。
  if e=h.DB.Where("rel_path LIKE ? ESCAPE '\\'",likeEscape(name)+"/%").Delete(&model.SyncedFile{}).Error;e!=nil{return backup,nil,e}
 }
 if !p.Rebuild{if e=archiveInvalidMetadata(lib,backup,files,expected,root);e!=nil{return backup,nil,e}}
 log.Printf("[全量修复] 恢复区：%s（重建=%v）",backup,p.Rebuild)
 return backup,expected,nil
}
func(h *Handler)finishFullRepair(p fullParams,name,backup string,expected map[string]bool)error{
 if backup==""{return nil};var rows []model.SyncedFile
 if e:=h.DB.Where("rel_path LIKE ? ESCAPE '\\'",likeEscape(name)+"/%").Find(&rows).Error;e!=nil{return e}
 known:=map[string]bool{};for _,r:=range rows{known[r.RelPath]=true}
 var previous []model.SyncedFile;if data,e:=os.ReadFile(filepath.Join(backup,"ledger-backup.json"));e==nil{if e=json.Unmarshal(data,&previous);e!=nil{return e};for _,r:=range previous{if !known[r.RelPath]&&!expected[r.RelPath]{rows=append(rows,r);known[r.RelPath]=true}}}else{return e}
 scanErr:=filepath.WalkDir(filepath.Join(p.LocalPath,filepath.FromSlash(name)),func(local string,d fs.DirEntry,e error)error{if e!=nil{return e};if d.Type()&os.ModeSymlink!=0{return fmt.Errorf("本地含符号链接，停止失效清理")};if !d.IsDir()&&strings.EqualFold(filepath.Ext(local),".strm"){rel,e:=filepath.Rel(p.LocalPath,local);if e!=nil{return e};rel=filepath.ToSlash(rel);if !known[rel]&&!expected[rel]{rows=append(rows,model.SyncedFile{RelPath:rel})}};return nil});if scanErr!=nil&&!os.IsNotExist(scanErr){return scanErr}
 staleDirs:=map[string]bool{};var removed []string
 var staleJobs []func()error;var archivedRows []model.SyncedFile
 for _,r:=range rows{if expected[r.RelPath]{continue};if strings.EqualFold(path.Ext(r.RelPath),".nfo")||strings.EqualFold(path.Ext(r.RelPath),".json"){keep:=false;for rel:=range expected{if strings.HasPrefix(rel,path.Dir(r.RelPath)+"/"){keep=true;break}};if keep{continue}};r:=r;archivedRows=append(archivedRows,r);local:=filepath.Join(p.LocalPath,filepath.FromSlash(r.RelPath));rel,e:=filepath.Rel(filepath.Join(p.LocalPath,filepath.FromSlash(name)),local);if e!=nil||rel==".."||strings.HasPrefix(rel,".."+string(filepath.Separator)){return fmt.Errorf("失效路径越界")}
  removed=append(removed,local);staleDirs[path.Dir(r.RelPath)]=true
  staleJobs=append(staleJobs,func()error{
  if st,e:=os.Lstat(local);e==nil{if !st.Mode().IsRegular(){return fmt.Errorf("失效产物不是普通文件: %s",local)};dst:=filepath.Join(backup,"stale",rel);if e=os.MkdirAll(filepath.Dir(dst),0755);e!=nil{return e};if e=os.Rename(local,dst);e!=nil{return e}}else if !os.IsNotExist(e){return e}
  return nil})
 }
 if e:=runLocalJobs(staleJobs);e!=nil{return e}
 for _,r:=range archivedRows{if r.ID!=0{if e:=h.DB.Where("id = ? AND rel_path = ?",r.ID,r.RelPath).Delete(&model.SyncedFile{}).Error;e!=nil{return e}}}
 for dir:=range staleDirs{live:=false;for rel:=range expected{if strings.HasPrefix(rel,dir+"/"){live=true;break}};if live{continue}
  id,_:=extractTmdbID(path.Base(dir));if id<=0&&!recordedDeletedTitle(dir){continue}
  local:=filepath.Join(p.LocalPath,filepath.FromSlash(dir));walkErr :=filepath.WalkDir(local,func(f string,d fs.DirEntry,e error)error{if e!=nil{return e};if d.IsDir()||!managedRepairFile(f){return nil};rel,_:=filepath.Rel(filepath.Join(p.LocalPath,filepath.FromSlash(name)),f);dst:=filepath.Join(backup,"stale",rel);if e=os.MkdirAll(filepath.Dir(dst),0755);e!=nil{return e};return os.Rename(f,dst)})
  if walkErr!=nil&&!os.IsNotExist(walkErr){return walkErr};var dirs []string;_ =filepath.WalkDir(local,func(f string,d fs.DirEntry,e error)error{if e==nil&&d.IsDir(){dirs=append(dirs,f)};return nil});for i:=len(dirs)-1;i>=0;i--{_ =os.Remove(dirs[i])}
 }
 if len(removed)>0{notifyEmbyPanDeleted(removed...)};invalidateLedgerTitles();log.Printf("[全量修复] 已归档失效产物 %d 条；有效NFO/JSON默认保留，恢复区 %s",len(removed),backup)
 return nil
}
