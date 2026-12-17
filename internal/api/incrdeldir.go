package api

import (
	"fmt"
	"log"
 "os"
	"path"
	"path/filepath"
	"strings"

	"115-station/internal/model"
)

// ==================== 增量同步：认不出位置的目录删除 ====================
//
// 网盘上删掉一个目录时，本地那棵树必须跟着消失。定位原位置有三条路
// （见 incr115.go 的 evDelete 分支）：路径缓存 → 115 回收站 → 事件父目录 cid。
// 三条全落空时，改造前只打一行「认不出它在哪」就静默跳过，本地 STRM 与台账一直留着，
// 海报墙继续显示一部已经不存在的剧。
//
// 这里补第四条路：按目录名在台账里定位标题目录，再做一次 115 反向确认。
//
// ⚠️ 反向确认是必须的，不能省。2026-10-17 现场：用户在「已存在 / 冗余」工作区里
// 清掉一份洗版旧目录，目录名与库里那部片完全一样（连 {tmdbid=…} 都相同），
// 删除事件没带可用的父目录，台账里同名的只有媒体库那一处 —— 当时按「台账里唯一就删」
// 处理，本地片目连同 Emby 条目一起删了三部。台账只记媒体库，工作区里的同名目录它看不见，
// 「台账里唯一」证明不了被删的就是库里那个。
//
// 区别在于：这次先问一句 115「这条路径现在还在不在」。还在 = 删的是别处那份同名目录，
// 不动；不在了 = 删的确实是它，可以清。

// locatedTitle 按名定位到的标题目录
type locatedTitle struct {
	rel string   // 本地相对路径（含库名前缀），就是要删的那棵树的根
	lib incrLib  // 它所在的媒体库（反向确认要从这个库的 cid 开始逐级往下走）
	rest string  // 库内相对路径，反向确认按它逐级查
}

// locateDeletedTitleDir 按目录名在台账里找唯一一个同名标题目录。
//
// 只要一命中就退出的判断（台账里唯一就删）已经被 2026-10-17 证明不够，
// 所以这里只负责「找出候选」，能不能删由 confirmPanTitleGone 说了算。
// 返回 ok=false 的三种情况都不报错：名字太泛命中多处、命中处不在已知媒体库下、
// 布局认不出标题目录 —— 都属于「我不确定」，不确定就不动。
func (h *Handler) locateDeletedTitleDir(name string, libs incrLibSet) (locatedTitle, bool) {
	name = strings.TrimSpace(name)
	if name == "" || h.DB == nil {
		return locatedTitle{}, false
	}
	// 按名字段精确匹配：不拼 LIKE 通配串，片名里的 _ / % 会扩大命中范围。
	// 用「前一段以 / 结尾、这一段后面跟着 /」两条件卡住整段相等
	var rows []model.SyncedFile
	if err := h.DB.Select("rel_path").
		Where(`rel_path LIKE ? ESCAPE '\' OR rel_path LIKE ? ESCAPE '\'`,
			"%/"+likeEscape(name)+"/%", "%/"+likeEscape(name)).
		Find(&rows).Error; err != nil {
		return locatedTitle{}, false
	}
    if len(rows)==0 {
        // 网盘重命名可能改变空格和TMDB标签写法；ID只用于找候选，删除仍须网盘反向确认。
        id,_:=extractTmdbID(name)
        if id>0{h.DB.Select("rel_path").Find(&rows);hits:=map[string]locatedTitle{}
            for _,row:=range rows{segs:=strings.Split(strings.Trim(filepath.ToSlash(row.RelPath),"/"),"/");for i,seg:=range segs{if i==len(segs)-1{break};sid,_:=extractTmdbID(seg);if sid!=id{continue};key:=strings.Join(segs[:i+1],"/");for _,l:=range libs{if l.name!=""&&strings.HasPrefix(key,l.name+"/")&&!loadLibCategoryLayout().isCollectionKey(key){hits[key]=locatedTitle{rel:key,lib:l,rest:strings.TrimPrefix(key,l.name+"/")}}};break}}
            if len(hits)==1{for _,t:=range hits{return t,true}}
        }
        return locatedTitle{},false
    }
	layout := loadLibCategoryLayout()
	hits := map[string]bool{}
	var candidates []string
	for _, r := range rows {
		rel := strings.Trim(filepath.ToSlash(r.RelPath), "/")
		segs := strings.Split(rel, "/")
		// 目录名必须整段相等，不能是「伟大的长征 第二季」这种前缀命中
		matched := false
		for _, s := range segs {
			if s == name {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		candidates = append(candidates, rel)
		key, _, _, _, ok := layout.titleOf(rel)
		if !ok {
			continue
		}
		// 定位结果必须就是「名字叫 name 的那个标题目录」本身。
		// 认出的 key 名字对不上（比如命中的是季目录、而剧名不同名）就放弃
		if path.Base(strings.Trim(key, "/")) != name {
			continue
		}
		hits[strings.Trim(key, "/")] = true
	}
	if len(hits) == 1 {
		for key := range hits {
			for _, l := range libs {
				if l.name == "" || key == l.name {
					continue
				}
				if strings.HasPrefix(key, l.name+"/") {
					return locatedTitle{rel: key, lib: l, rest: strings.TrimPrefix(key, l.name+"/")}, true
				}
			}
			log.Printf("[同步] ○ 按名定位到「%s」，但它不在任何已知媒体库目录下，跳过", key)
		}
		return locatedTitle{}, false
	}
	if len(hits) > 1 {
		log.Printf("[同步] ○ 网盘删除了目录「%s」，台账里同名的标题目录有 %d 个，按名定位不做（避免删错库）", name, len(hits))
		return locatedTitle{}, false
	}
	// 布局一个都没认出（分类规则没配到、或规则改过）：退到证据判断，
	// 从浅到深找第一个「名字对得上且有剧集证据」的目录
	for _, rel := range candidates {
		if t, ok := h.locateTitleDirByEvidence(rel, name, libs); ok {
			return t, true
		}
	}
	return locatedTitle{}, false
}

// locateTitleDirByEvidence 布局认不出片目时的回退：从 rel 往上逐级检查，
// 返回最浅的那一级「名字就是 name、且带剧集证据」的目录。
//
// 为什么不能直接取共同父目录：单条 rel 的共同父目录可能深到季目录甚至集目录
// （`剧/剧.S01E01/剧.S01E01.strm` 的父目录是 `剧.S01E01`），按它删只会删一集。
// 从浅往深扫、取第一个满足的，才能落在标题目录上。
func (h *Handler) locateTitleDirByEvidence(rel, name string, libs incrLibSet) (locatedTitle, bool) {
	layout := loadLibCategoryLayout()
	segs := strings.Split(strings.Trim(rel, "/"), "/")
	for _, l := range libs {
		if l.name == "" || !strings.HasPrefix(strings.Trim(rel, "/"), l.name+"/") {
			continue
		}
		libSegs := len(strings.Split(l.name, "/"))
		// 至少比库根深一层才可能是标题目录；最深不越过文件名
		for i := libSegs + 1; i < len(segs); i++ {
			cand := strings.Join(segs[:i], "/")
			if path.Base(cand) != name {
				continue // 只要「就是这个名字」的那一级
			}
			if deepDelIsCategoryDir(layout, cand) {
				continue // 分类目录 / 库根一律跳过
			}
			var rows []model.SyncedFile
			if err := h.DB.Select("rel_path").Where(`rel_path LIKE ? ESCAPE '\'`, likeEscape(cand)+"/%").Find(&rows).Error; err != nil {
				continue
			}
			if len(rows) > 0 && deepDelTitleEvidence(rows, name) {
				return locatedTitle{rel: cand, lib: l, rest: strings.TrimPrefix(cand, l.name+"/")}, true
			}
		}
	}
	return locatedTitle{}, false
}

// followByTitleName 增量同步删目录的第四条定位路径，返回清掉的本地路径（没清返回空）。
//
// 前三路（路径缓存 / 回收站 / 事件父目录 cid）全部落空时才轮到这里：
// 按目录名在台账里找唯一的同名标题目录，再向 115 反向确认这条路径确实已经不存在，才整树删。
//
// 任何一步「不确定」都静默返回空，交回调用方按原样记忽略 ——
// 多留一部已经不存在的剧，代价远小于删错一部还在的。
func (h *Handler) followByTitleName(d incrDeps, ev model.SyncEvent, libs incrLibSet, localRoot string) string {
 removed,_:=h.resolveMovedTitle(d,ev,libs,localRoot);return removed
}

// resolved=true 表示已确认处理完成，包含源仍在库内无需清理；false才应重试。
func (h *Handler) resolveMovedTitle(d incrDeps, ev model.SyncEvent, libs incrLibSet, localRoot string) (string,bool) {
	if ev.FileCat != "0" || strings.TrimSpace(ev.FileName) == "" {
		return "",false
	}
	t, ok := h.locateDeletedTitleDir(ev.FileName, libs)
    if !ok{
        // 台账可能已经清掉，仅从此目录ID对应的成功整理记录恢复精确旧落点。
        var rec model.OrganizeRecord
        if ev.FileID!=""&&h.DB.Where("target_cid = ? AND status = ?",ev.FileID,"success").Order("id DESC").First(&rec).Error==nil{
            for _,l:=range libs{var lib model.Library;if h.DB.First(&lib,rec.LibID).Error==nil&&lib.Cid==l.cid&&rec.TargetDir!=""{t=locatedTitle{rel:path.Join(l.name,rec.TargetDir),lib:l,rest:rec.TargetDir};ok=true;break}}
        }
    }
	if !ok {
        return "",h.confirmRetiredMove(d,ev,libs,localRoot)
	}
	gone, err := h.confirmPanTitleGone(d, t)
	if err != nil {
		log.Printf("[同步] ○ 按名定位到「%s」，但查不了它在 115 上还在不在（%v），本地不动", t.rel, err)
		return "",false
	}
	if !gone {
		// 网盘上这条路径还在 → 用户删的是别处一份同名目录（洗版 / 重新整理搬过去的旧目录），
		// 库里那部片好好的。这正是 2026-10-17 误删三部片的原因，必须停在这一步
		log.Printf("[同步] ○ 网盘删除了目录「%s」，台账里有一部同名的「%s」，但它在网盘上仍然存在，判断删的是别处同名目录，本地不动",
			ev.FileName, t.rel)
		return "",true
	}
    local:=filepath.Join(localRoot,filepath.FromSlash(t.rel))
    if _,e:=os.Lstat(local);os.IsNotExist(e){
        if e:=h.DB.Where("rel_path = ? OR rel_path LIKE ? ESCAPE '\\'",t.rel,likeEscape(t.rel)+"/%").Delete(&model.SyncedFile{}).Error;e!=nil{return "",false}
        log.Printf("[同步] ✓ 网盘旧路径与本地目录均已不存在，清除残留台账并完成事件: %s",t.rel)
        return local,true
    }
	removed, done := h.removeSyncedDir(localRoot, t.rel)
	if !done || removed == "" {
		return "",false
	}
	log.Printf("[同步] ✓ 按名定位并确认网盘已删除，清掉本地目录: %s", t.rel)
	return removed,true
}

// 无台账的历史移动：仅确认已知历史落点全部消失后结束，不删除任何文件。
func(h *Handler)confirmRetiredMove(d incrDeps,ev model.SyncEvent,libs incrLibSet,root string)bool{
 id,_:=extractTmdbID(ev.FileName);if id<=0{return false}
 var recs []model.OrganizeRecord;if h.DB.Where("tmdb_id = ? AND status IN ?",id,[]string{"success","exists"}).Find(&recs).Error!=nil||len(recs)==0{return false}
 checked:=false;seen:=map[string]bool{}
 for _,rec:=range recs{var lib model.Library;if h.DB.First(&lib,rec.LibID).Error!=nil||lib.Account!=ev.Account{return false}
  for _,l:=range libs{if l.cid!=lib.Cid||rec.TargetDir==""{continue};rel:=path.Join(l.name,rec.TargetDir);if seen[rel]{continue};seen[rel]=true
   if !strings.HasPrefix(rel,l.name+"/")||strings.Contains(rec.TargetDir,".."){return false}
   var count int64;if h.DB.Model(&model.SyncedFile{}).Where("rel_path = ? OR rel_path LIKE ? ESCAPE '\\'",rel,likeEscape(rel)+"/%").Count(&count).Error!=nil||count>0{return false}
   if _,e:=os.Lstat(filepath.Join(root,filepath.FromSlash(rel)));!os.IsNotExist(e){return false}
   gone,e:=h.confirmPanTitleGone(d,locatedTitle{rel:rel,lib:l,rest:rec.TargetDir});if e!=nil||!gone{return false};checked=true
  }
 }
 if checked{log.Printf("[同步] ✓ 历史移动已无待清理产物：%s，台账、本地目录及网盘历史落点均已确认不存在",ev.FileName)}
 return checked
}

// confirmPanTitleGone 反向确认：这条路径在 115 上确实已经不在了。
//
// 从库根 cid 开始按名字逐级往下找；某一级「列出来了、里面没有这个名字」就说明
// 从这一段起整条路径已经消失 → 返回 true。
//
// 中途任何一次「读不出来」（网络 / 风控 / 权限 / 没有句柄）都返回 error，调用方据此不动手。
// 这条分工必须严格：把「查不到」当成「已经删了」，就是 2026-10-17 误删三部片的判据。
func (h *Handler) confirmPanTitleGone(d incrDeps, t locatedTitle) (bool, error) {
	if t.lib.cid == "" || t.rest == "" {
		return false, fmt.Errorf("媒体库 %q 没有目录 id，无法反向确认", t.lib.name)
	}
	cur := t.lib.cid
	for _, seg := range strings.Split(t.rest, "/") {
		if seg == "" {
			continue
		}
		c, found, err := d.dirChildCid(cur, seg)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil // 列过了，这一段在网盘上确实没有了 → 整条路径已删
		}
		if c == "" {
			return false, fmt.Errorf("「%s」的 cid 为空，无法继续往下确认", seg)
		}
		cur = c
	}
	return false, nil // 一路找全了，目录还在
}
