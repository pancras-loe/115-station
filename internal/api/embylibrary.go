package api

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"115-station/internal/model"
)

// embyPathRoots 返回映射两侧的根：本地这一侧、Emby 那一侧。
//
// path_mapping 写作「本地#Emby」，两侧都由用户填（p115strmhelper / qmediasync 同款）。本地这一侧：
//   - 空：跟随本地媒体库目录（full.local_path），两个容器挂同一个目录时就是它，改了本地目录不用回来再改；
//   - 绝对路径：照用。Emby 直接从 115 库目录那一层挂进去时要填它（STRM 第一层是库名，本站 /vol1/1000 → /Movies、
//     Emby /vol1/1000/资源库 → /Movies，Emby 的 /Movies 对应本地 /Movies/资源库，2026-10-10 现场）；
//   - 相对路径：本地媒体库目录下的子目录（v26.10.10-6 那一版的存法，兼容）。
//
// 老版本保存时会把当时的本地根写进前半段、后端却一直忽略它，用户改过本地目录的话那个值早就过时了：
// 启动时由 MigrateEmbyLocalSide 一次性清掉，别去掉那道迁移再让前半段生效。
func embyPathRoots(pathMapping string) (string, string) {
	localRoot := strings.TrimRight(strings.ReplaceAll(localMediaRoot(), "\\", "/"), "/")
	parts := strings.SplitN(pathMapping, "#", 2)
	if len(parts) != 2 {
		return localRoot, ""
	}
	if abs := embyLocalAbs(parts[0]); abs != "" {
		localRoot = abs
	} else if sub := embyLocalSub(parts[0]); sub != "" && localRoot != "" {
		localRoot += "/" + sub
	}
	return localRoot, strings.TrimRight(strings.ReplaceAll(parts[1], "\\", "/"), "/")
}

// isAbsLocalPath / 开头或带盘符（D:/、D:\）
func isAbsLocalPath(s string) bool {
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "\\") || (len(s) >= 2 && s[1] == ':')
}

// embyLocalAbs path_mapping 前半段是绝对路径时返回它（/ 分隔、去掉结尾 /），否则空串。
// 只剩「/」的不认：映射成整个文件系统根没有意义，多半是填错
func embyLocalAbs(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	if !isAbsLocalPath(s) {
		return ""
	}
	return strings.TrimRight(s, "/")
}

// embyLocalSub path_mapping 前半段 → 本地媒体库根下的子目录（/ 分隔、首尾无 /）。
// 绝对路径、空、带 .. 的一律返回空串
func embyLocalSub(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	if s == "" || isAbsLocalPath(s) {
		return ""
	}
	s = path.Clean(s)
	if s == "." || s == ".." || strings.HasPrefix(s, "../") {
		return ""
	}
	return s
}

// embyLocalSideMigrateKey 完成标记（Setting 表）
const embyLocalSideMigrateKey = "migrate.emby_local_side.v1"

// MigrateEmbyLocalSide 一次性清掉老配置 path_mapping 前半段的绝对路径（见 embyPathRoots）。
// 老界面从不让用户填这一侧，清掉 = 跟随本地媒体库目录，和迁移前的实际行为完全一致。
// 相对路径（-6 版的子目录）是用户填的，不动
func (h *Handler) MigrateEmbyLocalSide() {
	if h.DB == nil {
		return
	}
	var done int64
	h.DB.Model(&model.Setting{}).Where("key = ?", embyLocalSideMigrateKey).Count(&done)
	if done > 0 {
		return
	}
	if raw := h.getSettingValue("emby"); raw != "" {
		var cfg map[string]any
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			log.Printf("[迁移] ✗ Emby 路径映射：配置解析失败，下次启动再试: %v", err)
			return
		}
		pm, _ := cfg["path_mapping"].(string)
		if l, e, ok := strings.Cut(pm, "#"); ok && isAbsLocalPath(strings.TrimSpace(l)) {
			cfg["path_mapping"] = "#" + e
			b, _ := json.Marshal(cfg)
			// 和 SaveSetting 接口同一个去处（yaml，读取时它优先于数据库里的旧值）
			if h.Config == nil {
				return
			}
			if err := h.Config.SaveSetting("emby", string(b)); err != nil {
				log.Printf("[迁移] ✗ Emby 路径映射：保存失败，下次启动再试: %v", err)
				return
			}
			log.Printf("[迁移] ✓ Emby 路径映射本地一侧「%s」改为跟随本地媒体库目录（老版本自动写入、一直未生效）", l)
		}
	}
	if err := h.DB.Create(&model.Setting{Key: embyLocalSideMigrateKey, Value: "1"}).Error; err != nil {
		log.Printf("[迁移] ○ Emby 路径映射迁移完成标记写入失败（下次启动再跑一遍，结果不变）: %v", err)
	}
}

// embyPathToLocal Emby 路径 → 本地路径（mapToEmbyPath 的逆向）。
//
// 抽成纯函数是因为有两个调用方：302 反代读 strm 内容（readStrmDirectURL）
// 与 webhook 删除联动（deepdelemby.go）。两边各写一份的话，
// 修对一处另一处照旧出错 —— STRM 配置解析就是这么踩过一次的。
// 映射没配或前缀对不上时原样返回：调用方一律按「就是本地路径」处理。
func embyPathToLocal(pathMapping, embyPath string) string {
	embyPath = strings.ReplaceAll(embyPath, "\\", "/")
	if pathMapping == "" || embyPath == "" {
		return embyPath
	}
	localRoot, embyRoot := embyPathRoots(pathMapping)
	if localRoot == "" || embyRoot == "" {
		return embyPath
	}
	if embyPath == embyRoot {
		return localRoot
	}
	if strings.HasPrefix(embyPath, embyRoot+"/") {
		return localRoot + embyPath[len(embyRoot):]
	}
	return embyPath
}

// mapFromEmbyPath Emby 路径 → 本地路径（读当前 emby 配置）
func (h *Handler) mapFromEmbyPath(embyPath string) string {
	var embyCfg struct {
		PathMapping string `json:"path_mapping"`
	}
	_ = json.Unmarshal([]byte(h.getSettingValue("emby")), &embyCfg)
	return embyPathToLocal(embyCfg.PathMapping, embyPath)
}

// embyServerInfo 取 Emby 地址与 API Key（复用 EMBY 管理卡配置）
func (h *Handler) embyServerInfo() (base, apiKey string, ok bool) {
	var cfg struct {
		Kind      string `json:"kind"`
		ServerURL string `json:"server_url"`
		APIKey    string `json:"api_key"`
	}
	// 飞牛影视没有 Emby 管理接口，同 loadEmbyRefreshCfg 按没配处理
	if json.Unmarshal([]byte(h.getSettingValue("emby")), &cfg) != nil || cfg.ServerURL == "" || strings.EqualFold(strings.TrimSpace(cfg.Kind), msFnos) {
		return "", "", false
	}
	base = strings.TrimRight(cfg.ServerURL, "/")
	apiKey = cfg.APIKey
	return base, apiKey, true
}

// embyAuthQuery 把密钥写进查询参数，api_key 与 ApiKey 两个都带：Emby 认 api_key；
// Jellyfin 10.11 起默认关掉旧式鉴权（EnableLegacyAuthorization），只认 ApiKey。
// 另一家不认的那个自己忽略（LitePan embyproxy 的 mediaServerQuery 同款）。
// 图片地址这类交给通用下载器、加不了请求头的，只能靠它
func embyAuthQuery(q url.Values, key string) url.Values {
	if q == nil {
		q = url.Values{}
	}
	if key != "" {
		q.Set("api_key", key)
		q.Set("ApiKey", key)
	}
	return q
}

// embyAuthHeader 请求头再带一份：Jellyfin 新版认 Authorization: MediaBrowser Token="…"，
// Emby 认 X-Emby-Token（LitePan setMediaServerAuth 同款）
func embyAuthHeader(req *http.Request, key string) {
	if req == nil || key == "" {
		return
	}
	req.Header.Set("Authorization", "MediaBrowser Token="+strconv.Quote(key))
	req.Header.Set("X-Emby-Token", key)
}

// uaVicetkLink 本站出站 Emby 请求统一 User-Agent。
//
// 为什么必须显式设置（这是修复一个已发生的静默故障）：Go 的 http.Client 不设 UA 时
// 会带 Go-http-client/1.1，Link 插件据此把它判成「用户在 Emby 里手动改的」，
// 给条目打上「已干预」标记后自动刮削就永久停摆——而演员表中文化正是走这个入口。
// 插件侧排除表（python-requests / ETK / VICETK / Go-http-client）与抑制窗口是双保险，
// 这里先把「自己人」的身份标清楚。
func uaVicetkLink() string {
	return "VICETK-Link/" + buildVersion
}

// embyRequest 带密钥的请求构造（Emby / Jellyfin 两种鉴权都带上）
func embyRequest(method, base, apiKey, path string, query url.Values, body []byte) (*http.Response, error) {
	if apiKey != "" {
		query = embyAuthQuery(query, apiKey)
	}
	u := base + path
	if qs := query.Encode(); qs != "" {
		u += "?" + qs
	}
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// UA 必须在每个走本函数的请求上都带（演员/元数据/媒体库写入都从这里出去）
	req.Header.Set("User-Agent", uaVicetkLink())
	embyAuthHeader(req, apiKey)
	return (&http.Client{Timeout: 20 * time.Second}).Do(req)
}

// embyVirtualFolderIds 根据库名查找 ItemId，供媒体库封面推送使用。
func embyVirtualFolderIds(base, apiKey string) map[string]string {
	resp, err := embyRequest(http.MethodGet, base, apiKey, "/Library/VirtualFolders", nil, nil)
	if err != nil {
		log.Printf("[Emby] ✗ 取媒体库列表失败: %v", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("[Emby] ✗ 取媒体库列表 HTTP %d（API 密钥填对了吗）", resp.StatusCode)
		return nil
	}
	var libs []struct {
		Name   string `json:"Name"`
		ItemID string `json:"ItemId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&libs); err != nil {
		log.Printf("[Emby] ✗ 解析媒体库列表失败: %v", err)
		return nil
	}
	m := map[string]string{}
	for _, it := range libs {
		if it.Name != "" && it.ItemID != "" {
			m[it.Name] = it.ItemID
		}
	}
	return m
}
