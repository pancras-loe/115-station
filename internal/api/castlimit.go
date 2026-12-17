package api

import("strings")

// Actor和GuestStar共同占演员名额；导演、编剧等原样保留。0沿用不限量语义。
// 完成过滤只用已返回的Emby字段和本地标记，禁止调用会搜索豆瓣的candidates。
func (r *personRunner) hasLocalPersonGap(t embyTitleItem)bool{
 n:=0;for _,p:=range t.People{if p.Type=="Actor"||p.Type=="GuestStar"{n++;if r.cfg.MaxCast>0&&n>r.cfg.MaxCast{continue}};if r.cfg.personTypeWanted(p.Type)&&!r.skip[p.ID]&&!r.done[p.ID]&&r.needsListed(p){return true}}
 return false
}
func castOverLimit(people []embyPersonRef,limit int)bool{if limit<=0{return false};n:=0;for _,p:=range people{if p.Type=="Actor"||p.Type=="GuestStar"{n++}};return n>limit}
func limitEmbyCast(people []any,limit int)[]any{
 if limit<=0{return people};out:=make([]any,0,len(people));n:=0
 for _,raw:=range people{p,ok:=raw.(map[string]any);if ok&&(p["Type"]=="Actor"||p["Type"]=="GuestStar"){n++;if n>limit{continue}};out=append(out,raw)};return out
}
func limitNFOCast(src string,limit int)string{
 if limit<=0{return src};n:=0
 return reNFOActor.ReplaceAllStringFunc(src,func(block string)string{
  typ:="Actor";if m:=reNFOActorType.FindStringSubmatch(block);m!=nil&&strings.TrimSpace(m[1])!=""{typ=strings.TrimSpace(m[1])};if typ!="Actor"&&typ!="GuestStar"{return block};n++;if n>limit{return ""};return block
 })
}
