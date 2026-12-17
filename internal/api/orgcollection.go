package api

import (
 "encoding/json"
 "fmt"
 "log"
 "strings"
 "sync"
 "115-station/internal/model"
)

type organizeCollectionInfo struct { ID int `json:"id"`; Name string `json:"name"` }
var organizeCollectionCache sync.Map

func organizeCollectionCategory(category string,m *TmdbMedia)string{
 if m==nil||m.MediaType!="movie"||m.TmdbID<=0{return category}
 var cfg struct{CreateCollection bool `json:"create_collection"`};if json.Unmarshal([]byte(modelSettingValue("org-basic")),&cfg)!=nil||!cfg.CreateCollection{return category}
 var collection organizeCollectionInfo
 if cached,ok:=organizeCollectionCache.Load(m.TmdbID);ok{collection=cached.(organizeCollectionInfo)}else{
  tc,e:=loadTmdbClient();if e!=nil{return category};b,e:=tc.get(fmt.Sprintf("/movie/%d",m.TmdbID),nil);if e!=nil{log.Printf("[整理] 合集信息读取失败，沿用分类目录: %v",e);return category}
  var detail struct{Collection *organizeCollectionInfo `json:"belongs_to_collection"`};if json.Unmarshal(b,&detail)!=nil{return category};if detail.Collection!=nil{collection=*detail.Collection};organizeCollectionCache.Store(m.TmdbID,collection)
 }
 target:=appendOrganizeCollection(category,m.MediaType,collection)
 if target!=category{log.Printf("[整理] 创建合集：%s → %s（合集ID=%d）",m.Title,target,collection.ID)}else{log.Printf("[整理] 创建合集已开启：%s 无可用电影合集信息，沿用分类目录",m.Title)}
 return target
}
// 合集按媒体库和TMDB合集ID固定落点，续作类型不同也沿用首个落点。
func boundCollectionCategory(category string,m *TmdbMedia,libID uint)string{
 if m==nil{return category}
 target:=organizeCollectionCategory(category,m)
 if target==category||model.DB==nil{return target}
 cached,ok:=organizeCollectionCache.Load(m.TmdbID);if !ok{return target};collection:=cached.(organizeCollectionInfo)
 key:=fmt.Sprintf("org-collection-location-%d-%d",libID,collection.ID)
 var row model.Setting
 if model.DB.Where("key = ?",key).First(&row).Error==nil&&strings.TrimSpace(row.Value)!=""{return row.Value}
 // 已有成功合集落点才复用；不采用普通历史分类，避免把旧错误固化。
 var records []model.OrganizeRecord;model.DB.Where("lib_id = ? AND status = ?",libID,"success").Order("id ASC").Find(&records)
 for _,rec:=range records{if strings.HasSuffix(rec.Category,"/"+strings.Split(target,"/")[len(strings.Split(target,"/"))-1]){target=rec.Category;break}}
 model.DB.Create(&model.Setting{Key:key,Value:target})
 return target
}
func appendOrganizeCollection(category,kind string,c organizeCollectionInfo)string{
 if kind!="movie"||c.ID<=0||strings.TrimSpace(c.Name)==""{return category}
 name:=strings.TrimSpace(c.Name)
 for _,suffix:=range []string{"（系列）","(系列)"," Collection","系列"}{name=strings.TrimSpace(strings.TrimSuffix(name,suffix))}
 name=sanitizeName(name);if name==""||name=="."||name==".."{return category}
 return libSubPath(categoryDir(kind,category),name+"(系列)")
}
