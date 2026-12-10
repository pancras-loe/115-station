package api

// ==================== P5 一期：apply-defaults 状态读写 ====================
//
// 规格 §5：state 键 emby_lib_defaults，一期只用到 libs[ItemId].applied /
// applied_at / template_version；enabled / interval_min 控制新建库自动套模板，
// 默认开启、间隔 5 分钟。用户可在设置中关闭；二期 tick 直接读同一份，三分判定
//（unchanged/drifted/new）与手动期无缝衔接。
//
// 写盘纪律：SaveSetting 整文件重写（config 层自带互斥+原子 rename），只在
// state 真变了才写。

import (
	"encoding/json"
	"time"

	"115-station/internal/config"
)

// embyLibDefaultsStateKey state 落 setting.yaml 的键
const embyLibDefaultsStateKey = "emby_lib_defaults"

// embyLibDefaultsState emby_lib_defaults 的结构（规格 §5）
type embyLibDefaultsState struct {
	Enabled         bool                          `json:"enabled"`          // 新库自动套模板开关，默认开启
	IntervalMin     int                           `json:"interval_min"`     // 检查间隔（分钟），默认 5
	TemplateVersion int                           `json:"template_version"` // 当前模板版本（=2）
	Libs            map[string]embyLibDefaultsLib `json:"libs"`             // ItemId → 应用记录
}

// embyLibDefaultsLib 单库应用记录
type embyLibDefaultsLib struct {
	Applied    map[string]any `json:"applied"`     // 受管字段指纹（appliedFingerprint 输出）
	AppliedAt  time.Time      `json:"applied_at"`  // 最近一次应用时刻
	TemplateAt int            `json:"template_at"` // 应用时使用的模板版本
}

// errTickNotImplemented 已废弃（二期 tick 落地后无引用，保留占位注释说明历史）；
// 三分判定 classifyLibraryDefaults 的真身移到 embylibdefaultstick.go

// loadEmbyDefaultsState 读 state；未配置时自动套模板默认开启。
func loadEmbyDefaultsState(cfg *config.Config) embyLibDefaultsState {
	out := embyLibDefaultsState{Enabled: true, IntervalMin: embyDefaultsTickDefaultInterval, Libs: map[string]embyLibDefaultsLib{}}
	if cfg == nil {
		return out
	}
	raw := cfg.GetSetting(embyLibDefaultsStateKey)
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out.IntervalMin < embyDefaultsTickMinInterval {
		out.IntervalMin = embyDefaultsTickDefaultInterval
	}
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
