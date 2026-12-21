package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fastSettingRetries(t *testing.T) {
	t.Helper()
	old := settingRetryDelays
	settingRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { settingRetryDelays = old })
}

func newTestConfig(t *testing.T) *Config {
	t.Helper()
	dir := t.TempDir()
	return &Config{ConfigDir: dir, DataDir: dir}
}

// 损坏的 setting.yaml：保存必须中止且原文件一字不动——
// 此前会拿空表覆盖，把其他所有配置一键清空
func TestSaveSettingCorruptFileNoOverwrite(t *testing.T) {
	c := newTestConfig(t)
	corrupt := "org-basic: '{\"pending\":\"1\"}\n  bad: [unclosed"
	if err := os.WriteFile(c.SettingFile(), []byte(corrupt), 0644); err != nil {
		t.Fatal(err)
	}
	err := c.SaveSetting("demo", `{"a":1}`)
	if err == nil {
		t.Fatal("损坏文件上保存应报错")
	}
	if !strings.Contains(err.Error(), "中止保存") {
		t.Errorf("错误信息应说明已中止: %v", err)
	}
	b, _ := os.ReadFile(c.SettingFile())
	if string(b) != corrupt {
		t.Errorf("原文件被改动：\n%q\n%q", corrupt, string(b))
	}
}

// 正常路径：保存保留其他键
func TestSaveSettingKeepsOtherKeys(t *testing.T) {
	c := newTestConfig(t)
	if err := c.SaveSetting("org-basic", `{"pending":"1"}`); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveSetting("demo", `{"endpoint":"h"}`); err != nil {
		t.Fatal(err)
	}
	if v := c.GetSetting("org-basic"); v != `{"pending":"1"}` {
		t.Errorf("org-basic 丢失: %q", v)
	}
	if v := c.GetSetting("demo"); v != `{"endpoint":"h"}` {
		t.Errorf("demo 丢失: %q", v)
	}
	// 文件不存在时首存成功
	c2 := &Config{ConfigDir: filepath.Join(t.TempDir()), DataDir: ""}
	if err := c2.SaveSetting("k", "v"); err != nil {
		t.Fatalf("首次保存: %v", err)
	}
	if c2.GetSetting("k") != "v" {
		t.Error("首存读取失败")
	}
}

// 挂载目录瞬间报 ENOENT：已存在配置时严禁拿空表覆盖重建
func TestSaveSettingMissingAfterKnownAborts(t *testing.T) {
	fastSettingRetries(t)
	c := newTestConfig(t)
	if err := c.SaveSetting("org-basic", `{"pending":"1"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.SettingFile()); err != nil {
		t.Fatal(err)
	}
	err := c.SaveSetting("incr-cursor", `{"from_id":"99"}`)
	if err == nil || !strings.Contains(err.Error(), "中止保存") {
		t.Fatalf("文件突然消失时保存应中止，实际: %v", err)
	}
	if _, statErr := os.Stat(c.SettingFile()); !os.IsNotExist(statErr) {
		t.Fatalf("中止保存后不应重建 setting.yaml，stat=%v", statErr)
	}
}

// 0 字节空文件：已存在配置时严禁当空表覆盖
func TestSaveSettingEmptyFileAfterKnownAborts(t *testing.T) {
	fastSettingRetries(t)
	c := newTestConfig(t)
	if err := c.SaveSetting("org-basic", `{"pending":"1"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.SettingFile(), nil, 0644); err != nil {
		t.Fatal(err)
	}
	err := c.SaveSetting("demo", `{"a":1}`)
	if err == nil || !strings.Contains(err.Error(), "中止保存") {
		t.Fatalf("0 字节文件保存应中止，实际: %v", err)
	}
	b, _ := os.ReadFile(c.SettingFile())
	if len(b) != 0 {
		t.Fatalf("中止后原文件不应被改写: %q", string(b))
	}
}

// 重启后的新实例遇到 setting.yaml 缺失但存在有效 setting.yaml.bak，同样拒绝覆盖
func TestSaveSettingMissingWithBackupAfterRestartAborts(t *testing.T) {
	fastSettingRetries(t)
	dir := t.TempDir()
	c1 := &Config{ConfigDir: dir, DataDir: dir}
	if err := c1.SaveSetting("full", `{"cid":"1"}`); err != nil {
		t.Fatal(err)
	}
	// 第二次写入产生 setting.yaml.bak
	if err := c1.SaveSetting("emby", `{"url":"http://x"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c1.SettingFile()); err != nil {
		t.Fatal(err)
	}
	// 模拟重启：全新 Config 实例
	c2 := &Config{ConfigDir: dir, DataDir: dir}
	err := c2.SaveSetting("incr-cursor", `{"from_id":"1"}`)
	if err == nil || !strings.Contains(err.Error(), "中止保存") {
		t.Fatalf("存在有效备份时缺失主文件应中止保存，实际: %v", err)
	}
}

// 已知配置项突然减少时熔断中止
func TestSaveSettingKeyLossGuardAborts(t *testing.T) {
	fastSettingRetries(t)
	c := newTestConfig(t)
	if err := c.SaveSettings(map[string]string{"a": "1", "b": "2"}); err != nil {
		t.Fatal(err)
	}
	// 模拟外部读到不完整/过旧快照
	if err := os.WriteFile(c.SettingFile(), []byte("a: \"1\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	err := c.SaveSetting("c", "3")
	if err == nil || !strings.Contains(err.Error(), "中止保存") {
		t.Fatalf("缺少已知键时应中止保存，实际: %v", err)
	}
}

// 挂载极短瞬断在重试窗口内恢复时，应正常保留旧配置并保存成功
func TestSaveSettingTransientENOENTRecoversOnRetry(t *testing.T) {
	old := settingRetryDelays
	settingRetryDelays = []time.Duration{20 * time.Millisecond, 50 * time.Millisecond}
	t.Cleanup(func() { settingRetryDelays = old })

	c := newTestConfig(t)
	if err := c.SaveSetting("org-basic", `{"pending":"1"}`); err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(c.SettingFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.SettingFile()); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		_ = os.WriteFile(c.SettingFile(), orig, 0644)
	}()
	if err := c.SaveSetting("demo", `{"ok":true}`); err != nil {
		t.Fatalf("瞬断恢复后应保存成功，实际: %v", err)
	}
	if v := c.GetSetting("org-basic"); v != `{"pending":"1"}` {
		t.Fatalf("原有配置丢失: %q", v)
	}
	if v := c.GetSetting("demo"); v != `{"ok":true}` {
		t.Fatalf("新配置未写入: %q", v)
	}
}

// 正常更新时自动维护 setting.yaml.bak 为上一次有效版本
func TestSaveSettingMaintainsBackupFile(t *testing.T) {
	c := newTestConfig(t)
	if err := c.SaveSetting("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveSetting("b", "2"); err != nil {
		t.Fatal(err)
	}
	bak, err := os.ReadFile(c.SettingBackupFile())
	if err != nil {
		t.Fatalf("未生成 setting.yaml.bak: %v", err)
	}
	if !strings.Contains(string(bak), "a:") || strings.Contains(string(bak), "b:") {
		t.Fatalf("setting.yaml.bak 应保存上一版内容，实际:\n%s", string(bak))
	}
}
