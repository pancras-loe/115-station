package api

// ==================== P5 一期：apply-defaults 状态读写 ====================
//
// 规格 §5：state 键 emby_lib_defaults，一期只用到 libs[ItemId].applied /
// applied_at / template_version；enabled / interval_min 本期就落（值为 false / 5
// —— enabled 占位 false 是 Q-4 裁决：一期 tick 不存在，「enabled=true」对用户
// 是谎言）。二期加 tick 时直接读同一份，三分判定（unchanged/drifted/new）与
// 手动期无缝衔接。
//
// 写盘纪律：SaveSetting 整文件重写（config 层自带互斥+原子 rename），只在
// state 真变了才写。

import (
	"encoding/json"
	"errors"
	"time"

	"115-station/internal/config"
)

// embyLibDefaultsStateKey state 落 setting.yaml 的键
const embyLibDefaultsStateKey = "emby_lib_defaults"

// embyLibDefaultsState emby_lib_defaults 的结构（规格 §5）
type embyLibDefaultsState struct {
	Enabled         bool                          `json:"enabled"`          // 一期恒 false（Q-4）；二期 tick 读
	IntervalMin     int                           `json:"interval_min"`     // 一期落 5；二期 tick 读
	TemplateVersion int                           `json:"template_version"` // 当前模板版本（=2）
	Libs            map[string]embyLibDefaultsLib `json:"libs"`             // ItemId → 应用记录
}

// embyLibDefaultsLib 单库应用记录
type embyLibDefaultsLib struct {
	Applied    map[string]any `json:"applied"`     // 受管字段指纹（appliedFingerprint 输出）
	AppliedAt  time.Time      `json:"applied_at"`  // 最近一次应用时刻
	TemplateAt int            `json:"template_at"` // 应用时使用的模板版本
}

// errTickNotImplemented 二期 tick 的三分判定函数：一期签名先定义、实现留空
var errTickNotImplemented = errors.New("自动应用（tick）二期开放")

// loadEmbyDefaultsState 读 state（无记录返回零值结构，Enabled=false）
func loadEmbyDefaultsState(cfg *config.Config) embyLibDefaultsState {
	out := embyLibDefaultsState{Libs: map[string]embyLibDefaultsLib{}}
	if cfg == nil {
		return out
	}
	raw := cfg.GetSetting(embyLibDefaultsStateKey)
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out.Libs == nil {
		out.Libs = map[string]embyLibDefaultsLib{}
	}
	return out
}

// saveEmbyDefaultsState 写 state（只在内容真变了才写盘——写盘纪律）
func saveEmbyDefaultsState(cfg *config.Config, st embyLibDefaultsState) error {
	if cfg == nil {
		return nil
	}
	old := loadEmbyDefaultsState(cfg)
	oldJSON, _ := json.Marshal(old)
	newJSON, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if string(oldJSON) == string(newJSON) {
		return nil
	}
	return cfg.SaveSetting(embyLibDefaultsStateKey, string(newJSON))
}

// classifyLibraryDefaults 二期 tick 的三分判定（unchanged/drifted/new）。
// 一期手动模式不调用此函数——它只是签名先定义、实现留空（规格 §6：
// "tick 的三分判定函数签名先定义、实现留空返回 ErrNotImplemented，二期填"）
func classifyLibraryDefaults(fingerprint map[string]any, st embyLibDefaultsState, itemID string) (string, error) {
	return "", errTickNotImplemented
}
