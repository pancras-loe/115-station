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
	"log"
	"net/url"
	"strconv"

	"115-station/internal/model"
)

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
