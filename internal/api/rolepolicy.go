package api

import "strings"

// 仅保留明确的大写英文缩写，不将普通英文姓名视作已中文化。
func roleAbbreviation(role string) bool {
 role=strings.TrimSpace(role)
 if len(role)<2||len(role)>5{return false}
 for _,r:=range role{if r<'A'||r>'Z'{return false}}
 return true
}
func roleDisplayReady(role,prefix string)bool{
 content:=vicetkRoleContent(role,prefix)
 return vicetkRoleIsChinese(content)||roleAbbreviation(content)
}

// 完成来源合并之后再排除空角色，只去掉演员引用，不删除人物实体。
func dropEmptyRolePeople(people []any)[]any{
 out:=make([]any,0,len(people))
 for _,raw:=range people{p,ok:=raw.(map[string]any);if ok&&(p["Type"]=="Actor"||p["Type"]=="GuestStar"){role,_:=p["Role"].(string);if strings.TrimSpace(role)==""{continue}};out=append(out,raw)}
 return out
}
func dropEmptyRoleNFO(src string)string{
 return reNFOActor.ReplaceAllStringFunc(src,func(block string)string{
  typ:="Actor";if m:=reNFOActorType.FindStringSubmatch(block);m!=nil&&strings.TrimSpace(m[1])!=""{typ=strings.TrimSpace(m[1])}
  if typ!="Actor"&&typ!="GuestStar"{return block}
  role:=reNFOActorRole.FindStringSubmatch(block);if role==nil||strings.TrimSpace(role[1])==""{return ""};return block
 })
}
