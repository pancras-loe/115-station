package api

import("strings";"regexp")
var genericSeasonLabel=regexp.MustCompile(`(?i)^(第\s*[0-9一二三四五六七八九十]+\s*季|season\s*\d+|specials?|特别篇|特别季)$`)
func genericSeasonName(s string)bool{return genericSeasonLabel.MatchString(strings.TrimSpace(s))}
func doubanSearchAliases(primary string,m *TmdbMedia)[]string{
 if m==nil{return nil};seen:=map[string]bool{strings.ToLower(strings.TrimSpace(primary)):true};out:=[]string{}
 for _,name:=range append([]string{m.Title,m.OriginalTitle},m.Names...){name=strings.TrimSpace(name);key:=strings.ToLower(name);if name==""||seen[key]||genericSeasonName(name)||!hasHan(name){continue};if strings.Contains(name,"之")&&strings.HasPrefix(name,primary+"之"){continue};seen[key]=true;out=append(out,name);if len(out)>=3{break}}
 return out
}
