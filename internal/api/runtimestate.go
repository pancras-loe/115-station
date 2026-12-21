package api

import (
	"errors"
	"strings"
	"time"

	"115-station/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ==================== 运行态水位存储（SQLite runtime_states） ====================
//
// 增量同步游标（incr-cursor）、上次同步时间（incr-last）、通道降级状态（life-endpoint）、
// Emby Webhook 观测（emby-webhook-seen）、入库通知已发台账（media-notif-sent-paths）、
// 全量统计等高频后台自动写入的数据原本与用户静态配置同存在 setting.yaml 里：
// 挂载目录一旦瞬断返回 ENOENT，后台轮询写入游标就有可能把整份 setting.yaml 覆盖清空。
//
// 现在将这些运行态水位迁入 SQLite 的 runtime_states 表：
//   - 读取：优先查 runtime_states（查到行即返回，哪怕值是空串），未命中时回退读旧的 setting.yaml，平滑升级；
//   - 写入：只写 runtime_states（不碰 setting.yaml）；仅在 DB 为 nil（部分无库单测）时回退 Config.SaveSetting。

// isRuntimeStateKey 判断一个键是否属于已迁入 SQLite 的运行态水位
func isRuntimeStateKey(key string) bool {
	base := key
	if i := strings.IndexByte(key, '@'); i > 0 {
		base = key[:i]
	}
	switch base {
	case "incr-cursor", "incr-last", "life-endpoint", incrEmptySinceKey:
		return true
	}
	switch key {
	case embyWebhookSeenKey,
		mediaNotifSentPathsKey,
		libSyncStatsKey,
		fullLastScanKey,
		acctLibsSyncedKey,
		personFillCursorSetting,
		offlineMineKey,
		updateNotifiedKey:
		return true
	}
	return false
}

func loadRuntimeStateDB(db *gorm.DB, key string) (string, bool) {
	if db == nil || key == "" {
		return "", false
	}
	var row model.RuntimeState
	err := db.Where("key = ?", key).First(&row).Error
	if err == nil {
		return row.Value, true
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false
	}
	return "", false
}

func upsertRuntimeStateDB(db *gorm.DB, key, value string) error {
	row := model.RuntimeState{
		Key:       key,
		Value:     value,
		UpdatedAt: time.Now(),
	}
	return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error
}

// getRuntimeState 读取运行态水位：SQLite 优先，未迁入时回退 setting.yaml
func (h *Handler) getRuntimeState(key string) string {
	if v, ok := loadRuntimeStateDB(h.DB, key); ok {
		return v
	}
	return h.getSettingValue(key)
}

// saveRuntimeState 写入运行态水位：只写 SQLite，不再重写 setting.yaml。
// h.DB == nil 只可能出现在不建库的单测里，此时回退 h.Config.SaveSetting
func (h *Handler) saveRuntimeState(key, value string) error {
	if h.DB != nil {
		return upsertRuntimeStateDB(h.DB, key, value)
	}
	if h.Config != nil {
		return h.Config.SaveSetting(key, value)
	}
	return nil
}

// getRuntimeStateGlobal 包级调用方（无 Handler）读取运行态水位
func getRuntimeStateGlobal(key string) string {
	if db := model.DB; db != nil {
		if v, ok := loadRuntimeStateDB(db, key); ok {
			return v
		}
	}
	return settingValueCompat(key)
}

// saveRuntimeStateGlobal 包级调用方（无 Handler）写入运行态水位
func saveRuntimeStateGlobal(key, value string) error {
	if db := model.DB; db != nil {
		return upsertRuntimeStateDB(db, key, value)
	}
	if notifyConfigSource != nil {
		return notifyConfigSource.SaveSetting(key, value)
	}
	return nil
}
