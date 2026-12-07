package api

// VICETK: 角色名中文化测试（roletranslate.go）
//
// 覆盖：缓存命中不调 AI、失败退避、已中文不翻、开关关闭零开销、批量翻译应用。
// AI 网络调用在测试里靠「未配置 AI 地址」自然短路（cfg 为 nil），不 mock HTTP。

import (
	"path/filepath"
	"testing"
	"time"

	"115-station/internal/model"
)

func vicetkRoleTestDB(t *testing.T) {
	t.Helper()
	prev := model.DB
	t.Cleanup(func() { model.DB = prev })
	db, err := model.InitDB(filepath.Join(t.TempDir(), "role.db"))
	if err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	model.DB = db
	// SQLite 连接不关会导致 t.TempDir() 清理失败（Windows 文件占用）
	t.Cleanup(func() {
		if sqlDB, e := db.DB(); e == nil {
			sqlDB.Close()
		}
	})
	// AI 配置缓存必须清掉，否则上一个测试的配置会串进来
	invalidateAICfgCache()
	t.Cleanup(invalidateAICfgCache)
}

func vicetkRoleEnable(t *testing.T, on bool) {
	t.Helper()
	v := "off"
	if on {
		v = "on"
	}
	model.DB.Create(&model.Setting{Key: vicetkRoleTranslateSetting, Value: v})
}

func TestVicetkRoleTranslateDisabledByDefault(t *testing.T) {
	vicetkRoleTestDB(t)
	actors := []nfoActor{{Name: "Tom Hanks", Role: "Forrest Gump"}}
	got := applyVicetkZhRoles(actors)
	if got[0].Role != "Forrest Gump" {
		t.Errorf("开关未开启时应原样返回，得到 %q", got[0].Role)
	}
	if vicetkRoleTranslateEnabled() {
		t.Error("没写开关 Setting 时应默认关闭")
	}
}

func TestVicetkRoleTranslateEnabledNoAIKeepsOriginal(t *testing.T) {
	vicetkRoleTestDB(t)
	vicetkRoleEnable(t, true)
	// AI 未配置 → vicetkTranslateBatch 直接记账退避，角色保持原文
	actors := []nfoActor{{Name: "Tom Hanks", Role: "Forrest Gump", TmdbID: "1"}}
	got := applyVicetkZhRoles(actors)
	if got[0].Role != "Forrest Gump" {
		t.Errorf("AI 未配置应保持原文，得到 %q", got[0].Role)
	}
	// 退避行应已落库
	var row model.VicetkRoleMeta
	if err := model.DB.Where("character = ?", "Forrest Gump").First(&row).Error; err != nil {
		t.Fatalf("失败应记入退避缓存: %v", err)
	}
	if row.ZhRole != "" {
		t.Errorf("退避行的 ZhRole 应为空: %+v", row)
	}
}

func TestVicetkRoleCacheHitSkipsAI(t *testing.T) {
	vicetkRoleTestDB(t)
	vicetkRoleEnable(t, true)
	// 预置缓存：已成功翻译过的角色
	model.DB.Create(&model.VicetkRoleMeta{
		TmdbID: 7, Character: "Captain America", ZhRole: "美国队长", FetchedAt: time.Now(),
	})
	needs := []vicetkRoleNeed{
		{TmdbID: 7, Character: "Captain America"},
		{TmdbID: 7, Character: "Iron Man"},
	}
	out := vicetkZhRolesFor(needs)
	if out["Captain America"] != "美国队长" {
		t.Errorf("缓存命中应返回中文: %+v", out)
	}
	// 未命中且 AI 未配置 → 空串占位（保持原文），且进了退避
	if out["Iron Man"] != "" {
		t.Errorf("AI 未配置时未命中的应保持原文: %+v", out)
	}
	var row model.VicetkRoleMeta
	if err := model.DB.Where("character = ?", "Iron Man").First(&row).Error; err != nil {
		t.Errorf("未命中应落退避缓存: %v", err)
	}
}

func TestVicetkRoleBackoffWindow(t *testing.T) {
	vicetkRoleTestDB(t)
	// 退避期内（FetchedAt 刚写）即使再查询也不产生新请求路径 —— 该角色直接跳过
	model.DB.Create(&model.VicetkRoleMeta{
		TmdbID: 9, Character: "Neo", ZhRole: "", FetchedAt: time.Now(), // 刚失败的
	})
	out := vicetkZhRolesFor([]vicetkRoleNeed{{TmdbID: 9, Character: "Neo"}})
	if out["Neo"] != "" {
		t.Errorf("退避期内应保持原文: %+v", out)
	}
	// 退避期已过的失败行应重新进入待翻列表（AI 未配置时仍失败，但行被刷新）
	model.DB.Model(&model.VicetkRoleMeta{}).
		Where("character = ?", "Neo").
		Update("fetched_at", time.Now().Add(-25*time.Hour))
	_ = vicetkZhRolesFor([]vicetkRoleNeed{{TmdbID: 9, Character: "Neo"}})
	var row model.VicetkRoleMeta
	model.DB.Where("character = ?", "Neo").First(&row)
	if time.Since(row.FetchedAt) > time.Hour {
		t.Errorf("退避过期后应刷新 FetchedAt: %+v", row)
	}
}

func TestVicetkRoleSkipsAlreadyChinese(t *testing.T) {
	vicetkRoleTestDB(t)
	out := vicetkZhRolesFor([]vicetkRoleNeed{{TmdbID: 1, Character: "阿甘"}})
	if _, inBackoff := func() (struct{}, bool) {
		var row model.VicetkRoleMeta
		err := model.DB.Where("character = ?", "阿甘").First(&row).Error
		return struct{}{}, err == nil
	}(); inBackoff {
		t.Error("已是中文的角色不该进翻译管线")
	}
	if out["阿甘"] != "" {
		t.Error("已是中文的角色不该出现在结果映射里")
	}
}

func TestVicetkApplyZhRolesFromCache(t *testing.T) {
	vicetkRoleTestDB(t)
	vicetkRoleEnable(t, true)
	model.DB.Create(&model.VicetkRoleMeta{
		TmdbID: 5, Character: "Joker", ZhRole: "小丑", FetchedAt: time.Now(),
	})
	actors := []nfoActor{
		{Name: "Heath Ledger", Role: "Joker", TmdbID: "5"},
		{Name: "Christian Bale", Role: "Batman", TmdbID: "6"},
	}
	got := applyVicetkZhRoles(actors)
	if got[0].Role != "饰 小丑" { // 2026-11-28 起默认加「饰」前缀（ETK 同款）
		t.Errorf("缓存命中应替换成中文+饰前缀: %q", got[0].Role)
	}
	if got[1].Role != "Batman" {
		t.Errorf("未命中的保持原文: %q", got[1].Role)
	}
}
