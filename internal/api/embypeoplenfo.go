package api

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"115-station/internal/model"
)

// ==================== 演职人员补全 → 本地 NFO ====================
//
// 补全只改 Emby 的数据库（人物头像在 Emby 自己的元数据目录，中文名是条目字段），本地 NFO 一直是刮削当时的样子。
// 直接读媒体目录的播放器（Kodi 一系、VidHub、Fileball 等）看的是 NFO：Emby 里中文名带头像，
// 那边是英文名（刮削在补全之前，中文名还没进缓存），头像只是一个 TMDB 链接（国内常连不上）。
// 2026-10-13 用户反馈「第三方软件打开和 Emby 不一致，缺图非常多」。
//
// 所以每部片目补完后顺手对齐这一部的 NFO（电影：STRM 同名 .nfo；剧集：tvshow.nfo）：
//  1. <actor> 的 <name>、<director>、<credits> 换成缓存里的中文名。演员按 <tmdbid> 认；
//     老 NFO 没有 tmdbid 的、以及导演 / 编剧，只用这一轮手上已有的数据认（本轮改名的对照、
//     本轮已经取过的片目演职员表），不为此多发 TMDB 请求 —— 定时任务每次扫全库，一部一次就是几千次
//  2. 演员头像存成 .actors/<名字>.jpg（Kodi 的约定，tinyMediaManager 同款），优先取 Emby 里那张
//     （与 Emby 显示的一致，也不用连 TMDB），Emby 没有再从 TMDB 拉。已有的不重下。
//     <thumb> 的 TMDB 链接保留：Kodi 先找 .actors，连得上 TMDB 的播放器照样能用链接
//
// 只改这三处的文本，NFO 其余内容原样不动（可能是 Emby 或用户改过的）。不碰：
//   - 刮削方式为 Emby：本站一样元数据都不写（scrapeprovider.go）
//   - 网盘镜像的 NFO（台账里有）：那是 115 上的文件同步下来的，本地改了与网盘就是两份
//   - 媒体库目录外的路径（路径映射没对上时 Emby 给的路径原样返回，不能拿去写）
// 改写之前已经由监控上传传过网盘的 NFO，改写后记成「已上传」：115 允许同名文件并存，再传一次网盘上就是两份。

// personNFOImageBudget 一次任务最多下载多少张演员头像。第一次跑时全库每部片都没有 .actors，
// 不设上限一次任务就是几万张图；没下的下次扫到再补
const personNFOImageBudget = 2000

// personNFOStat 这一轮同步本地 NFO 的计数
type personNFOStat struct {
	NFOs   int // 改写的 NFO
    EmbyChanges []string // 每部电影Emby演员表实际变更
	Images int // 新存的演员头像
}

var (
	reNFOActor      = regexp.MustCompile(`(?s)<actor>.*?</actor>`)
	reNFOActorName  = regexp.MustCompile(`(?s)<name>(.*?)</name>`)
	reNFOActorID    = regexp.MustCompile(`<tmdbid>\s*(\d+)\s*</tmdbid>`)
	reNFOActorType  = regexp.MustCompile(`(?s)<type>(.*?)</type>`)
	reNFOActorThumb = regexp.MustCompile(`(?s)<thumb[^>]*>(.*?)</thumb>`)
	reNFOActorRole  = regexp.MustCompile(`(?s)<role>(.*?)</role>`)
	reNFOCrew       = regexp.MustCompile(`(?s)<(director|credits)>(.*?)</(?:director|credits)>`)
)

// nfoPerson NFO 里的一位演员（改名之后）
type nfoPerson struct {
	Name   string // 改写后的名字
	Orig   string // NFO 里原来的名字
	TmdbID int
	Thumb  string
}

// nfoNamer 给 NFO 里的一个人定新名字：返回空 = 不改。typ：Actor / Director / Writer
type nfoNamer func(tmdbID int, name, typ string) string

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// rewriteNFOPeople 换掉 NFO 里演员、导演、编剧的名字（纯函数）。返回新文本与演员列表（按 NFO 里的顺序）
//
// VICETK（2026-12-02）：actor 块里的英文 <role>（角色名）也一并换中文——
// roleZh 按人物 TmdbID + 角色原文查 vicetk_role_meta 缓存，未命中的批量送 AI
// （复用 roletranslate.go 的 vicetkZhRolesFor，含退避与缓存写入）。
// 「演职中文化」按钮此前只换演员名不换角色名，Emby 里角色仍是英文的根因就在这。
func rewriteNFOPeople(src string, namer nfoNamer) (string, []nfoPerson) {
	return rewriteNFOPeopleRole(src, namer, nil)
}

// roleZhLookup 角色名查询：tmdbID + 原文 → 中文（空 = 不改）。由调用方注入缓存/AI 实现
type roleZhLookup func(tmdbID int, character string) string

// rewriteNFOPeopleRole rewriteNFOPeople 的完整版：roleZh 非空时角色名也中文化
func rewriteNFOPeopleRole(src string, namer nfoNamer, roleZh roleZhLookup) (string, []nfoPerson) {
	var actors []nfoPerson
	out := reNFOActor.ReplaceAllStringFunc(src, func(block string) string {
		m := reNFOActorName.FindStringSubmatchIndex(block)
		if m == nil {
			return block
		}
		orig := strings.TrimSpace(html.UnescapeString(block[m[2]:m[3]]))
		p := nfoPerson{Name: orig, Orig: orig}
		if id := reNFOActorID.FindStringSubmatch(block); id != nil {
			p.TmdbID, _ = strconv.Atoi(id[1])
		}
		if th := reNFOActorThumb.FindStringSubmatch(block); th != nil {
			p.Thumb = strings.TrimSpace(html.UnescapeString(th[1]))
		}
		typ := "Actor"
		if ty := reNFOActorType.FindStringSubmatch(block); ty != nil && strings.TrimSpace(ty[1]) != "" {
			typ = strings.TrimSpace(ty[1])
		}
		// NFO 的 <actor> 里本站只写演员；别的工具写进来的导演之类不进 .actors，名字照样换
		if n := namer(p.TmdbID, orig, typ); n != "" && n != orig {
			p.Name = n
			block = block[:m[2]] + xmlText(n) + block[m[3]:]
		}
		// VICETK：角色名（<role>）也换中文——英文角色名在 Emby 里全程英文的根因
		if roleZh != nil && (typ == "Actor" || typ == "GuestStar") {
			if rm := reNFOActorRole.FindStringSubmatchIndex(block); rm != nil {
				roleOrig := strings.TrimSpace(html.UnescapeString(block[rm[2]:rm[3]]))
				if roleOrig != "" {
					if zh := roleZh(p.TmdbID, roleOrig); zh != "" && zh != roleOrig {
						block = block[:rm[2]] + xmlText(zh) + block[rm[3]:]
					}
				}
			}
		}
		if orig != "" && (typ == "Actor" || typ == "GuestStar") {
			actors = append(actors, p)
		}
		return block
	})
	out = reNFOCrew.ReplaceAllStringFunc(out, func(s string) string {
		m := reNFOCrew.FindStringSubmatch(s)
		orig := strings.TrimSpace(html.UnescapeString(m[2]))
		typ := "Director"
		if m[1] == "credits" {
			typ = "Writer"
		}
		n := namer(0, orig, typ)
		if n == "" || n == orig {
			return s
		}
		return "<" + m[1] + ">" + xmlText(n) + "</" + m[1] + ">"
	})
	return out, actors
}

// actorImageName .actors 下的文件名：Kodi 的规则是名字里的空格换成下划线、去掉文件名非法字符
func actorImageName(name string) string {
	n := strings.ReplaceAll(strings.TrimSpace(name), " ", "_")
	n = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`\/:*?"<>|`, r) {
			return -1
		}
		return r
	}, n)
	n = strings.Trim(n, ". ")
	if n == "" {
		return ""
	}
	return n + ".jpg"
}

// tmdbProfileFromThumb NFO <thumb> 里的 TMDB 链接 → 图片路径（/xxx.jpg）；不是 TMDB 形态的返回空
func tmdbProfileFromThumb(thumb string) string {
	i := strings.Index(thumb, "/t/p/")
	if i < 0 {
		return ""
	}
	rest := thumb[i+len("/t/p/"):] // h632/xxx.jpg
	j := strings.Index(rest, "/")
	if j < 0 || j == len(rest)-1 {
		return ""
	}
	return rest[j:]
}

// embyPersonImage Emby 里人物的头像（转成 jpg）
func embyPersonImage(base, key, pid string) ([]byte, error) {
	resp, err := embyRequest(http.MethodGet, base, key, "/Items/"+url.PathEscape(pid)+"/Images/Primary",
		url.Values{"format": {"jpg"}, "maxWidth": {"600"}}, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return readImageBody(resp.Body, 10<<20)
}

// ledgerHasLocal 本地文件在不在台账里（是不是网盘镜像）。台账路径可能多一截前缀，与 scrapeDirVideoRows 同样两级认
func ledgerHasLocal(root, p string) bool {
	rel := localRelOrEmpty(root, p)
	if rel == "" || model.DB == nil {
		return false
	}
	var n int64
	model.DB.Model(&model.SyncedFile{}).
		Where(`rel_path = ? OR rel_path LIKE ? ESCAPE '\'`, rel, "%/"+likeEscape(rel)).Count(&n)
	return n > 0
}

// titleNFOPath Emby 条目 → 本地 NFO 与 .actors 所在目录。认不出（路径映射没对上、光盘目录等）返回空
func (r *personRunner) titleNFOPath(t embyTitleItem) (nfo, dir string) {
	if t.Path == "" || r.root == "" || r.mapPath == nil {
		return "", ""
	}
	p := filepath.FromSlash(r.mapPath(t.Path))
	switch t.Type {
	case "Movie":
		if !strings.EqualFold(path.Ext(t.Path), ".strm") {
			return "", ""
		}
		dir = filepath.Dir(p)
		nfo = strings.TrimSuffix(p, filepath.Ext(p)) + ".nfo"
        // 单版本片目允许固定名movie.nfo；多版本必须使用各版本同名NFO，避免串改。
        if _,err:=os.Stat(nfo);os.IsNotExist(err){
            entries,e:=os.ReadDir(dir);count:=0
            if e==nil{for _,entry:=range entries{if !entry.IsDir()&&strings.EqualFold(filepath.Ext(entry.Name()),".strm"){count++}}}
            fallback:=filepath.Join(dir,"movie.nfo")
            if count==1{if st,e:=os.Stat(fallback);e==nil&&!st.IsDir(){nfo=fallback}}
        }
	case "Series":
		dir = p
		nfo = filepath.Join(p, "tvshow.nfo")
	default:
		return "", ""
	}
	if rel := localRelOrEmpty(r.root, dir); rel == "" || rel == "." {
		return "", ""
	}
	return nfo, dir
}

// nfoNamer 这一部片目的改名规则：缓存里的中文名（按 TMDB id）→ 本轮的改名对照 → 本轮已取过的演职员表
func (r *personRunner) nfoNamerFor(t embyTitleItem) nfoNamer {
	renamed := map[string]string{}
	for _, res := range r.results {
		if res.Renamed != "" {
			renamed[personNameKey(res.Name)] = res.Renamed
		}
	}
	var cred *titleCredits
	if id, _ := strconv.Atoi(providerID(t.ProviderIds, "Tmdb")); id > 0 {
		cred = r.credits[t.Type+":"+strconv.Itoa(id)] // 只用已经取过的，不为改 NFO 多发请求
	}
	cels := r.doubanOf(t)
	return func(tmdbID int, name, typ string) string {
		if r.cfg.ZhName {
			if c, ok := vicetkMatchDouban(cels, name); ok && hasHan(c.Name) && (typ != "Actor" && typ != "GuestStar" || doubanActorNameUsable(c)) {
				return c.Name
			}
		}
		if !r.cfg.ZhName || name == "" || hasHan(name) {
			return ""
		}
		if tmdbID <= 0 && cred != nil {
			tmdbID = matchCredit(cred, name, typ)
		}
		if tmdbID > 0 {
			if zh := cachedZhNames([]int{tmdbID})[tmdbID]; zh != "" {
				return zh
			}
		}
		if zh := renamed[personNameKey(name)]; zh != "" {
			return zh
		}
		if r.cfg.ZhNameAI {
			return vicetkAiText("name", name)
		}
		return ""
	}
}

// nfoRoleNeeds 预扫 NFO 里的英文角色名，作为「一次批量翻译」的输入。
// 同一角色名只留一条（<actor> 里多集重复很常见）；tmdbid 只用于落缓存，
// 取不到给 0，照样翻 —— 缓存按 (tmdb_id, character) 认，0 行不影响演员行命中。
func nfoRoleNeeds(src string) []vicetkRoleNeed {
	_, prefix := vicetkPeopleRoleCfg()
	return nfoRoleNeedsWithPrefix(src, prefix)
}

func nfoRoleNeedsWithPrefix(src, prefix string) []vicetkRoleNeed {
	seen := map[string]bool{}
	out := make([]vicetkRoleNeed, 0, 16)
	for _, block := range reNFOActor.FindAllString(src, -1) {
		if ty := reNFOActorType.FindStringSubmatch(block); ty != nil && strings.TrimSpace(ty[1]) != "" && strings.TrimSpace(ty[1]) != "Actor" && strings.TrimSpace(ty[1]) != "GuestStar" {
			continue
		}
		rm := reNFOActorRole.FindStringSubmatch(block)
		if rm == nil {
			continue
		}
		role := vicetkRoleContent(html.UnescapeString(rm[1]), prefix)
		if role == "" || vicetkRoleIsChinese(role) || seen[role] {
			continue
		}
		seen[role] = true
		id := 0
		if m := reNFOActorID.FindStringSubmatch(block); m != nil {
			id, _ = strconv.Atoi(m[1])
		}
		out = append(out, vicetkRoleNeed{TmdbID: id, Character: role})
	}
	return out
}

// seedTMDBNFO 按 TMDB 基础表恢复演员，已有块原样保留，再由并集流程执行数量与豆瓣排序。
func seedTMDBNFO(src string, credits *titleCredits) string {
	if credits == nil || len(credits.cast) == 0 {
		return src
	}
	var people []any
	for _, block := range reNFOActor.FindAllString(src, -1) {
		typ := "Actor"
		if m := reNFOActorType.FindStringSubmatch(block); m != nil && strings.TrimSpace(m[1]) != "" {
			typ = strings.TrimSpace(m[1])
		}
		m := reNFOActorName.FindStringSubmatch(block)
		if (typ != "Actor" && typ != "GuestStar") || m == nil || strings.TrimSpace(m[1]) == "" {
			continue
		}
		p := map[string]any{"Name": html.UnescapeString(m[1]), "Type": typ, "block": block}
		if id := reNFOActorID.FindStringSubmatch(block); id != nil {
			p["ProviderIds"] = map[string]any{"Tmdb": id[1]}
		}
		people = append(people, p)
	}
	selected := seedTMDBPeople(people, credits)
	var actors strings.Builder
	for _, value := range selected {
		p := value.(map[string]any)
		if block, ok := p["block"].(string); ok {
			actors.WriteString(block)
			continue
		}
		name, _ := p["Name"].(string)
		role, _ := p["Role"].(string)
		id := ""
		if ids, ok := p["ProviderIds"].(map[string]any); ok {
			id, _ = ids["Tmdb"].(string)
		}
		actors.WriteString("<actor><name>" + xmlText(name) + "</name><role>" + xmlText(role) + "</role><type>Actor</type>")
		if id != "" {
			actors.WriteString("<tmdbid>" + xmlText(id) + "</tmdbid>")
		}
		actors.WriteString("</actor>")
	}
	first := true
	out := reNFOActor.ReplaceAllStringFunc(src, func(block string) string {
		typ := reNFOActorType.FindStringSubmatch(block)
		name := reNFOActorName.FindStringSubmatch(block)
		if (typ != nil && strings.TrimSpace(typ[1]) != "" && typ[1] != "Actor" && typ[1] != "GuestStar") || name == nil || strings.TrimSpace(name[1]) == "" {
			return block
		}
		if first {
			first = false
			return actors.String()
		}
		return ""
	})
	if !first {
		return out
	}
	for _, tag := range []string{"</movie>", "</tvshow>"} {
		if strings.Contains(src, tag) {
			return strings.Replace(src, tag, actors.String()+tag, 1)
		}
	}
	return src
}

// unionDoubanNFO 保留现有演员块的扩展字段，只给剩余名额补入豆瓣演员。
func unionDoubanNFO(src string, cels []vicetkDoubanCelebrity, limit int, roles bool) string {
	if len(cels) == 0 {
		return limitNFOCast(src,limit)
	}
	blocks := reNFOActor.FindAllString(src, -1)
	var cast []tmdbCastMember
	protected := map[string]int{}
	for i, block := range blocks {
		typ := "Actor"
		if m := reNFOActorType.FindStringSubmatch(block); m != nil && strings.TrimSpace(m[1]) != "" {
			typ = strings.TrimSpace(m[1])
		}
		m := reNFOActorName.FindStringSubmatch(block)
		if (typ != "Actor" && typ != "GuestStar") || m == nil || strings.TrimSpace(html.UnescapeString(m[1])) == "" {
			protected[block]++
			continue
		}
		cast = append(cast, tmdbCastMember{ID: i + 1, Name: html.UnescapeString(m[1])})
	}
	selected, _ := mergeCastSources(cast, cels, limit)
	var out strings.Builder
	for _, p := range selected {
		if p.ID > 0 {
			out.WriteString(blocks[p.ID-1])
			continue
		}
		c, ok := vicetkMatchDouban(cels, p.Name)
		if !ok {
			continue
		}
		role := ""
		if roles {
			role = vicetkCleanDoubanRole(c.Character)
		}
		out.WriteString("<actor><name>" + xmlText(c.Name) + "</name><role>" + xmlText(role) + "</role><type>Actor</type><thumb>" + xmlText(doubanAvatar(c)) + "</thumb></actor>")
	}
	if len(blocks) > 0 {
		first := true
		result := reNFOActor.ReplaceAllStringFunc(src, func(block string) string {
			if protected[block] > 0 {
				protected[block]--
				return block
			}
			if first {
				first = false
				return out.String()
			}
			return ""
		})
		if !first {
			return result
		}
		src = result

	}
	for _, tag := range []string{"</movie>", "</tvshow>"} {
		if strings.Contains(src, tag) {
			return strings.Replace(src, tag, out.String()+tag, 1)
		}
	}
	return src
}

func mergeDoubanNFO(src string, cels []vicetkDoubanCelebrity, cfg personFillCfg) string {
	src = unionDoubanNFO(src, cels, cfg.MaxCast, cfg.RoleTranslate)
	return reNFOActor.ReplaceAllStringFunc(src, func(block string) string {
		if ty := reNFOActorType.FindStringSubmatch(block); ty != nil && strings.TrimSpace(ty[1]) != "" && strings.TrimSpace(ty[1]) != "Actor" && strings.TrimSpace(ty[1]) != "GuestStar" {
			return block
		}
		m := reNFOActorName.FindStringSubmatch(block)
		if m == nil {
			return block
		}
		c, ok := vicetkMatchDouban(cels, html.UnescapeString(m[1]))
		if !ok {
			return block
		}
		if cfg.ZhName && doubanActorNameUsable(c) {
			block = reNFOActorName.ReplaceAllStringFunc(block, func(string) string { return "<name>" + xmlText(c.Name) + "</name>" })
		}
		if role := vicetkCleanDoubanRole(c.Character); cfg.RoleTranslate && vicetkRoleIsChinese(role) {
			if reNFOActorRole.MatchString(block) {
				block = reNFOActorRole.ReplaceAllStringFunc(block, func(string) string { return "<role>" + xmlText(role) + "</role>" })
			} else {
				block = strings.Replace(block, "</actor>", "<role>"+xmlText(role)+"</role></actor>", 1)
			}
		}
		return block
	})
}

// syncTitleNFO 把这一部片目的本地 NFO 与 Emby 对齐（见文件头）
func (r *personRunner) syncTitleNFO(t embyTitleItem) {
	if r.translationVerified(t) && !castOverLimit(t.People,r.cfg.MaxCast) {
		return
	}
	r.syncTitleNFOOnce(t)
    needsRetry:=r.auditTranslation(t)
    nfo,_:=r.titleNFOPath(t);_,nfoErr:=os.Stat(nfo)
	if needsRetry && nfoErr==nil && !jobStopRequested() {
		r.syncTitleNFOOnce(t)
		r.auditTranslation(t)
	}
	r.settleSyncAudit(t)
}

func (r *personRunner) syncTitleNFOOnce(t embyTitleItem) {
	// Emby 角色补全独立于本地 NFO：挂载媒体、无 NFO 或网盘镜像也可使用豆瓣资料。
	if r.cfg.ZhName || r.cfg.RoleTranslate || len(r.doubanOf(t)) > 0 {
		roles := map[string]string{}
		for _, p := range t.People {
			if c, ok := vicetkMatchDouban(r.doubanOf(t), p.Name); ok {
				if role := vicetkCleanDoubanRole(c.Character); r.cfg.RoleTranslate && vicetkRoleIsChinese(role) {
					name := p.Name
					if r.cfg.ZhName && hasHan(c.Name) {
						name = c.Name
					}
					roles[name] = role
				}
			}
		}
		r.syncEmbyPeople(t, roles)
	}
	if !r.nfoSync {
		return
	}
	nfo, dir := r.titleNFOPath(t)
	if nfo == "" {
		return
	}
	// 「不刮（交给 Emby）」的库本站一样元数据都不写，NFO 也不改（libopts.go）
	if rel, err := filepath.Rel(r.root, nfo); err == nil && r.scrapePolicy.of(filepath.ToSlash(rel)) == libScrapeOff {
		return
	}
    unlockFile:=lockMediaFile(nfo);defer unlockFile()
	raw, err := os.ReadFile(nfo)
	if os.IsNotExist(err) && t.Type=="Series" {
        // 从已存在的Emby演员资料补建最小剧集NFO；只创建缺失文件，不覆盖原文件。
        var b strings.Builder;b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<tvshow><title>"+html.EscapeString(t.Name)+"</title>")
        if id:=providerID(t.ProviderIds,"Tmdb");id!=""{b.WriteString("<uniqueid type=\"tmdb\" default=\"true\">"+html.EscapeString(id)+"</uniqueid>")}
        for _,p:=range t.People{if p.Type!="Actor"&&p.Type!="GuestStar"{continue};b.WriteString("<actor><name>"+html.EscapeString(p.Name)+"</name><role>"+html.EscapeString(p.Role)+"</role><type>"+html.EscapeString(p.Type)+"</type></actor>")};b.WriteString("</tvshow>")
        f,e:=os.OpenFile(nfo,os.O_WRONLY|os.O_CREATE|os.O_EXCL,0666);if e==nil{_,e=f.WriteString(b.String());closeErr:=f.Close();if e==nil{e=closeErr};if e==nil{r.nfoStat.NFOs++;log.Printf("[演职人员] 《%s》已从Emby资料补建缺失的tvshow.nfo",t.Name)}}
        raw,err=os.ReadFile(nfo)
    }
	if err != nil {
        log.Printf("[演职人员] 《%s》本地NFO未对齐：%v",t.Name,err)
		return
	}
	if ledgerHasLocal(r.root, nfo) {
		vlog("[演职人员] ○ 《%s》的 NFO 是网盘镜像，不改写", t.Name)
		return
	}
	// 先用已确认作品的豆瓣演职员资料，再将剩余外文角色批量交给 AI。
	source := seedTMDBNFO(string(raw), r.creditsOf(t))
	source = mergeDoubanNFO(source, r.doubanOf(t), r.cfg)
    if len(reNFOActor.FindAllString(source,-1))<len(reNFOActor.FindAllString(string(raw),-1)){log.Printf("[演员数量] 《%s》NFO演员表已按上限%d修整，等待原子写回",t.Name,r.cfg.MaxCast)}
	// VICETK：角色名中文化（roletranslate.go 管线：缓存 → AI → 落缓存）
	prefix := r.cfg.RolePrefix
	var roleZh roleZhLookup
	if r.cfg.RoleTranslate {
		zh, _ := vicetkZhRolesForStats("《"+t.Name+"》", nfoRoleNeedsWithPrefix(source, prefix))
		roleZh = func(_ int, character string) string {
			character = vicetkRoleContent(character, prefix)
			if roleDisplayReady(character,prefix) {
				return vicetkWithRolePrefix(character, prefix)
			}
			if z := zh[character]; z != "" {
				return vicetkWithRolePrefix(z, prefix)
			}
			return ""
		}
	}
    if r.cfg.RoleTranslate{source=dropEmptyRoleNFO(source)}
	text, actors := rewriteNFOPeopleRole(source, r.nfoNamerFor(t), roleZh)
	if text != string(raw) {
		st0, had := stampOfPath(nfo)
		uploaded := had && model.DB != nil && uploadStampDone(model.DB, nfo, st0)
		if err := writeFileAtomic(nfo, []byte(text)); err != nil {
			vlog("[演职人员] ✗ 《%s》改写 NFO 失败: %v", t.Name, err)
			return
		}
		if uploaded {
			if st, ok := stampOfPath(nfo); ok {
				markUploadedStamp(model.DB, nfo, st)
			}
		}
		r.nfoStat.NFOs++
		// Emby 的文件监控会扫到 NFO 变化并重新识别这个条目，然后推一条 library.new ——
		// 片子早在库里的，那是回声不是入库（见 markEmbyMetaRewrite）。
		// 记目录：Emby 报的可能是影片目录，也可能是里面的 .strm
		if dir != "" {
			markEmbyMetaRewrite(dir)
		} else {
			markEmbyMetaRewrite(nfo)
		}
		vlog("[演职人员] ✓ 《%s》NFO 演职人员名已换成中文", t.Name)
	}
	if r.cfg.Image {
		r.saveActorImages(t, dir, actors)
	}
	// VICETK（2026-12-05）：NFO 的中文演员名/角色名同步写进 Emby 影片条目的
	// People（POST /Items/{影片id} 整 DTO）——刷新（ReplaceAll/Full）只会让 TMDB
	// 英文 Role 回盖，NFO 读取器也合并不进内嵌 People；DTO 直写是唯一可靠路径
	// actors 只带名字；角色名从改写后的 NFO 文本直接解析（name→role）。
	// 无条件幂等触发：存量片目（NFO 早已中文、本轮无改写）的 Emby People
	// 英文 Role 也靠这里补齐（changed==0 不写，不产生请求）
	r.syncEmbyPeople(t, nfoRolePairs(text))
}

// nfoRolePairs 解析 NFO 文本里的 <actor> 段 → {name: role}（中文名与角色都已是改写后的）
func nfoRolePairs(src string) map[string]string {
	out := map[string]string{}
	for _, block := range reNFOActor.FindAllString(src, -1) {
		if ty := reNFOActorType.FindStringSubmatch(block); ty != nil && strings.TrimSpace(ty[1]) != "" && strings.TrimSpace(ty[1]) != "Actor" && strings.TrimSpace(ty[1]) != "GuestStar" {
			continue
		}
		nm := reNFOActorName.FindStringSubmatch(block)
		rm := reNFOActorRole.FindStringSubmatch(block)
		if nm == nil || rm == nil {
			continue
		}
		name := strings.TrimSpace(html.UnescapeString(nm[1]))
		role := strings.TrimSpace(html.UnescapeString(rm[1]))
		if name != "" && role != "" {
			out[name] = role
		}
	}
	return out
}

// mergeEmbyCast 保留已有人物 DTO 和主创字段，新增人物由 Emby 按姓名建引用。
func mergeEmbyCast(people []any, cels []vicetkDoubanCelebrity, cfg personFillCfg) []any {
	if len(cels) == 0 {
		return limitEmbyCast(people,cfg.MaxCast)
	}
	var cast []tmdbCastMember
	var crew []any
	for i, pi := range people {
		p, ok := pi.(map[string]any)
		if !ok || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
			crew = append(crew, pi)
			continue
		}
		name, _ := p["Name"].(string)
		cast = append(cast, tmdbCastMember{ID: i + 1, Name: name})
	}
	selected, _ := mergeCastSources(cast, cels, cfg.MaxCast)
	var out []any
	for _, c := range selected {
		if c.ID > 0 {
			out = append(out, people[c.ID-1])
			continue
		}
		p := map[string]any{"Name": c.Name, "Type": "Actor"}
		if cfg.RoleTranslate && c.Character != "" {
			p["Role"] = c.Character
		}
		out = append(out, p)
	}
	return append(out, crew...)
}

// seedTMDBPeople 恢复完整 TMDB 基础表；唯一匹配沿用已有 DTO，保留 ID、头像及自定义字段。
func seedTMDBPeople(people []any, credits *titleCredits) []any {
	if credits == nil || len(credits.cast) == 0 {
		return people
	}
	used := map[int]bool{}
	ids := make([]int, 0, len(credits.cast))
	for _, c := range credits.cast {
		ids = append(ids, c.ID)
	}
	zhNames := cachedZhNames(ids)
	var out []any
	for _, c := range credits.cast {
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		match, count := -1, 0
		for i, value := range people {
			p, ok := value.(map[string]any)
			if !ok || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
				continue
			}
			name, _ := p["Name"].(string)
			id:=embyPeopleTmdbID(p)
            aliasMatch:=false
            for _,entry:=range credits.entries{if entry.ID!=c.ID{continue};for _,alias:=range entry.Names{if personNameKey(alias)!=""&&personNameKey(alias)==personNameKey(name){aliasMatch=true;break}}}
			if aliasMatch || (c.ID > 0 && id == c.ID) || personNameKey(name) == personNameKey(c.Name) || (credits.zh[c.ID] != "" && personNameKey(name) == personNameKey(credits.zh[c.ID])) || (zhNames[c.ID] != "" && personNameKey(name) == personNameKey(zhNames[c.ID])) {
				match, count = i, count+1
			}
		}
		if count > 1 {
			continue
		}
		if count == 1 {
            if p,ok:=people[match].(map[string]any);ok{role,_:=p["Role"].(string);if strings.TrimSpace(role)==""&&strings.TrimSpace(c.Character)!=""{p["Role"]=vicetkCleanDoubanRole(c.Character)}}
			if !used[match] {
				out = append(out, people[match])
				used[match] = true
			}
			continue
		}
		p := map[string]any{"Name": c.Name, "Type": "Actor", "Role": vicetkCleanDoubanRole(c.Character)}
		if c.ID > 0 {
			p["ProviderIds"] = map[string]any{"Tmdb": strconv.Itoa(c.ID)}
		}
		out = append(out, p)
	}
	for i, p := range people {
		if !used[i] {
			out = append(out, p)
		}
	}
	return out
}

// syncEmbyPeople 把 NFO 的中文角色名写进 Emby 影片条目的 People。
// t.People 是扫描时带下来的引用列表（含 Role）——按名字对齐 NFO 角色后整条
// DTO 写回（POST /Items/{影片id}）。幂等：无差异不写。失败仅记日志。
func (r *personRunner) existingNFORoles(t embyTitleItem) map[string]string {
	nfo, _ := r.titleNFOPath(t)
	if nfo == "" {
		return nil
	}
	raw, err := os.ReadFile(nfo)
	if err != nil {
		return nil
	}
	return nfoRolePairs(string(raw))
}

func (r *personRunner) syncEmbyPeople(t embyTitleItem, roleByName map[string]string) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("[演职人员] ✗ 《%s》Emby 角色同步异常: %v", t.Name, v)
		}
	}()
	if t.ID == "" || (len(roleByName) == 0 && len(r.doubanOf(t)) == 0 && !r.cfg.RoleTranslate && !r.cfg.ZhName) {
		return
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return
	}
	base, key := cfg.ServerURL, cfg.APIKey
	// 读影片完整 DTO（PUT 需要整条：少带字段会被清空）。
	// /Items?Ids= 形态（与 embyGetPerson 同款：不触发用户视角的按需刷新）
	var page struct {
		Items []map[string]any `json:"Items"`
	}
	q := url.Values{"Ids": {t.ID}, "Fields": {"People,ProviderIds,Overview,SortName,Path,Settings,Genres,Studios,Taglines,ProductionYear,PremiereDate,CommunityRating,OfficialRating,MediaStreams,MediaSources"}, "EnableUserData": {"false"}}
	if err := embyGetJSONAny(base, key, "/Items", q, &page); err != nil || len(page.Items) == 0 {
		vlog("[演职人员] ○ 《%s》读影片 DTO 失败，跳过角色同步: %v", t.Name, err)
		return
	}
	item := page.Items[0]
	people, _ := item["People"].([]any)
	before, _ := json.Marshal(people)
	people = seedTMDBPeople(people, r.creditsOf(t))
	people = mergeEmbyCast(people, r.doubanOf(t), r.cfg)
    if castOverLimit(t.People,r.cfg.MaxCast){old:=0;for _,p:=range t.People{if p.Type=="Actor"||p.Type=="GuestStar"{old++}};log.Printf("[演员数量] 《%s》Emby演员表待写回：%d → 最多%d（导演编剧保留）",t.Name,old,r.cfg.MaxCast)}
	item["People"] = people
	changed := 0
    roleChanged:=0
    nameChanged:=0
	namer := r.nfoNamerFor(t)
	var roleNeeds []vicetkRoleNeed
	if r.cfg.RoleTranslate {
		for _, pi := range people {
			p, _ := pi.(map[string]any)
			if p == nil || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
				continue
			}
			name, _ := p["Name"].(string)
			id := embyPeopleTmdbID(p)
			translated := roleByName[name]
			if r.cfg.ZhName {
				if zh := namer(id, name, "Actor"); zh != "" && roleByName[zh] != "" {
					translated = roleByName[zh]
				}
			}
			role, _ := p["Role"].(string)
			if translated != "" {
				role = translated
			}
			role = vicetkRoleContent(role, r.cfg.RolePrefix)
			if role != "" && !vicetkRoleIsChinese(role) {
				roleNeeds = append(roleNeeds, vicetkRoleNeed{TmdbID: id, Character: role})
			}
		}
	}
	zhRoles := vicetkZhRolesFor(roleNeeds)
	for _, pi := range people {
		p, _ := pi.(map[string]any)
		if p == nil || (p["Type"] != "Actor" && p["Type"] != "GuestStar") {
			continue
		}
		name, _ := p["Name"].(string)
		originalName := name
        if r.cfg.ZhName {
            if zh := namer(embyPeopleTmdbID(p), name, "Actor"); zh != "" && zh!=name {
                name = zh;p["Name"]=name;changed++;nameChanged++
            }
        }
		if r.cfg.RoleTranslate {
			role, _ := p["Role"].(string)
			originalRole := role
			translated := roleByName[name]
			if translated == "" {
				translated = roleByName[originalName]
			}
			if translated != "" {
				role = translated
			}
			content := vicetkRoleContent(role, r.cfg.RolePrefix)
			if zh := zhRoles[content]; zh != "" {
				role = zh
				content = zh
			}
			if roleDisplayReady(content,r.cfg.RolePrefix) {
				p["Role"] = vicetkWithRolePrefix(role, r.cfg.RolePrefix)
				if p["Role"] != originalRole {
					changed++
                    roleChanged++
				}
			}
		}
	}
    // 先用已取得的豆瓣角色补空，之后才执行空角色过滤。
    for _,raw:=range people{p,ok:=raw.(map[string]any);if !ok||(p["Type"]!="Actor"&&p["Type"]!="GuestStar"){continue};role,_:=p["Role"].(string);if strings.TrimSpace(role)!=""{continue};name,_:=p["Name"].(string);if c,ok:=vicetkMatchDouban(r.doubanOf(t),name);ok&&strings.TrimSpace(c.Character)!=""{want:=vicetkWithRolePrefix(vicetkCleanDoubanRole(c.Character),r.cfg.RolePrefix);p["Role"]=want;if want!=role{changed++;roleChanged++}}}
    oldCount:=len(people);if r.cfg.RoleTranslate{people=dropEmptyRolePeople(people)};item["People"]=people
    if len(people)<oldCount{removed:=oldCount-len(people);log.Printf("[演员角色] 《%s》移除 %d 个空角色演员引用（人物实体保留）",t.Name,removed);changed+=removed;roleChanged+=removed}
	after, _ := json.Marshal(people)
	if bytes.Equal(before, after) {
		return
	}
	body, err := json.Marshal(item)
	if err != nil {
		return
	}
	resp, err := embyRequest(http.MethodPost, base, key, "/Items/"+url.PathEscape(t.ID), nil, body)
	if err != nil {
		log.Printf("[演职人员] ✗ 《%s》Emby 角色同步失败: %v", t.Name, err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		log.Printf("[演职人员] ✗ 《%s》Emby 角色同步返回 %d", t.Name, resp.StatusCode)
		return
	}
	log.Printf("[演职人员] ✓ 《%s》演员表已同步 Emby（姓名改写 %d、角色修整 %d，合计变更 %d）", t.Name,nameChanged,roleChanged,changed)
    r.nfoStat.EmbyChanges=append(r.nfoStat.EmbyChanges,fmt.Sprintf("《%s》姓名改写 %d 人；角色修整 %d 项",t.Name,nameChanged,roleChanged))
	// 条目元数据刚被改写：Emby 会重新识别并回推 library.new，标记成本站回声
	// （路径从写回的 DTO 里取，Emby 路径 → 本地路径再入库，窗口内命中即不推通知）
	if p, _ := item["Path"].(string); p != "" {
		markEmbyMetaRewrite(embyPathToLocal(cfg.PathMapping, p))
	}
}

func embyPeopleTmdbID(p map[string]any) int {
	ids, _ := p["ProviderIds"].(map[string]any)
	for key, value := range ids {
		if strings.EqualFold(key, "tmdb") {
			id, _ := strconv.Atoi(fmt.Sprint(value))
			return id
		}
	}
	return 0
}

// embyGetJSONAny 通用 GET（map 形态）
func embyGetJSONAny(base, key, path string, q url.Values, out any) error {
	resp, err := embyRequest(http.MethodGet, base, key, path, q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// saveActorImages 演员头像存进 .actors（只看前 MaxCast 位，与补全同一个范围）
func (r *personRunner) saveActorImages(t embyTitleItem, dir string, actors []nfoPerson) {
	if r.cfg.MaxCast > 0 && len(actors) > r.cfg.MaxCast {
		actors = actors[:r.cfg.MaxCast]
	}
	// Emby 里这部片的人物：t.People 是补全之前读的，名字可能还是 NFO 里的原名，两个名字都认
	refs := map[string]embyPersonRef{}
	for _, p := range t.People {
		if p.Type == "Actor" || p.Type == "GuestStar" {
			refs[personNameKey(p.Name)] = p
		}
	}
	actorsDir := filepath.Join(dir, ".actors")
	for _, a := range actors {
		name := actorImageName(a.Name)
		if name == "" || localMetaExists(actorsDir, name) {
			continue
		}
		if r.nfoImgLeft <= 0 {
			return
		}
		var data []byte
		ref, ok := refs[personNameKey(a.Name)]
		if !ok {
			ref, ok = refs[personNameKey(a.Orig)]
		}
		// 只在 Emby 那边确实有头像时去取：没有头像的人每轮都去问一次，白占下载名额
		if ok && (ref.PrimaryImageTag != "" || r.imaged[ref.ID]) {
			r.nfoImgLeft--
			data, _ = embyPersonImage(r.base, r.key, ref.ID)
		}
		if data == nil {
			prof := tmdbProfileFromThumb(a.Thumb)
			if prof == "" && a.TmdbID > 0 {
				var m model.PersonMeta
				if model.DB.First(&m, "tmdb_id = ?", a.TmdbID).Error == nil {
					prof = m.ProfilePath
				}
			}
			if prof != "" {
				r.nfoImgLeft--
				data, _ = personTMDBImage("h632", prof)
			}
			if data == nil {
				if c, matched := vicetkMatchDouban(r.doubanOf(t), a.Name, a.Orig); matched && doubanAvatar(c) != "" {
					r.nfoImgLeft--
					data, _ = fetchDoubanAvatar(doubanAvatar(c))
				}
			}
			if data == nil {
				continue
			}
		}
		if err := os.MkdirAll(actorsDir, 0o755); err != nil {
			vlog("[演职人员] ✗ 《%s》建 .actors 失败: %v", t.Name, err)
			return
		}
		if err := writeFileAtomic(filepath.Join(actorsDir, name), data); err != nil {
			vlog("[演职人员] ✗ 《%s》存头像 %s 失败: %v", t.Name, name, err)
			continue
		}
		r.nfoStat.Images++
	}
}
