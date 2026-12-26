package api

// ==================== 栖影（hdhaven.com）：配置、资源列表、文件预览、解锁、每日签到 ====================
//
// 浏览器那一层见 hdhavenweb.go。这里是业务：
//   - 资源列表：GET /api/resources/{media_type}/{tmdb_id}，一次给出这部片（剧集含全部季）的所有分享，
//     带 pan_type（115 / magnet / ed2k / 123 / guangya）、解锁积分（unlock_points）、
//     季集范围（episode_range）、画质标签数组（video_resolution / source / video_codec / audio / subtitle_language）。
//   - 文件预览：POST /api/resources/{slug}/preview {} → data.files，不花积分就能看，
//     订阅付费解锁前按它核对缺集（同 RE0 文件预览），结果按 slug 缓存在内存。
//   - 解锁：POST /api/resources/unlock {slug} → data {url, access_code, already_owned, points_left}。
//   - 签到：POST /api/account/checkin（普通签到，不开赌狗签到 checkin/gamble）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// hdhavenCfg setting key "hdhaven"
type hdhavenCfg struct {
	Username string `json:"username"`
	Password string `json:"password"`
	AuthMode string `json:"auth_mode"` // password（空同）/ cookie / both，见 hdhavencookie.go
	Cookie   string `json:"cookie"`    // 用户自己登录后贴的
}

func hdhavenConfigured(cfg *hdhavenCfg) bool { return cfg.usePassword() || cfg.useCookie() }

func loadHdhavenCfg() *hdhavenCfg {
	cfg := &hdhavenCfg{}
	if v := settingValueCompat("hdhaven"); v != "" {
		json.Unmarshal([]byte(v), cfg)
	}
	return cfg
}

func saveHdhavenCfg(cfg *hdhavenCfg) error {
	if notifyConfigSource == nil {
		return fmt.Errorf("配置源未就绪")
	}
	b, _ := json.Marshal(cfg)
	return notifyConfigSource.SaveSetting("hdhaven", string(b))
}

// hdhavenReadyReason 能不能用。没填账号就不碰浏览器
func hdhavenReadyReason() string {
	cfg := loadHdhavenCfg()
	if !hdhavenConfigured(cfg) {
		return "未配置栖影（在设置里填账号密码或 Cookie）"
	}
	if err := hdhavenLoginBlocked(cfg); err != nil {
		return err.Error()
	}
	return re0BrowserBlocked("找资源时发现栖影要用的浏览器没装")
}

// ==================== 资源列表 ====================

// hdhavenShare 一条资源（GET /api/resources/{media_type}/{tmdb_id} 的 data[]）
type hdhavenShare struct {
	Slug             string   `json:"slug"`
	TmdbID           string   `json:"tmdb_id"`
	MediaType        string   `json:"media_type"`
	Title            string   `json:"title"`
	MediaTitle       string   `json:"media_title"`
	PanType          string   `json:"pan_type"` // 115 / magnet / ed2k / 123 / guangya
	ShareSize        string   `json:"share_size"`
	EpisodeRange     string   `json:"episode_range"`
	FileCount        int      `json:"file_count"`
	LinksCount       int      `json:"links_count"`
	VideoResolution  []string `json:"video_resolution"`
	Source           []string `json:"source"`
	SubtitleLanguage []string `json:"subtitle_language"`
	SubtitleType     []string `json:"subtitle_type"`
	Audio            []string `json:"audio"`
	AudioChannels    []string `json:"audio_channels"`
	VideoCodec       []string `json:"video_codec"`
	Remark           string   `json:"remark"`
	UnlockPoints     *int     `json:"unlock_points"`
	OriginalPoints   *int     `json:"original_points"`
	HideLink         bool     `json:"hide_link"`
	IsUnlocked       bool     `json:"is_unlocked"`
	ValidateStatus   string   `json:"validate_status"` // valid / invalid / uncertain / unsupported
	ReviewStatus     string   `json:"review_status"`
	CreatedAt        string   `json:"created_at"`
	// 免费不隐藏或已解锁时可能直接带着
	URL        string `json:"url"`
	AccessCode string `json:"access_code"`
}

func (s hdhavenShare) panKind() string {
	switch strings.ToLower(strings.TrimSpace(s.PanType)) {
	case "115", "115网盘":
		return "115"
	case "magnet", "磁力":
		return "magnet"
	case "ed2k":
		return "ed2k"
	default:
		return strings.TrimSpace(s.PanType)
	}
}

func (s hdhavenShare) owned() bool {
	if s.IsUnlocked || s.URL != "" {
		return true
	}
	if !s.HideLink && (s.UnlockPoints == nil || *s.UnlockPoints == 0) {
		return true
	}
	return false
}

func (s hdhavenShare) hasZhSub() bool {
	for _, sub := range s.SubtitleLanguage {
		low := strings.ToLower(sub)
		if strings.Contains(sub, "中") || strings.Contains(sub, "简") || strings.Contains(sub, "繁") || strings.Contains(low, "chi") || strings.Contains(low, "zh") {
			return true
		}
	}
	return false
}

var (
	hdhSeasonRangeRe = regexp.MustCompile(`(?i)S0*(\d+)\s*[-~～]\s*S0*(\d+)`)
	hdhSeasonCnRe    = regexp.MustCompile(`第\s*(\d+)\s*季`)
	hdhSeasonSRe     = regexp.MustCompile(`(?i)\bS0*(\d+)\b`)
	hdhEpRangeRe     = regexp.MustCompile(`第\s*(\d+)\s*[-~～]\s*(\d+)\s*[集话話]`)
	hdhEpAllRe       = regexp.MustCompile(`全\s*(\d+)\s*[集话話]`)
	hdhEpSingleRe    = regexp.MustCompile(`第\s*(\d+)\s*[集话話]`)
)

// hdhavenEpisodeMark 把栖影的 episode_range（如 "第1季 · 第1-16集"、"第2季 · 第6集"、"S01-S02 · 共 22 集"、"第1季 · 全16集"）
// 转成 resCoverageOf 认得出的标准季集标记（S01E01-E16 / S02E06 / S01-S02）
func hdhavenEpisodeMark(epRange string) string {
	s := strings.TrimSpace(epRange)
	if s == "" {
		return ""
	}
	if m := hdhSeasonRangeRe.FindStringSubmatch(s); len(m) == 3 {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > 0 && b >= a {
			return fmt.Sprintf("S%02d-S%02d", a, b)
		}
	}
	season := 0
	if m := hdhSeasonCnRe.FindStringSubmatch(s); len(m) == 2 {
		season, _ = strconv.Atoi(m[1])
	} else if m := hdhSeasonSRe.FindStringSubmatch(s); len(m) == 2 {
		season, _ = strconv.Atoi(m[1])
	}
	if season <= 0 {
		return ""
	}
	if m := hdhEpRangeRe.FindStringSubmatch(s); len(m) == 3 {
		lo, _ := strconv.Atoi(m[1])
		hi, _ := strconv.Atoi(m[2])
		if lo > 0 && hi > lo {
			return fmt.Sprintf("S%02dE%02d-E%02d", season, lo, hi)
		}
		if lo > 0 && hi == lo {
			return fmt.Sprintf("S%02dE%02d", season, lo)
		}
	}
	if m := hdhEpAllRe.FindStringSubmatch(s); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		if n > 1 {
			return fmt.Sprintf("S%02dE01-E%02d", season, n)
		}
		if n == 1 {
			return fmt.Sprintf("S%02dE01", season)
		}
	}
	if m := hdhEpSingleRe.FindStringSubmatch(s); len(m) == 2 {
		ep, _ := strconv.Atoi(m[1])
		if ep > 0 {
			return fmt.Sprintf("S%02dE%02d", season, ep)
		}
	}
	return fmt.Sprintf("S%02d", season)
}

// title 展示 / 解析画质用的标题：把季集放最前面，后面补上标题里没写的分辨率 / 来源 / 编码 / 音频
func (s hdhavenShare) title() string {
	name := firstNonEmpty(strings.TrimSpace(s.Title), strings.TrimSpace(s.MediaTitle))
	if s.MediaType == "tv" {
		if m := hdhavenEpisodeMark(s.EpisodeRange); m != "" && !strings.Contains(strings.ToUpper(name), m) {
			name = "[" + m + "] " + name
		}
	}
	low := strings.ToLower(name)
	var extra []string
	addTags := func(list []string) {
		for _, v := range list {
			v = strings.TrimSpace(v)
			if v == "" || strings.Contains(low, strings.ToLower(v)) {
				continue
			}
			extra = append(extra, v)
			low += " " + strings.ToLower(v)
		}
	}
	addTags(s.VideoResolution)
	addTags(s.Source)
	addTags(s.VideoCodec)
	addTags(s.Audio)
	if len(extra) == 0 {
		return name
	}
	return name + " " + strings.Join(extra, " ")
}

// parseHdhavenList /api/resources/{type}/{tmdb_id} 返回 → 有效的分享
func parseHdhavenList(raw []byte) ([]hdhavenShare, error) {
	var env struct {
		Data []hdhavenShare `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析栖影资源列表失败: %v", err)
	}
	out := make([]hdhavenShare, 0, len(env.Data))
	for _, s := range env.Data {
		if strings.TrimSpace(s.Slug) == "" {
			continue
		}
		if strings.EqualFold(s.ValidateStatus, "invalid") {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// hdhavenListShares 按 TMDB 条目列分享（必须登录）
func hdhavenListShares(mediaType string, tmdbID int) ([]hdhavenShare, error) {
	var shares []hdhavenShare
	path := fmt.Sprintf("/api/resources/%s/%d", mediaType, tmdbID)
	err := hdhavenWeb(fmt.Sprintf("查资源 %s/%d", mediaType, tmdbID), true, 90*time.Second, func(c *hdhavenCaller) error {
		raw, err := c.do("GET", path, nil)
		if err != nil {
			return err
		}
		shares, err = parseHdhavenList(raw)
		return err
	})
	return shares, err
}

// hdhavenForgetLists 解锁 / 换账号后清掉栖影的搜索缓存
func hdhavenForgetLists() {
	resCacheMu.Lock()
	for k := range resCache {
		if strings.HasPrefix(k, "hdhaven|") {
			delete(resCache, k)
		}
	}
	resCacheMu.Unlock()
}

// ==================== 文件预览（解锁前给订阅核对缺集） ====================

var errHdhavenNoPreview = errors.New("没读到栖影文件预览")

type hdhavenPreviewCacheItem struct {
	entries []shareEntry
	at      time.Time
}

var (
	hdhavenPreviewMu    sync.Mutex
	hdhavenPreviewCache = map[string]hdhavenPreviewCacheItem{}
)

const hdhavenPreviewTTL = 10 * time.Minute

func hdhavenPreviewCached(slug string) bool {
	hdhavenPreviewMu.Lock()
	defer hdhavenPreviewMu.Unlock()
	it, ok := hdhavenPreviewCache[slug]
	return ok && time.Since(it.at) < hdhavenPreviewTTL
}

// parseHdhavenPreview 解析 POST /api/resources/{slug}/preview 的返回
func parseHdhavenPreview(raw []byte) ([]shareEntry, error) {
	var env struct {
		Data struct {
			Files []json.RawMessage `json:"files"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析栖影文件预览失败: %v", err)
	}
	entries := make([]shareEntry, 0, len(env.Data.Files))
	for i, item := range env.Data.Files {
		var name string
		var size int64
		if json.Unmarshal(item, &name) != nil {
			var obj struct {
				Name  string `json:"name"`
				Path  string `json:"path"`
				Size  int64  `json:"size"`
				Bytes int64  `json:"bytes"`
			}
			if json.Unmarshal(item, &obj) == nil {
				name = firstNonEmpty(obj.Path, obj.Name)
				size = obj.Size
				if size == 0 {
					size = obj.Bytes
				}
			}
		}
		name = strings.Trim(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"), "/")
		if name == "" {
			continue
		}
		dir, base := "", name
		if j := strings.LastIndex(name, "/"); j >= 0 {
			dir, base = name[:j], name[j+1:]
		}
		if base != "" {
			entries = append(entries, shareEntry{ID: "hdhp" + strconv.Itoa(i), Name: base, Dir: dir, Size: size})
		}
	}
	return entries, nil
}

// hdhavenPreviewFiles 读取解锁前文件预览（带短缓存）；读不到返回 errHdhavenNoPreview
func hdhavenPreviewFiles(slug string) (*re0Preview, error) {
	hdhavenPreviewMu.Lock()
	if it, ok := hdhavenPreviewCache[slug]; ok && time.Since(it.at) < hdhavenPreviewTTL {
		hdhavenPreviewMu.Unlock()
		return &re0Preview{Entries: it.entries}, nil
	}
	hdhavenPreviewMu.Unlock()

	var entries []shareEntry
	err := hdhavenWeb("预览文件 "+truncateStr(slug, 16), true, 90*time.Second, func(c *hdhavenCaller) error {
		raw, err := c.do("POST", "/api/resources/"+slug+"/preview", map[string]any{})
		if err != nil {
			return err
		}
		entries, err = parseHdhavenPreview(raw)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errHdhavenNoPreview, err)
	}
	hdhavenPreviewMu.Lock()
	hdhavenPreviewCache[slug] = hdhavenPreviewCacheItem{entries: entries, at: time.Now()}
	hdhavenPreviewMu.Unlock()
	log.Printf("[栖影] ○ 文件预览 %s 读到 %d 个文件", truncateStr(slug, 16), len(entries))
	return &re0Preview{Entries: entries}, nil
}

// ==================== 解锁 ====================

// hdhavenUnlocked 解锁出来的链接：115 分享（Share + Code）或离线链接（Links）
type hdhavenUnlocked struct {
	Share   string
	Code    string
	Links   []string
	Balance *int
	Again   bool
}

// parseHdhavenUnlock POST /api/resources/unlock 返回 → 链接
func parseHdhavenUnlock(raw []byte) (*hdhavenUnlocked, error) {
	var env struct {
		Data struct {
			URL          string   `json:"url"`
			URLs         []string `json:"urls"`
			AccessCode   string   `json:"access_code"`
			AlreadyOwned bool     `json:"already_owned"`
			PointsLeft   *int     `json:"points_left"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析栖影解锁结果失败: %v", err)
	}
	d := env.Data
	out := &hdhavenUnlocked{Again: d.AlreadyOwned, Balance: d.PointsLeft, Code: strings.TrimSpace(d.AccessCode)}
	rawURL := strings.TrimSpace(d.URL)
	if is115ShareLink(rawURL) {
		out.Share = rawURL
		return out, nil
	}
	links := d.URLs
	if len(links) == 0 && rawURL != "" {
		links = strings.Split(rawURL, "\n")
	}
	for _, l := range links {
		if l = strings.TrimSpace(l); l != "" {
			if out.Share == "" && is115ShareLink(l) {
				out.Share = l
				return out, nil
			}
			out.Links = append(out.Links, l)
		}
	}
	if len(out.Links) == 0 {
		return nil, fmt.Errorf("解锁成功了，但返回里没有链接")
	}
	return out, nil
}

// hdhavenUnlock 解锁一条分享（扣积分；已解锁过的再调不扣）。调用方负责积分确认
func hdhavenUnlock(slug string) (*hdhavenUnlocked, error) {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, fmt.Errorf("资源引用为空")
	}
	var out *hdhavenUnlocked
	err := hdhavenWeb("解锁分享 "+truncateStr(slug, 16), true, 90*time.Second, func(c *hdhavenCaller) error {
		raw, err := c.do("POST", "/api/resources/unlock", map[string]string{"slug": slug})
		if err != nil {
			return err
		}
		out, err = parseHdhavenUnlock(raw)
		return err
	})
	if err != nil {
		return nil, err
	}
	hdhavenForgetLists()
	what := out.Share
	if what == "" {
		what = fmt.Sprintf("%d 条链接", len(out.Links))
	}
	balance := ""
	if out.Balance != nil {
		balance = fmt.Sprintf("，余额 %d 积分", *out.Balance)
	}
	log.Printf("[栖影] ✦ 解锁分享 %s → %s（之前解锁过 %v%s）", truncateStr(slug, 16), truncateStr(what, 60), out.Again, balance)
	return out, nil
}

// ==================== 每日签到 ====================

var (
	hdhavenCheckinMu    sync.Mutex
	hdhavenCheckinRunMu sync.Mutex
	hdhavenCheckinTried atomic.Int64
)

func loadHdhavenCheckinCfg() re0CheckinCfg {
	hdhavenCheckinMu.Lock()
	defer hdhavenCheckinMu.Unlock()
	var cfg re0CheckinCfg
	if v := settingValueCompat("hdhavencheckin"); v != "" {
		json.Unmarshal([]byte(v), &cfg)
	}
	return cfg
}

func updateHdhavenCheckinCfg(fn func(*re0CheckinCfg)) error {
	if notifyConfigSource == nil {
		return fmt.Errorf("配置源未就绪")
	}
	hdhavenCheckinMu.Lock()
	defer hdhavenCheckinMu.Unlock()
	var cfg re0CheckinCfg
	if v := settingValueCompat("hdhavencheckin"); v != "" {
		json.Unmarshal([]byte(v), &cfg)
	}
	fn(&cfg)
	b, _ := json.Marshal(cfg)
	return notifyConfigSource.SaveSetting("hdhavencheckin", string(b))
}

func hdhavenCheckinReady() string {
	cfg := loadHdhavenCfg()
	if !hdhavenConfigured(cfg) {
		return "未配置栖影账号"
	}
	if err := hdhavenLoginBlocked(cfg); err != nil {
		return err.Error()
	}
	return re0BrowserBlocked("栖影签到时发现浏览器没装")
}

// hdhavenCheckinText 解析 POST /api/account/checkin 返回
func hdhavenCheckinText(raw []byte, fallbackPoints int) string {
	var env struct {
		Data struct {
			Points           *int `json:"points"`
			Earned           int  `json:"earned"`
			AlreadyCheckedIn bool `json:"already_checked_in"`
			Streak           int  `json:"checkin_streak"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &env)
	d := env.Data
	points := fallbackPoints
	if d.Points != nil {
		points = *d.Points
	}
	msg := "签到成功"
	if d.AlreadyCheckedIn {
		msg = "今日已签到"
	} else if d.Earned > 0 {
		msg = fmt.Sprintf("签到成功，获得 %d 积分", d.Earned)
	}
	if d.Streak > 0 {
		msg += fmt.Sprintf("（连签 %d 天）", d.Streak)
	}
	if points >= 0 {
		msg += fmt.Sprintf("，当前积分 %d", points)
	}
	return msg
}

func hdhavenAlreadySigned(err error) bool {
	var ae *hdhavenAPIErr
	if errors.As(err, &ae) {
		c := strings.ToUpper(ae.Code)
		if strings.Contains(c, "ALREADY") || c == "CONFLICT" {
			return true
		}
	}
	s := err.Error()
	return strings.Contains(s, "已签") || strings.Contains(s, "已经签") || strings.Contains(strings.ToLower(s), "already")
}

func (h *Handler) runHdhavenCheckin(notify bool) (ok bool, msg string) {
	hdhavenCheckinRunMu.Lock()
	defer hdhavenCheckinRunMu.Unlock()
	now := time.Now()
	defer func() {
		if ok {
			log.Printf("[栖影签到] ✓ %s", msg)
		} else {
			log.Printf("[栖影签到] ✗ %s", msg)
		}
		if err := updateHdhavenCheckinCfg(func(c *re0CheckinCfg) {
			c.LastResult, c.LastResultAt = msg, now.Format("2006-01-02 15:04")
			if ok {
				c.LastDone = now.Format("2006-01-02")
			}
		}); err != nil {
			log.Printf("[栖影签到] ○ 结果落盘失败: %v", err)
		}
		if notify {
			title := "栖影签到失败"
			if ok {
				title = "栖影签到成功"
			}
			NotifyMessage(kindCheckin, title, msg)
		}
	}()
	if why := hdhavenCheckinReady(); why != "" {
		return false, why
	}
	err := hdhavenWeb("签到", true, 90*time.Second, func(c *hdhavenCaller) error {
		raw, err := c.do("POST", "/api/account/checkin", nil)
		points := -1
		if me, merr := c.me(); merr == nil {
			points = me.Points
		}
		if err != nil {
			if hdhavenAlreadySigned(err) {
				ok, msg = true, "今日已签到"
				if points >= 0 {
					msg += fmt.Sprintf("，当前积分 %d", points)
				}
				return nil
			}
			return err
		}
		ok, msg = true, hdhavenCheckinText(raw, points)
		return nil
	})
	if err != nil {
		return false, "签到失败：" + err.Error()
	}
	return ok, msg
}

// StartHdhavenCheckinScheduler 每 10 分钟看一次该不该签到、该不该给 Cookie 保活
func StartHdhavenCheckinScheduler(h *Handler) {
	go func() {
		ticker := time.NewTicker(re0CheckinTick)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
			case <-stopCh:
				return
			}
			h.hdhavenCheckinTick()
			hdhavenKeepAliveTick() // 签到刚用过就不用再保活，所以排在后面
		}
	}()
}

func (h *Handler) hdhavenCheckinTick() {
	now := time.Now()
	var lastFail time.Time
	if t := hdhavenCheckinTried.Load(); t > 0 {
		lastFail = time.Unix(t, 0)
	}
	if !re0CheckinDue(loadHdhavenCheckinCfg(), now, lastFail) {
		return
	}
	if why := hdhavenCheckinReady(); why != "" {
		hdhavenCheckinTried.Store(now.Unix())
		return
	}
	if ok, _ := h.runHdhavenCheckin(true); ok {
		hdhavenCheckinTried.Store(0)
	} else {
		hdhavenCheckinTried.Store(now.Unix())
	}
}

// ==================== HTTP 接口 ====================

// HdhavenGetConfig GET /hdhaven/config
func (h *Handler) HdhavenGetConfig(c *gin.Context) {
	cfg, st := loadHdhavenCfg(), loadHdhavenState()
	out := gin.H{"username": cfg.Username, "password": maskIfSet(cfg.Password),
		"auth_mode": hdhavenNormAuthMode(cfg.AuthMode), "cookie": maskIfSet(cfg.Cookie),
		"cookie_bad": hdhavenCookieIsBad(cfg, st),
		"use_proxy":  loadRe0Cfg().UseProxy, "configured": hdhavenConfigured(cfg)}
	if st.OKAt > 0 {
		out["ok_at"] = time.Unix(st.OKAt, 0).Format("2006-01-02 15:04")
	}
	c.JSON(http.StatusOK, out)
}

// HdhavenSaveConfig POST /hdhaven/config {username, password, auth_mode, cookie, use_proxy}
// use_proxy 就是 RE0 配置里那一个：几个站共用一个浏览器进程，代理是它的启动参数，不能一站一个
func (h *Handler) HdhavenSaveConfig(c *gin.Context) {
	var req struct {
		Username string  `json:"username"`
		Password string  `json:"password"`
		AuthMode *string `json:"auth_mode"` // 后三项不带 = 不改
		Cookie   *string `json:"cookie"`
		UseProxy *bool   `json:"use_proxy"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
		return
	}
	cfg := loadHdhavenCfg()
	old := *cfg
	cfg.Username = strings.TrimSpace(req.Username)
	if req.Password != settingMask {
		cfg.Password = req.Password
	}
	if req.AuthMode != nil {
		cfg.AuthMode = hdhavenNormAuthMode(*req.AuthMode)
	}
	if req.Cookie != nil && *req.Cookie != settingMask {
		cfg.Cookie = strings.TrimSpace(*req.Cookie)
		if cfg.Cookie != "" {
			if _, err := parseHdhavenCookies(cfg.Cookie); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
	}
	if err := saveHdhavenCfg(cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if old.Username != "" && old.Username != cfg.Username {
		// 升级前登的没记是谁的：补上旧账号，下次打开时才知道要清掉
		updateHdhavenState(func(st *hdhavenCookieState) {
			if st.Session == "" {
				st.Session = old.passwordSession()
			}
		})
	}
	if cfg.Cookie != old.Cookie {
		// 换了或清空：轮换来的旧值与失效标记都作废（重新贴同一份也给它一次机会）；
		// OKAt 清零让保活尽快验证一次新的
		updateHdhavenState(func(st *hdhavenCookieState) { st.Live, st.LiveFP, st.BadFP, st.BadAt, st.OKAt = nil, "", "", 0, 0 })
		hdhavenKeepAliveTried.Store(0)
	}
	if req.UseProxy != nil {
		if rc := loadRe0Cfg(); rc.UseProxy != *req.UseProxy {
			rc.UseProxy = *req.UseProxy
			if err := saveRe0Cfg(rc); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "代理开关保存失败: " + err.Error()})
				return
			}
			hdhavenCaptchaFailed.Store(0)
			re0CloseBrowser("代理设置变了")
		}
	}
	hdhavenForgetLists()
	log.Printf("[栖影] ✓ 配置已保存（%s，登录方式 %s）", firstNonEmpty(re0MaskUser(cfg.Username), "未填账号"), hdhavenNormAuthMode(cfg.AuthMode))
	msg := "保存成功"
	if hdhavenConfigured(cfg) && !ensureCloak("保存栖影配置") {
		if st := cloakSnapshot(); st.State != "ready" && st.State != "unsupported" {
			msg = "保存成功，正在下载浏览器（约 210MB，只下一次，和 RE0 共用）"
		}
	}
	c.JSON(http.StatusOK, gin.H{"message": msg})
}

// HdhavenCheck GET /hdhaven/check —— 真的登录一次，读账号与积分
func (h *Handler) HdhavenCheck(c *gin.Context) {
	cfg := loadHdhavenCfg()
	if !hdhavenConfigured(cfg) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "还没有填栖影账号密码或 Cookie"})
		return
	}
	var me *hdhavenMe
	err := hdhavenWebOpts("检查登录", hdhavenOpts{login: true, manual: true}, 120*time.Second, func(hc *hdhavenCaller) error {
		var err error
		me, err = hc.me()
		return err
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	log.Printf("[栖影]   %s", hdhavenExitNote())
	msg := fmt.Sprintf("登录有效：%s，积分 %d", me.displayName(), me.Points)
	if me.isVIP() {
		msg += "（VIP）"
	}
	c.JSON(http.StatusOK, gin.H{"message": msg, "user": me.displayName(), "points": me.Points, "vip": me.isVIP()})
}

// HdhavenCheckinGet GET /hdhaven/checkin
func (h *Handler) HdhavenCheckinGet(c *gin.Context) {
	cfg := loadHdhavenCheckinCfg()
	c.JSON(http.StatusOK, gin.H{
		"enabled":        cfg.Enabled,
		"last_done":      cfg.LastDone,
		"last_result":    cfg.LastResult,
		"last_result_at": cfg.LastResultAt,
		"done_today":     cfg.LastDone == time.Now().Format("2006-01-02"),
		"hour":           re0CheckinHour,
		"blocked":        hdhavenCheckinReady(),
	})
}

// HdhavenCheckinSave POST /hdhaven/checkin {enabled}
func (h *Handler) HdhavenCheckinSave(c *gin.Context) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
		return
	}
	if err := updateHdhavenCheckinCfg(func(cfg *re0CheckinCfg) { cfg.Enabled = req.Enabled }); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存失败: " + err.Error()})
		return
	}
	hdhavenCheckinTried.Store(0)
	log.Printf("[配置] 栖影每日签到：%v", req.Enabled)
	c.JSON(http.StatusOK, gin.H{"message": "保存成功"})
}

// HdhavenCheckinRun POST /hdhaven/checkin/run
func (h *Handler) HdhavenCheckinRun(c *gin.Context) {
	ok, msg := h.runHdhavenCheckin(false)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": msg})
}
