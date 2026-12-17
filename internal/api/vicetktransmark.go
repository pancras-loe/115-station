package api

// VICETK: 翻译完成标记 + 通知 Emby 刷新（对齐 ETK processed_log + refresh 闭环）
//
// ETK 的行为（core_processor.py / handler/emby.py）：
//   - 翻译完成 → processed_log 记一条（item_id + item_name + score）→ 下次扫描跳过
//   - 深度模式清空日志重来；快速模式只处理没标记的
//   - 写完 Emby → POST /Items/{id}/Refresh（Series 递归，MetadataRefreshMode=FullRefresh）
//
// VICETK 对应实现：
//   - model.VicetkTranslatedMark 片目级标记（TmdbID + MediaType 定位，刮削/NFO 落盘成功后写）
//   - 翻译链本身已有角色级缓存（VicetkRoleMeta），这里是片目级「这部的 NFO 已带中文角色」
//     的防重复层——已标记的片目再刮削时跳过 AI 角色翻译（其他元数据照常更新）
//   - NFO 写盘成功 → vicetkNotifyEmbyRefresh：调上游 embyRefreshItem（FullRefresh）
//     刷新 Emby 里对应条目，让播放端立刻看到中文角色名

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"115-station/internal/model"
)

// auditFingerprint 只保存摘要，不把服务器凭据或完整配置写入台账。
func auditFingerprint(parts ...any) string {
	data, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// auditFileVersion 用 stat 检查文件变化，避免已通过片目每轮重读 NFO。
func auditFileVersion(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return path + ":unavailable"
	}
	return fmt.Sprintf("%s:%d:%d", path, st.Size(), st.ModTime().UnixNano())
}

// 目录快照只看直接附属文件，忽略本工具自己的标记，避免写标记导致下轮失效。
func auditDirectoryVersion(path string) string {
	entries, err := os.ReadDir(path)
	if err != nil {
		return path + ":unavailable"
	}
	versions := []string{path}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".vicetk-translation.json") {
			continue
		}
		versions = append(versions, auditFileVersion(filepath.Join(path, entry.Name())))
	}
	return auditFingerprint(versions)
}

func auditVerified(row model.MediaAudit, fingerprint string) bool {
	return fingerprint != "" && row.State == "verified" && row.Issues == "[]" && row.Fingerprint == fingerprint
}

// 只纳入影响验收内容的配置；调整定时、单轮上限不应使全库通过记录失效。
func auditPeopleConfig(cfg personFillCfg) any {
	return struct {
		ZhName, RoleTranslate bool
		RolePrefix            string
		MaxCast               int
	}{cfg.ZhName, cfg.RoleTranslate, cfg.RolePrefix, cfg.MaxCast}
}

func (r *personRunner) translationFingerprint(t embyTitleItem) string {
	nfo, _ := r.titleNFOPath(t)
	rel, _ := filepath.Rel(r.root, nfo)
	return auditFingerprint("translation-v3", r.base, auditPeopleConfig(r.cfg), r.nfoSync, t,
		auditFileVersion(nfo), r.scrapePolicy.of(filepath.ToSlash(rel)), ledgerHasLocal(r.root, nfo))
}

func (r *personRunner) translationVerified(t embyTitleItem) bool {
	if model.DB == nil {
		return false
	}
	var row model.MediaAudit
	return model.DB.Where("key = ?", "translation:"+t.ID).First(&row).Error == nil && auditVerified(row, r.translationFingerprint(t))
}

// peopleAuditIssues 同时用于同步扫描及回填后的实际内容复核。
func peopleAuditIssues(people []embyPersonRef, cfg personFillCfg, images bool) []string {
	var issues []string
	n := 0
	for _, p := range people {
		if p.Type != "Actor" && p.Type != "GuestStar" {
			continue
		}
		n++
		if cfg.MaxCast > 0 && n > cfg.MaxCast {
			break
		}
		label := p.Name
		if label == "" {
			label = fmt.Sprintf("演员%d", n)
		}
		if images && p.PrimaryImageTag == "" {
			issues = append(issues, label+":缺头像")
		}
		if cfg.ZhName && !hasHan(p.Name) {
			issues = append(issues, label+":姓名未中文化")
		}
		if cfg.RoleTranslate {
			role := strings.TrimSpace(p.Role)
			prefix := strings.TrimSpace(cfg.RolePrefix)
			if prefix == "" {
				prefix = "饰"
			}
			content := vicetkRoleContent(role, prefix)
			if !roleDisplayReady(content,prefix) {
				issues = append(issues, label+":缺中文角色")
			} else if role != vicetkWithRolePrefix(role, prefix) {
				issues = append(issues, label+":缺角色前缀")
			}
		}
	}
	if n == 0 {
		issues = append(issues, "缺演员列表")
	}
	return issues
}

func (r *personRunner) auditTranslation(t embyTitleItem) bool {
	if model.DB == nil || (!r.cfg.ZhName && !r.cfg.RoleTranslate) {
		return false
	}
	row := model.MediaAudit{Key: "translation:" + t.ID, ItemID: t.ID, Name: t.Name, Scope: "translation", CheckedAt: time.Now()}
	var prev model.MediaAudit
	model.DB.Where("key = ?", row.Key).First(&prev)
	row.TriedAt, row.Jobs = prev.TriedAt, prev.Jobs
	issues := []string{}
	var page struct {
		Items []embyTitleItem `json:"Items"`
	}
	if err := embyGetJSON(r.base, r.key, "/Items", url.Values{"Ids": {t.ID}, "Fields": {"People"}, "EnableUserData": {"false"}}, &page); err != nil || len(page.Items) == 0 {
		issues = append(issues, "Emby回读失败")
	} else {
		t.People = page.Items[0].People
		issues = append(issues, peopleAuditIssues(t.People, r.cfg, false)...)
	}
	nfo, dir := r.titleNFOPath(t)
	writable := false
	if nfo != "" {
		if rel, err := filepath.Rel(r.root, nfo); err == nil {
			writable = r.scrapePolicy.of(filepath.ToSlash(rel)) != libScrapeOff && !ledgerHasLocal(r.root, nfo)
		}
		if raw, err := os.ReadFile(nfo); err != nil {
			issues = append(issues, "NFO不可读")
		} else {
			var people []embyPersonRef
			for _, block := range reNFOActor.FindAllString(string(raw), -1) {
				p := embyPersonRef{Type: "Actor"}
				if m := reNFOActorType.FindStringSubmatch(block); m != nil && strings.TrimSpace(m[1]) != "" {
					p.Type = strings.TrimSpace(m[1])
				}
				if m := reNFOActorName.FindStringSubmatch(block); m != nil {
					p.Name = html.UnescapeString(m[1])
				}
				if m := reNFOActorRole.FindStringSubmatch(block); m != nil {
					p.Role = html.UnescapeString(m[1])
				}
				people = append(people, p)
			}
			for _, issue := range peopleAuditIssues(people, r.cfg, false) {
				issues = append(issues, "NFO:"+issue)
			}
		}
	} else {
		issues = append(issues, "NFO路径未映射")
	}
	row.State = "verified"
	if len(issues) > 0 {
		row.State = "pending"
		row.TriedAt = time.Now()
	}
	row.Fingerprint = r.translationFingerprint(t)
	data, _ := json.Marshal(issues)
	row.Issues = string(data)
	if err := model.DB.Save(&row).Error; err != nil {
		log.Printf("[中文化复核] 记账失败: %v", err)
	}
	if writable && dir != "" {
		marker, _ := json.MarshalIndent(row, "", "  ")
		if err := writeFileAtomic(nfo+".vicetk-translation.json", marker); err != nil {
			vlog("[中文化复核] 标记写入失败: %v", err)
		}
	}
	if prev.State!=row.State || prev.Issues!=row.Issues {
        state:="已通过";if row.State!="verified"{state="待补全"}
        log.Printf("[中文化复核] 《%s》%s；缺项 %d：%s",t.Name,state,len(issues),strings.Join(issues,"；"))
    }
	return len(issues) > 0
}

// settleSyncAudit 人物回填结束后重新读取已有同步复核记录，不递归提交修复任务。
func (r *personRunner) settleSyncAudit(t embyTitleItem) {
	if model.DB == nil || t.ID == "" {
		return
	}
	var row model.MediaAudit
	if model.DB.Where("key = ?", "sync:"+t.ID).First(&row).Error != nil {
		return
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return
	}
	var page struct {
		Items []embymetaItem `json:"Items"`
	}
	q := url.Values{"Ids": {t.ID}, "Fields": {"People,ProviderIds,Path,Overview,Genres,ProductionYear"}, "EnableUserData": {"false"}}
	if err := embyGetJSON(r.base, r.key, "/Items", q, &page); err != nil || len(page.Items) == 0 {
		log.Printf("[同步媒体复核] 《%s》修复后回读失败", t.Name)
		return
	}
	h := &Handler{DB: model.DB}
	h.auditSyncedMediaWithCfg(page.Items, cfg, nil, r.cfg)
}

// vicetkMarkTranslated 给一部片写「已翻译」标记。返回是否新写入（false = 已有）。
func vicetkMarkTranslated(tmdbID int, mediaType string) bool {
	if model.DB == nil || tmdbID <= 0 {
		return false
	}
	row := model.VicetkTranslatedMark{TmdbID: tmdbID, MediaType: mediaType}
	if err := model.DB.Where(row).FirstOrCreate(&row).Error; err != nil {
		return false
	}
	return row.CreatedAt == row.UpdatedAt // 新建时两者相等（GORM FirstOrCreate 语义近似）
}

// vicetkIsTranslated 这部片翻译过吗（快速模式跳过判断）
func vicetkIsTranslated(tmdbID int, mediaType string) bool {
	if model.DB == nil || tmdbID <= 0 {
		return false
	}
	var n int64
	model.DB.Model(&model.VicetkTranslatedMark{}).
		Where("tmdb_id = ? AND media_type = ?", tmdbID, mediaType).Count(&n)
	return n > 0
}

// vicetkClearTranslatedMarks 清空标记（ETK 深度模式同款：清了之后全量重翻）
func vicetkClearTranslatedMarks() {
	if model.DB == nil {
		return
	}
	model.DB.Where("1 = 1").Delete(&model.VicetkTranslatedMark{})
	log.Printf("  ➜ [角色名翻译] 已清空全部已翻译标记（下次刮削全量重翻）")
}

// vicetkNotifyEmbyRefresh NFO 翻译写盘后通知 Emby 刷新这一部。
// 走上游 embyRefreshItem（POST /Items/{id}/Refresh, FullRefresh）；Emby 未配或
// 条目不在 Emby 时静默跳过（刷新是锦上添花，不能阻塞刮削主流程）。
func vicetkNotifyEmbyRefresh(tmdbID int, mediaType string) {
	if model.DB == nil || tmdbID <= 0 {
		return
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return // Emby 未配置：标记照写，刷新跳过
	}
	itemID := vicetkEmbyItemOfTmdb(cfg, tmdbID, mediaType)
	if itemID == "" {
		log.Printf("  ➜ [角色名翻译] tmdb=%d 不在 Emby 里（或对不上号），跳过 Emby 刷新", tmdbID)
		return
	}
	if embyRefreshItem(cfg, itemID) {
		log.Printf("  ➜ [角色名翻译] tmdb=%d（%s）已通知 Emby 刷新（FullRefresh）", tmdbID, mediaType)
	}
	// Emby FullRefresh 会把磁盘 NFO 换成它自己的导出格式（剥 order/thumb），延迟回写我们的版本
	vicetkRewriteNFOAfterRefresh(tmdbID, mediaType)
}

// vicetkRewriteNFOAfterRefresh VICETK（2026-11-28）：Emby FullRefresh 后 NFO 会被
// Emby 自己的「保存元数据到 NFO」覆写（剥 order/thumb、加 outline/lockdata/dateadded，
// 演员排序丢失）。等 Emby 刷新完（约 15s）把我们刮削生成的 NFO 原样重写回去，
// 保住 order/thumb。Emby 内存里已有最新数据，重写文件不影响 Emby 展示。
func vicetkRewriteNFOAfterRefresh(tmdbID int, mediaType string) {
	go func() {
		time.Sleep(15 * time.Second)
		if n := vicetkLatestScrapedNFO(tmdbID, mediaType); n.path != "" {
			root := localMediaRoot()
			rel := localRelOrEmpty(root, n.path)
			if rel == "" || loadLibScrapePolicy().of(rel) == libScrapeOff || ledgerHasLocal(root, n.path) {
				return
			}
			current, err := os.ReadFile(n.path)
			if err != nil || !sameNFORoles(string(current), string(n.body)) {
				return // 已有更新的演员/角色结果，不能用刮削旧缓存覆盖。
			}
			if err := writeFileAtomic(n.path, n.body); err == nil {
				log.Printf("  ➜ [角色名翻译] tmdb=%d NFO 已回写（保住 order/thumb，防 Emby 覆写）", tmdbID)
			}
		}
	}()
}

// sameNFORoles 延迟缓存回写仅允许演员姓名及角色未变化的文件。
func sameNFORoles(a, b string) bool {
	people := func(src string) string {
		var rows [][4]string
		for _, block := range reNFOActor.FindAllString(src, -1) {
			var row [4]string
			for i, re := range []*regexp.Regexp{reNFOActorName, reNFOActorRole, reNFOActorType, reNFOActorID} {
				if m := re.FindStringSubmatch(block); m != nil {
					row[i] = strings.TrimSpace(html.UnescapeString(m[1]))
				}
			}
			if row[2] == "" {
				row[2] = "Actor"
			}
			rows = append(rows, row)
		}
		data, _ := json.Marshal(rows)
		return string(data)
	}
	return people(a) == people(b)
}

// vicetkEmbyItemOfTmdb 按 TMDB id 在 Emby 里找条目 ID。
// Emby 支持 AnyProviderIdEquals 过滤（Tmdb.<id>），一条查询直达；
// 查不到（不在 Emby / Provider id 没挂上）返回空。
func vicetkEmbyItemOfTmdb(cfg embyRefreshCfg, tmdbID int, mediaType string) string {
	q := url.Values{
		"Recursive":              {"true"},
		"AnyProviderIdEquals":    {"Tmdb." + strconv.Itoa(tmdbID)},
		"Fields":                 {"Path"},
		"EnableTotalRecordCount": {"false"},
		"EnableImages":           {"false"},
		"EnableUserData":         {"false"},
	}
	if mediaType == "tv" {
		q.Set("IncludeItemTypes", "Series")
	} else {
		q.Set("IncludeItemTypes", "Movie")
	}
	var page struct {
		Items []struct {
			ID string `json:"Id"`
		} `json:"Items"`
	}
	if err := embyGetJSON(cfg.ServerURL, cfg.APIKey, "/Items", q, &page); err != nil {
		return ""
	}
	if len(page.Items) == 0 {
		return ""
	}
	return page.Items[0].ID
}
