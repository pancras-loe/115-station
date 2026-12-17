package api

import (
 "gorm.io/gorm"
 "fmt"
 "net/http"
 "strings"
 "115-station/internal/model"
 "github.com/gin-gonic/gin"
)

func canAssignRecordCategory(r *model.OrganizeRecord) bool {
 return r!=nil&&r.TmdbID>0&&(r.MediaType=="movie"||r.MediaType=="tv")&&r.Stage=="classify"&&(r.Status=="unrecognized"||r.Status=="failed")
}
func manualCategoryKey(id uint)string{return fmt.Sprintf("org-manual-category-%d",id)}
func assignedRecordCategory(r *model.OrganizeRecord)string{
 if !canAssignRecordCategory(r)||model.DB==nil{return ""};var s model.Setting
 if model.DB.Where("key = ?",manualCategoryKey(r.ID)).First(&s).Error!=nil{return ""};return s.Value
}
func (h *Handler) AssignRecordCategory(c *gin.Context){
 var rec model.OrganizeRecord;if h.DB.First(&rec,c.Param("id")).Error!=nil{c.JSON(404,gin.H{"error":"记录不存在"});return}
 if !canAssignRecordCategory(&rec){c.JSON(400,gin.H{"error":"仅已识别影片但未匹配分类的记录可指定分类"});return}
 var lib model.Library;if h.DB.First(&lib,rec.LibID).Error!=nil{c.JSON(400,gin.H{"error":"原媒体库不存在"});return}
 p,ok,e:=readSortingPolicy(h.DB,lib.SchemeID);if e!=nil||!ok{c.JSON(400,gin.H{"error":"请先为媒体库设置分类目录"});return}
 options:=[]map[string]string{};valid:=map[string]bool{}
 root:=strings.TrimSuffix(lib.Path,"/")
 for _,r:=range p.Rules{if !r.Enabled||r.TargetAccount!=lib.Account||(r.MediaType!="all"&&r.MediaType!=rec.MediaType)||!strings.HasPrefix(r.Dir,root+"/"){continue};rel:=strings.TrimPrefix(r.Dir,root+"/");if !valid[rel]{valid[rel]=true;options=append(options,map[string]string{"label":r.Name+" · "+rel,"value":rel})}}
 if c.Request.Method==http.MethodGet{c.JSON(200,gin.H{"options":options,"library":lib.Name});return}
 var req struct{Category string `json:"category"`};if c.ShouldBindJSON(&req)!=nil||!valid[req.Category]{c.JSON(400,gin.H{"error":"请选择原媒体库已配置的有效分类"});return}
 if e:=redoPrecheck(&rec);e!=nil{c.JSON(400,gin.H{"error":e.Error()});return}
 err:=h.DB.Transaction(func(tx *gorm.DB)error{var row model.Setting;tx.Where("key = ?",manualCategoryKey(rec.ID)).First(&row);row.Key=manualCategoryKey(rec.ID);row.Value=req.Category;return tx.Save(&row).Error})
 if err!=nil{c.JSON(500,gin.H{"error":"保存指定分类失败"});return}
 job,err:=h.enqueueRedo(&rec,pickReq{TmdbID:rec.TmdbID,MediaType:rec.MediaType});if err!=nil{c.JSON(500,gin.H{"error":err.Error()});return};h.queuedReply(c,job,"指定分类整理")
}
