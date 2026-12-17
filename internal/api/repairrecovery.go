package api

import (
 "bytes"
 "encoding/json"
 "encoding/xml"
 "fmt"
 "io"
 "os"
 "path/filepath"
 "strings"
 "115-station/internal/model"
 "gorm.io/gorm"
 "gorm.io/gorm/clause"
)

func validRepairMetadata(name string,data []byte)bool{
 data=bytes.TrimSpace(bytes.TrimPrefix(data,[]byte{0xef,0xbb,0xbf}));if len(data)==0{return false}
 switch strings.ToLower(filepath.Ext(name)){
 case ".json":return json.Valid(data)
 case ".nfo":
  decoder:=xml.NewDecoder(bytes.NewReader(data));depth,roots:=0,0
  for{token,e:=decoder.Token();if e==io.EOF{return roots==1&&depth==0};if e!=nil{return false};switch t:=token.(type){case xml.StartElement:if depth==0{roots++};depth++;case xml.EndElement:depth--;case xml.CharData:if depth==0&&len(bytes.TrimSpace(t))>0{return false}}}
 }
 return true
}
func validateExpectedMetadata(root string,expected map[string]bool)error{
 var jobs []func()error
 for rel:=range expected{rel:=rel;ext:=strings.ToLower(filepath.Ext(rel));if ext!=".nfo"&&ext!=".json"{continue};jobs=append(jobs,func()error{file,e:=repairScopedPath(root,rel);if e!=nil{return e};data,e:=os.ReadFile(file);if e!=nil{return e};if !validRepairMetadata(file,data){return fmt.Errorf("同步后的元数据无效: %s",rel)};return nil})}
 return runLocalJobs(jobs)
}
func repairScopedPath(root,rel string)(string,error){
 if rel==""||filepath.IsAbs(rel){return "",fmt.Errorf("恢复路径无效: %s",rel)}
 local:=filepath.Join(root,filepath.FromSlash(rel));r,e:=filepath.Rel(root,local);if e!=nil||r=="."||r==".."||strings.HasPrefix(r,".."+string(filepath.Separator)){return "",fmt.Errorf("恢复路径越界: %s",rel)}
 return local,nil
}
// 仅归档网盘上有可重新下载来源的无效元数据，无来源的保留并记录。
func archiveInvalidMetadata(lib,backup string,files []string,expected map[string]bool,root string)error{
 var jobs []func()error
 for _,file:=range files{file:=file;ext:=strings.ToLower(filepath.Ext(file));if ext!=".nfo"&&ext!=".json"{continue};rel,e:=filepath.Rel(root,file);if e!=nil{return e};if !expected[filepath.ToSlash(rel)]{continue}
  jobs=append(jobs,func()error{unlock:=lockMediaPath(file);defer unlock();data,e:=os.ReadFile(file);if e!=nil{return e};if validRepairMetadata(file,data){return nil};rel,e:=filepath.Rel(lib,file);if e!=nil{return e};dst,e:=repairScopedPath(filepath.Join(backup,"invalid"),rel);if e!=nil{return e};if e=os.MkdirAll(filepath.Dir(dst),0755);e!=nil{return e};return os.Rename(file,dst)})
 }
 return runLocalJobs(jobs)
}
// 失败恢复不消耗备份：原件复制回原路径，备份与新产物均留存供核对。
func(h *Handler)rollbackFullRepair(p fullParams,name,backup string)error{
 if backup==""{return nil}
 var rows []model.SyncedFile;data,e:=os.ReadFile(filepath.Join(backup,"ledger-backup.json"));if e!=nil{return e};if e=json.Unmarshal(data,&rows);e!=nil{return e}
 lib:=filepath.Join(p.LocalPath,filepath.FromSlash(name))
 // 原扫描快照外的新产物先撤回到恢复区，避免原台账恢复后留下新文件。
 var originals []string;snapshot,e:=os.ReadFile(filepath.Join(backup,"local-scan.json"));if e!=nil{return e};if e=json.Unmarshal(snapshot,&originals);e!=nil{return e};had:=map[string]bool{};for _,f:=range originals{had[filepath.Clean(f)]=true}
 current,e:=scanLocalTree(lib);if e!=nil&&!os.IsNotExist(e){return e};for _,f:=range current{if had[filepath.Clean(f)]||!managedRepairFile(f){continue};rel,e:=filepath.Rel(lib,f);if e!=nil{return e};dst,e:=repairScopedPath(filepath.Join(backup,"failed-output"),rel);if e!=nil{return e};if e=os.MkdirAll(filepath.Dir(dst),0755);e!=nil{return e};if e=os.Rename(f,dst);e!=nil{return e}}
 for _,group:=range []string{"files","invalid","stale"}{base:=filepath.Join(backup,group);files,e:=scanLocalTree(base);if os.IsNotExist(e){continue};if e!=nil{return e};var jobs []func()error
  for _,src:=range files{src:=src;rel,e:=filepath.Rel(base,src);if e!=nil{return e};dst,e:=repairScopedPath(lib,rel);if e!=nil{return e};jobs=append(jobs,func()error{unlock:=lockMediaPath(dst);defer unlock();data,e:=os.ReadFile(src);if e!=nil{return e};if e=os.MkdirAll(filepath.Dir(dst),0755);e!=nil{return e};if old,e:=os.ReadFile(dst);e==nil{saved:=filepath.Join(backup,"failed-output",rel);if e=os.MkdirAll(filepath.Dir(saved),0755);e!=nil{return e};if e=os.WriteFile(saved,old,0600);e!=nil{return e}}else if !os.IsNotExist(e){return e};return writeFileAtomic(dst,data)})}
  if e=runLocalJobs(jobs);e!=nil{return e}
 }
 e=h.DB.Transaction(func(tx *gorm.DB)error{if e:=tx.Where("rel_path LIKE ? ESCAPE '\\'",likeEscape(name)+"/%").Delete(&model.SyncedFile{}).Error;e!=nil{return e};for i:=range rows{rows[i].ID=0};if len(rows)==0{return nil};return tx.Clauses(clause.OnConflict{Columns:[]clause.Column{{Name:"file_id"}},DoNothing:true}).CreateInBatches(&rows,200).Error})
 if e!=nil{return e};invalidateLedgerTitles();return os.WriteFile(filepath.Join(backup,"rollback-complete"),[]byte("Original files and ledger restored; backups retained.\n"),0600)
}
