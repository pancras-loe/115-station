package api

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"115-station/internal/config"
	"115-station/internal/model"
)

func newRuntimeStateTestHandler(t *testing.T) *Handler {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{ConfigDir: dir, DataDir: dir}
	db, err := model.InitDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	prevDB := model.DB
	prevCfg := notifyConfigSource
	model.DB = db
	notifyConfigSource = cfg
	t.Cleanup(func() {
		model.DB = prevDB
		notifyConfigSource = prevCfg
		if s, err := db.DB(); err == nil {
			_ = s.Close()
		}
	})
	return &Handler{DB: db, Config: cfg}
}

// 运行态水位写入 SQLite，绝不触碰 setting.yaml
func TestRuntimeStateWritesToSQLiteNotSettingYAML(t *testing.T) {
	h := newRuntimeStateTestHandler(t)
	if err := h.Config.SaveSetting("full", `{"cid":"123"}`); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(h.Config.SettingFile())
	if err != nil {
		t.Fatal(err)
	}

	pairs := map[string]string{
		"incr-cursor":           `{"from_id":"9001","from_time":1700000000}`,
		"incr-cursor@2":         `{"from_id":"9002","from_time":1700000001}`,
		"incr-last":             "1700000123",
		"life-endpoint":         `{"proapi_405":1}`,
		embyWebhookSeenKey:      `{"any":1700000200}`,
		libSyncStatsKey:         `{"123":{"ok":true}}`,
		fullLastScanKey:         `{"at":1700000300,"video_ext":[".mkv"]}`,
		acctLibsSyncedKey:       "1700000400",
		personFillCursorSetting: "42",
		offlineMineKey:          `{"hash1":1700000500}`,
	}
	for k, v := range pairs {
		if err := h.saveRuntimeState(k, v); err != nil {
			t.Fatalf("saveRuntimeState(%s): %v", k, err)
		}
		if got := h.getRuntimeState(k); got != v {
			t.Fatalf("getRuntimeState(%s) = %q, want %q", k, got, v)
		}
	}
	if err := saveRuntimeStateGlobal(mediaNotifSentPathsKey, `{"items":[{"p":"a/b","t":1700000600}]}`); err != nil {
		t.Fatal(err)
	}
	if err := saveRuntimeStateGlobal(updateNotifiedKey, "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if got := getRuntimeStateGlobal(updateNotifiedKey); got != "v1.2.3" {
		t.Fatalf("update_notified = %q", got)
	}
	// GET /config/setting 内部走的 settingValueRaw 对运行态键也应直接读到 SQLite 新值
	if got := h.settingValueRaw(fullLastScanKey); got != pairs[fullLastScanKey] {
		t.Fatalf("settingValueRaw(full_last_scan) = %q, want %q", got, pairs[fullLastScanKey])
	}

	after, err := os.ReadFile(h.Config.SettingFile())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("写入运行态水位不应改动 setting.yaml:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// 平滑迁移：旧版本留在 setting.yaml 的运行态键可读到，更新后写进 SQLite 且不再改动 setting.yaml
func TestRuntimeStateFallsBackToLegacySettingYAML(t *testing.T) {
	h := newRuntimeStateTestHandler(t)
	legacyCur := `{"from_id":"100","from_time":1700000000}`
	if err := h.Config.SaveSetting("incr-cursor", legacyCur); err != nil {
		t.Fatal(err)
	}
	if got := h.getRuntimeState("incr-cursor"); got != legacyCur {
		t.Fatalf("未迁入前应回退读旧 setting.yaml，got=%q", got)
	}

	newCur := `{"from_id":"200","from_time":1700000500}`
	if err := h.saveRuntimeState("incr-cursor", newCur); err != nil {
		t.Fatal(err)
	}
	if got := h.getRuntimeState("incr-cursor"); got != newCur {
		t.Fatalf("写入后应读到新值，got=%q", got)
	}
	// 旧 setting.yaml 保持原样（没有被重写）
	if got := h.Config.GetSetting("incr-cursor"); got != legacyCur {
		t.Fatalf("setting.yaml 不应被覆盖，got=%q", got)
	}
}

// 显式清空（写空串，例如 incr-empty-since）后不应再回退读到旧 setting.yaml
func TestRuntimeStateEmptyValueShadowsLegacyYAML(t *testing.T) {
	h := newRuntimeStateTestHandler(t)
	if err := h.Config.SaveSetting(incrEmptySinceKey, `{"999":1700000000}`); err != nil {
		t.Fatal(err)
	}
	if err := h.saveRuntimeState(incrEmptySinceKey, ""); err != nil {
		t.Fatal(err)
	}
	if got := h.getRuntimeState(incrEmptySinceKey); got != "" {
		t.Fatalf("清空后应返回空串，不应回退旧值，got=%q", got)
	}
}
