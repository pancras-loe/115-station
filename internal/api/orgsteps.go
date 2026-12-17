package api
import("encoding/json";"115-station/internal/model")
// 未配置的步骤默认开启，兼容既有任务。只控制自动整理，不改变独立同步等任务。
func orgStepEnabled(key string)bool{
 if key!="wash"&&key!="rename"{return true}
 if model.DB==nil{return true};raw:=settingValueCompat("org-steps");if raw==""{return true};var flags map[string]bool;if json.Unmarshal([]byte(raw),&flags)!=nil{return true};v,ok:=flags[key];return !ok||v
}
