package api

// VICETK: 分类记忆（移植自 emby-toolkit 的「记忆体」设计）
//
// 作用：同一部片（TMDb ID 相同）之前整理到哪个分类/库，这次沿用，不再走一遍分类规则引擎。
// 典型场景：同一部连载剧的新资源来了，直接落进上次那个标题目录的库与分类，
// 与分类规则的当前配置无关 —— 用户改了规则也不会让连载新资源「搬家」。
//
// 与识别记忆（recogmemory.go）的分工：
//   - 识别记忆回答「这个文件名是哪部片」（人工改指定后记住）
//   - 分类记忆回答「识别出来的这部片放哪个库哪个分类」（上次整理过就沿用）
//
// 数据来源是 OrganizeRecord 本身，不建新表：success 状态的记录天然就是整理历史。
// 守卫（全部不通过才放弃记忆）：
//   1. TargetCid / TargetDir 必须非空；
//   2. 目标目录在当前媒体库表里仍然存在（Library 被删了就不沿用）；
//   3. 目标路径以该库本地根开头（LibLocal 改过就不沿用）。
// 全部通过后仍可能拿不到目录 CID（目录被手动删了）—— 由调用方在 ensurePath 失败时
// 自然回退到分类规则路径，这里不做网盘探测（零额外 115 请求，与 ETK 的实现一致）。

import (
	"log"
	"strings"

	"115-station/internal/model"
)

// vicetkMemoryResult 分类记忆的查询结果
type vicetkMemoryResult struct {
	Category  string // 上次的分类（可能为空串 = 平铺库）
	TargetDir string // 上次的库内目标目录（含分类段）
	LibCid    string // 上次落的库（sinkLibCid 口径：主库为空串）
	LibID     uint   // 上次的库 ID（V2 口径，0 = 老记录）
}

// vicetkRecallCategoryMemory 按片查分类记忆。
// 返回 nil 表示没有可用的记忆（没整理过 / 守卫没过），调用方照常走分类规则。
func vicetkRecallCategoryMemory(tmdbID int, mediaType string) *vicetkMemoryResult {
	if model.DB == nil || tmdbID <= 0 || mediaType == "" {
		return nil
	}
	var rec model.OrganizeRecord
	err := model.DB.
		Select("id, tmdb_id, media_type, category, target_dir, target_cid, lib_id, lib_cid, updated_at").
		Where("tmdb_id = ? AND media_type = ? AND status = ? AND source_kind = ?",
			tmdbID, mediaType, "success", "dir").
		Order("updated_at DESC, id DESC").
		First(&rec).Error
	if err != nil || rec.TargetDir == "" {
		return nil // 没整理过，或记录缺目标目录
	}

	// 守卫：库还在不在（V2 有 LibID 认 ID；老记录认 LibCid / 空串=主库）
	libs := loadLibraries()
	if len(libs) == 0 {
		return nil
	}
	libFound := false
	var lib model.Library
	if rec.LibID != 0 {
		for _, l := range libs {
			if l.ID == rec.LibID {
				lib, libFound = l, true
				break
			}
		}
	} else {
		key := strings.TrimSpace(rec.LibCid)
		for _, l := range libs {
			if (key == "" && l.Account == acctMain) || (key != "" && libKeyOf(l) == key) {
				lib, libFound = l, true
				break
			}
		}
	}
	if !libFound {
		log.Printf("[VICETK记忆] ○ 片目 %d 的历史库已不在媒体库表，记忆失效", tmdbID)
		return nil
	}

	// 守卫：目标目录必须在库的本地根之下（Local 改过则结构对不上）
	localRoot := strings.Trim(lib.Local, "/")
	if localRoot != "" && !strings.HasPrefix(strings.Trim(rec.TargetDir, "/"), localRoot) {
		log.Printf("[VICETK记忆] ○ 片目 %d 的历史目录 %s 不在库 %s 当前本地根之下，记忆失效",
			tmdbID, rec.TargetDir, lib.Name)
		return nil
	}

	return &vicetkMemoryResult{
		Category:  rec.Category,
		TargetDir: rec.TargetDir,
		LibCid:    rec.LibCid,
		LibID:     rec.LibID,
	}
}
