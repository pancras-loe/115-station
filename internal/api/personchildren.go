package api

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strconv"
)

// 只复用相同人物ID的整剧中文数据，不向单集注入整剧演员或删除客串。
func localizeChildPeople(people []any, refs map[string]map[string]any, cfg personFillCfg) bool {
	changed := false
	for _, raw := range people {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if p["Type"] != "Actor" && p["Type"] != "GuestStar" {
			continue
		}
		id, _ := p["Id"].(string)
		ref := refs[id]
		if ref != nil {
			if name, ok := ref["Name"].(string); cfg.ZhName && ok && hasHan(name) && p["Name"] != name {
				p["Name"] = name
				changed = true
			}
			if role, ok := ref["Role"].(string); cfg.RoleTranslate && ok && vicetkRoleIsChinese(vicetkRoleContent(role, cfg.RolePrefix)) {
				old, _ := p["Role"].(string)
				// 单集已有不同中文角色（同演员分饰多角）保留，只补其前缀。
				if old != "" && !vicetkRoleIsChinese(vicetkRoleContent(old, cfg.RolePrefix)) {
					want := vicetkWithRolePrefix(role, cfg.RolePrefix)
					if p["Role"] != want {
						p["Role"] = want
						changed = true
					}
				}
			}
		}
		if role, ok := p["Role"].(string); cfg.RoleTranslate && ok && vicetkRoleIsChinese(vicetkRoleContent(role, cfg.RolePrefix)) {
			want := vicetkWithRolePrefix(role, cfg.RolePrefix)
			if role != want {
				p["Role"] = want
				changed = true
			}
		}
	}
	return changed
}

func (r *personRunner) syncSeriesChildren(t embyTitleItem) {
	if t.Type != "Series" || t.ID == "" || (!r.cfg.RoleTranslate && !r.cfg.ZhName) {
		return
	}
	var parent struct {
		Items []map[string]any `json:"Items"`
	}
	if err := embyGetJSONAny(r.base, r.key, "/Items", url.Values{"Ids": {t.ID}, "Fields": {"People"}}, &parent); err != nil || len(parent.Items) != 1 {
		return
	}
	refs := map[string]map[string]any{}
	if people, ok := parent.Items[0]["People"].([]any); ok {
		for _, raw := range people {
			if p, ok := raw.(map[string]any); ok {
				if id, ok := p["Id"].(string); ok && id != "" {
					refs[id] = p
				}
			}
		}
	}
	updated := 0
	for start := 0; ; {
		if personLane.stopRequested() || stopRequestedGlobal() {
			return
		}
		var page struct {
			Items []map[string]any `json:"Items"`
		}
		q := url.Values{"ParentId": {t.ID}, "Recursive": {"true"}, "IncludeItemTypes": {"Season,Episode"}, "StartIndex": {strconv.Itoa(start)}, "Limit": {"50"}, "Fields": {"People,ProviderIds,Overview,SortName,Path,Settings,Genres,Studios,Taglines,ProductionYear,PremiereDate,CommunityRating,OfficialRating,MediaStreams,MediaSources"}, "EnableUserData": {"false"}}
		if err := embyGetJSONAny(r.base, r.key, "/Items", q, &page); err != nil {
			log.Printf("[演职人员] 《%s》季集演员读取失败: %v", t.Name, err)
			return
		}
		// 单集独有客串先按原角色词条批量翻译，不借用主角身份。
		var needs []vicetkRoleNeed
		for _, item := range page.Items {
			people, _ := item["People"].([]any)
			for _, raw := range people {
				p, ok := raw.(map[string]any)
				if !ok || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
					continue
				}
				id, _ := p["Id"].(string)
				if ref := refs[id]; ref != nil {
					if role, _ := ref["Role"].(string); vicetkRoleIsChinese(vicetkRoleContent(role, r.cfg.RolePrefix)) {
						continue
					}
				}
				role, _ := p["Role"].(string)
				role = vicetkRoleContent(role, r.cfg.RolePrefix)
				if r.cfg.RoleTranslate && role != "" && !vicetkRoleIsChinese(role) {
					needs = append(needs, vicetkRoleNeed{TmdbID: embyPeopleTmdbID(p), Character: role})
				}
			}
		}
		zh := vicetkZhRolesFor(needs)
		for _, item := range page.Items {
			people, _ := item["People"].([]any)
            oldLen:=len(people)
            for _,raw:=range people{p,ok:=raw.(map[string]any);if !ok{continue};id,_:=p["Id"].(string);role,_:=p["Role"].(string);if role==""&&refs[id]!=nil{if refRole,ok:=refs[id]["Role"].(string);ok&&roleDisplayReady(refRole,r.cfg.RolePrefix){p["Role"]=refRole}}}
            if r.cfg.RoleTranslate{people=dropEmptyRolePeople(people)};people=limitEmbyCast(people,r.cfg.MaxCast);item["People"]=people
			changed := localizeChildPeople(people, refs, r.cfg)||len(people)!=oldLen
			for _, raw := range people {
				p, ok := raw.(map[string]any)
				if !ok || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
					continue
				}
				role, _ := p["Role"].(string)
				if translated := zh[vicetkRoleContent(role, r.cfg.RolePrefix)]; translated != "" {
					want := vicetkWithRolePrefix(translated, r.cfg.RolePrefix)
					if role != want {
						p["Role"] = want
						changed = true
					}
				}
			}
			if !changed {
				continue
			}
			id, _ := item["Id"].(string)
			if id == "" {
				continue
			}
			body, err := json.Marshal(item)
			if err != nil {
				continue
			}
			resp, err := embyRequest(http.MethodPost, r.base, r.key, "/Items/"+url.PathEscape(id), nil, body)
			if err != nil {
				log.Printf("[演职人员] 《%s》季集角色写入失败: %v", t.Name, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				updated++
			} else {
				log.Printf("[演职人员] 《%s》季集角色写入 HTTP %d", t.Name, resp.StatusCode)
			}
		}
		if len(page.Items) < 50 {
			break
		}
		start += len(page.Items)
	}
	if updated > 0 {
		log.Printf("[演职人员] 《%s》已同步 %d 个季/集演员中文名及角色前缀", t.Name, updated)
	}
}
