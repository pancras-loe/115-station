package config

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

// ===== 路径辅助 =====

func (c *Config) AuthFile() string {
	return filepath.Join(c.ConfigDir, "auth.yaml")
}

func (c *Config) CookieFile() string {
	return filepath.Join(c.ConfigDir, "115-cookie.txt")
}

func (c *Config) SettingFile() string {
	return filepath.Join(c.ConfigDir, "setting.yaml")
}

func (c *Config) SettingBackupFile() string {
	return filepath.Join(c.ConfigDir, "setting.yaml.bak")
}

// ===== 管理员账号（auth.yaml）=====
//
// 账号来源：环境变量 AUTH_USER / AUTH_PASSWORD（推荐，容器部署在 compose 里
// 写死）> 已有 auth.yaml（历史保留）> 启动时自动生成随机密码并打印日志。
// 网页注册功能已移除——首次账号一律来自环境变量或启动日志

type AuthConfig struct {
	Username     string `yaml:"username"`
	PasswordHash string `yaml:"password_hash"`
	// OtpSecret 二步验证（TOTP）密钥，base32；空 = 未开启。
	// 只在网页「系统配置 → 登录安全」里绑定 / 解绑，环境变量同步密码时原样保留
	OtpSecret string `yaml:"otp_secret,omitempty"`
}

// IsAuthExists 检查是否已有管理员
func (c *Config) IsAuthExists() bool {
	_, err := os.Stat(c.AuthFile())
	return err == nil
}

// EnsureAdmin 保证存在可用管理员：环境变量优先（每次启动同步一次，改环境
// 变量即改密码）；否则沿用 auth.yaml；都没有则生成随机密码落盘并打印日志
func (c *Config) EnsureAdmin() error {
	// 丢了验证器（换手机没迁移）时的唯一出路：容器加 AUTH_OTP_RESET=true 重启一次，
	// 关掉二步验证后再去掉这个变量。不提供网页上的绕过入口
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("AUTH_OTP_RESET"))); v == "true" || v == "1" {
		if auth, err := c.LoadAuth(); err == nil && auth.OtpSecret != "" {
			if err := c.SetAuthOtp(""); err != nil {
				return err
			}
			log.Println("[账号] ✓ 已按 AUTH_OTP_RESET 关闭二步验证，请去掉该环境变量后再重启")
		}
	}
	envUser := strings.TrimSpace(os.Getenv("AUTH_USER"))
	envPass := os.Getenv("AUTH_PASSWORD")
	if envUser != "" && envPass != "" {
		// 环境变量即权威：与 auth.yaml 不一致时静默同步（改 env 即改密）
		if auth, err := c.LoadAuth(); err != nil || auth.Username != envUser ||
			!c.VerifyAuth(envUser, envPass) {
			if err := c.SaveAuth(envUser, envPass); err != nil {
				return err
			}
			log.Println("[账号] ✓ 管理员账号已按环境变量 AUTH_USER/AUTH_PASSWORD 设置")
		}
		return nil
	}
	if c.IsAuthExists() {
		return nil // 历史账号继续有效
	}
	// 首次部署且未配置环境变量：生成随机凭据（用户名 admin，密码随机 12 位）
	pass := randomPassword(12)
	if err := c.SaveAuth("admin", pass); err != nil {
		return err
	}
	log.Printf("════════════════════════════════════════════════")
	log.Printf("  首次启动：已生成管理员账号（请立即查看并记录）")
	log.Printf("  用户名：admin")
	log.Printf("  密码：%s", pass)
	log.Printf("  建议在 docker-compose 中配置 AUTH_USER / AUTH_PASSWORD 固定账号")
	log.Printf("════════════════════════════════════════════════")
	return nil
}

// randomPassword 生成无易混淆字符的随机密码
func randomPassword(n int) string {
	const charset = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	for i := range b {
		idx, _ := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		b[i] = charset[idx.Int64()]
	}
	return string(b)
}

// LoadAuth 读取管理员配置
func (c *Config) LoadAuth() (*AuthConfig, error) {
	data, err := os.ReadFile(c.AuthFile())
	if err != nil {
		return nil, err
	}
	var auth AuthConfig
	if err := yaml.Unmarshal(data, &auth); err != nil {
		return nil, err
	}
	return &auth, nil
}

// SaveAuth 保存管理员配置（密码会被 bcrypt 哈希）
func (c *Config) SaveAuth(username, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	auth := AuthConfig{
		Username:     username,
		PasswordHash: string(hash),
	}
	// 改密码（环境变量同步）不能顺手把二步验证关掉
	if old, err := c.LoadAuth(); err == nil {
		auth.OtpSecret = old.OtpSecret
	}
	data, err := yaml.Marshal(&auth)
	if err != nil {
		return err
	}
	return os.WriteFile(c.AuthFile(), data, 0600)
}

// UpdateAuthUsername 只改用户名，保留原密码哈希
func (c *Config) UpdateAuthUsername(newUsername string) error {
	auth, err := c.LoadAuth()
	if err != nil {
		return err
	}
	auth.Username = newUsername
	data, err := yaml.Marshal(&auth)
	if err != nil {
		return err
	}
	return os.WriteFile(c.AuthFile(), data, 0600)
}

// SetAuthOtp 写入 / 清除二步验证密钥，保留账号与密码哈希
func (c *Config) SetAuthOtp(secret string) error {
	auth, err := c.LoadAuth()
	if err != nil {
		return err
	}
	auth.OtpSecret = secret
	data, err := yaml.Marshal(&auth)
	if err != nil {
		return err
	}
	return os.WriteFile(c.AuthFile(), data, 0600)
}

// VerifyAuth 验证账号密码
func (c *Config) VerifyAuth(username, password string) bool {
	auth, err := c.LoadAuth()
	if err != nil {
		return false
	}
	if auth.Username != username {
		return false
	}
	// 兼容明文密码（旧版本迁移）
	if auth.PasswordHash == "" || !strings.HasPrefix(auth.PasswordHash, "$2") {
		return auth.PasswordHash == password
	}
	return bcrypt.CompareHashAndPassword([]byte(auth.PasswordHash), []byte(password)) == nil
}

// ResetAuth 删除管理员文件（重置密码，不丢其他数据）
func (c *Config) ResetAuth() error {
	return os.Remove(c.AuthFile())
}

// ===== 115 Cookie（115-cookie.txt）=====

// LoadCookie 读取 115 Cookie
func (c *Config) LoadCookie() (string, error) {
	data, err := os.ReadFile(c.CookieFile())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// SaveCookie 写入 115 Cookie
func (c *Config) SaveCookie(cookie string) error {
	return os.WriteFile(c.CookieFile(), []byte(cookie), 0600)
}

// ===== 附加 115 账号的 Cookie（115-cookie-{id}.txt，MULTI-ACCOUNT-PLAN.md §4.2）=====
// 主号仍是 115-cookie.txt。放在配置目录第一层，备份（只打包第一层）自动带上

// CookieFileOf 附加账号的 Cookie 文件
func (c *Config) CookieFileOf(id uint) string {
	return filepath.Join(c.ConfigDir, fmt.Sprintf("115-cookie-%d.txt", id))
}

// LoadCookieOf 读取附加账号的 Cookie
func (c *Config) LoadCookieOf(id uint) (string, error) {
	data, err := os.ReadFile(c.CookieFileOf(id))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// SaveCookieOf 写入附加账号的 Cookie
func (c *Config) SaveCookieOf(id uint, cookie string) error {
	return os.WriteFile(c.CookieFileOf(id), []byte(cookie), 0600)
}

// RemoveCookieOf 删除附加账号的 Cookie 文件（删账号时）
func (c *Config) RemoveCookieOf(id uint) error {
	if err := os.Remove(c.CookieFileOf(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Load115Device 读取 115 登录设备类型（115-device.txt）
func (c *Config) Load115Device() string {
	data, err := os.ReadFile(filepath.Join(c.ConfigDir, "115-device.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// Save115Device 写入 115 登录设备类型
func (c *Config) Save115Device(device string) error {
	return os.WriteFile(filepath.Join(c.ConfigDir, "115-device.txt"), []byte(device), 0644)
}

// ===== 115 开放平台 Token（115-open-token.yaml）=====

// OpenToken 115 开放平台 OAuth 凭证
type OpenToken struct {
	AppID        string `yaml:"app_id"`
	AccessToken  string `yaml:"access_token"`
	RefreshToken string `yaml:"refresh_token"`
	ExpiresAt    int64  `yaml:"expires_at"` // unix 秒
}

// OpenTokenFile token 文件路径
func (c *Config) OpenTokenFile() string {
	return filepath.Join(c.ConfigDir, "115-open-token.yaml")
}

// LoadOpenToken 读取开放平台 token
func (c *Config) LoadOpenToken() (*OpenToken, error) {
	data, err := os.ReadFile(c.OpenTokenFile())
	if err != nil {
		return nil, err
	}
	var t OpenToken
	if err := yaml.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// SaveOpenToken 写入开放平台 token
func (c *Config) SaveOpenToken(t *OpenToken) error {
	data, err := yaml.Marshal(t)
	if err != nil {
		return err
	}
	return os.WriteFile(c.OpenTokenFile(), data, 0600)
}

// ClearOpenToken 清除开放平台 token（重新授权时用）
func (c *Config) ClearOpenToken() error {
	if err := os.Remove(c.OpenTokenFile()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ===== 基础配置（setting.yaml）=====

// SettingFile 通用键值配置（value 为 JSON 字符串，与前端兼容）
type SettingMap map[string]string

// settingRetryDelays 写入前读盘遇到瞬态异常（挂载抖动 ENOENT / 临时 IO 错误）时的退避重试间隔。
// 做成变量以便单测缩短等待
var settingRetryDelays = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}

// settingsCorruptLog 配置文件损坏告警只发一次（读热路径不刷屏）
var settingsCorruptLog sync.Once

// writeFileAtomic 写临时文件 + fsync + 原子替换：进程被强杀或断电时不会留下 0 字节或半截文件
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (c *Config) recordKnownKeysLocked(s SettingMap) {
	if len(s) == 0 {
		return
	}
	c.settingsKnown = true
	if c.knownSettingKeys == nil {
		c.knownSettingKeys = make(map[string]struct{}, len(s))
	}
	for k := range s {
		c.knownSettingKeys[k] = struct{}{}
	}
}

func (c *Config) hasBackupNonEmpty() bool {
	info, err := os.Stat(c.SettingBackupFile())
	return err == nil && info.Size() > 0
}

// readSettingDisk 从磁盘读取并解析 setting.yaml（不持锁，不吞 os.IsNotExist）
func (c *Config) readSettingDisk() (SettingMap, []byte, error) {
	data, err := os.ReadFile(c.SettingFile())
	if err != nil {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return SettingMap{}, data, nil
	}
	var s SettingMap
	if err := yaml.Unmarshal(data, &s); err != nil {
		// 文件损坏（半截写入/磁盘问题）：读侧全部回空、写侧禁止覆盖——
		// 只报一次，避免 GetSetting 热路径刷日志
		settingsCorruptLog.Do(func() {
			log.Printf("[配置] ⚠ setting.yaml 解析失败（%v），全部配置读取回空；已禁止覆盖保存防二次丢失，请从系统备份恢复后重启", err)
		})
		return nil, data, err
	}
	if s == nil {
		s = SettingMap{}
	}
	return s, data, nil
}

// LoadSettings 读取所有配置
func (c *Config) LoadSettings() (SettingMap, error) {
	s, _, err := c.readSettingDisk()
	if err != nil {
		if os.IsNotExist(err) {
			return SettingMap{}, nil
		}
		return nil, err
	}
	if len(s) > 0 {
		c.settingsMu.Lock()
		c.recordKnownKeysLocked(s)
		c.settingsMu.Unlock()
	}
	return s, nil
}

// loadSettingsForSaveLocked 写入前读取现有配置，带瞬态抖动重试与防覆盖清空守卫。
//
// 曾发生过 Docker/NAS 挂载瞬断返回 ENOENT（或断电留下 0 字节文件），被误当成首次启动、
// 拿空表覆盖整份 setting.yaml 的事故。这里四重防线：
//  1. 配置目录本身不可访问时中止；
//  2. 本进程已见过非空配置，或同目录存在非空 setting.yaml.bak 时，ENOENT / 空文件一律视为异常并中止；
//  3. setting.yaml 只有增改没有删 key，读出的键若少了已知键，直接熔断中止；
//  4. 遇到瞬态异常先做短退避重试，扛过短暂挂载抖动。
func (c *Config) loadSettingsForSaveLocked() (SettingMap, []byte, error) {
	var lastErr error
	for attempt := 0; attempt <= len(settingRetryDelays); attempt++ {
		if attempt > 0 {
			time.Sleep(settingRetryDelays[attempt-1])
		}
		s, raw, err := c.readSettingDisk()
		if err != nil {
			if os.IsNotExist(err) {
				if _, statErr := os.Stat(c.ConfigDir); statErr != nil {
					lastErr = fmt.Errorf("配置目录不可访问，为防覆盖丢失已中止保存: %w", statErr)
					continue
				}
				if c.settingsKnown {
					lastErr = fmt.Errorf("setting.yaml 意外消失（可能挂载目录瞬断），为防覆盖丢失已中止保存")
					continue
				}
				if c.hasBackupNonEmpty() {
					lastErr = fmt.Errorf("setting.yaml 缺失但存在有效备份 setting.yaml.bak，为防覆盖丢失已中止保存")
					continue
				}
				return SettingMap{}, nil, nil
			}
			lastErr = fmt.Errorf("读取现有配置失败，为防覆盖丢失已中止保存: %w", err)
			continue
		}
		if len(s) == 0 {
			if c.settingsKnown || c.hasBackupNonEmpty() {
				lastErr = fmt.Errorf("setting.yaml 为空（可能磁盘或挂载异常），为防覆盖丢失已中止保存")
				continue
			}
			return s, raw, nil
		}
		if c.settingsKnown && len(c.knownSettingKeys) > 0 {
			missing := 0
			for k := range c.knownSettingKeys {
				if _, ok := s[k]; !ok {
					missing++
				}
			}
			if missing > 0 {
				lastErr = fmt.Errorf("setting.yaml 缺少 %d 个已知配置项（当前 %d 项，已知至少 %d 项），为防覆盖丢失已中止保存",
					missing, len(s), len(c.knownSettingKeys))
				continue
			}
		}
		return s, raw, nil
	}
	return nil, nil, lastErr
}

// GetSetting 读取单个配置
func (c *Config) GetSetting(key string) string {
	s, err := c.LoadSettings()
	if err != nil {
		return ""
	}
	return s[key]
}

// saveSettingsLocked 原子写入配置并在覆盖前维护一份滚动备份 setting.yaml.bak
func (c *Config) saveSettingsLocked(kv map[string]string) error {
	s, oldRaw, err := c.loadSettingsForSaveLocked()
	if err != nil {
		return err
	}
	for k, v := range kv {
		s[k] = v
	}
	data, err := yaml.Marshal(&s)
	if err != nil {
		return err
	}
	if len(oldRaw) > 0 && !bytes.Equal(oldRaw, data) {
		if berr := writeFileAtomic(c.SettingBackupFile(), oldRaw, 0644); berr != nil {
			log.Printf("[配置] ○ 写入 setting.yaml.bak 失败: %v", berr)
		}
	}
	if err := writeFileAtomic(c.SettingFile(), data, 0644); err != nil {
		return err
	}
	c.recordKnownKeysLocked(s)
	return nil
}

// SaveSetting 保存单个配置（保留其他配置）。临时文件+fsync+rename 原子落盘：
// 进程中途被杀/断电不会留下截断或 0 字节的 setting.yaml。
// 读失败（文件损坏、挂载瞬断 ENOENT、空文件或已知键缺失）绝不拿空表覆盖——
// 直接中止保存并报错，原始文件与 setting.yaml.bak 保留待恢复
func (c *Config) SaveSetting(key, value string) error {
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	return c.saveSettingsLocked(map[string]string{key: value})
}

// SaveSettings 一次保存几个配置，同一次原子落盘：要么全写进去，要么一个都没变。
// 几个 key 互相引用时用它（媒体库卡片同时改 full / staging_libs / subscribe），
// 逐个 SaveSetting 的话中途失败会留下互相指着不存在的东西的配置
func (c *Config) SaveSettings(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	return c.saveSettingsLocked(kv)
}

// EnsureConfigDir 确保配置目录存在
func (c *Config) EnsureConfigDir() error {
	return os.MkdirAll(c.ConfigDir, 0755)
}

// ConfigSummary 返回配置目录用于日志
func (c *Config) ConfigSummary() string {
	return fmt.Sprintf("配置目录: %s, 数据目录: %s", c.ConfigDir, c.DataDir)
}
