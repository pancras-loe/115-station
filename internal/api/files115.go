package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"115-station/internal/model"
)

// ==================== 115 同步引擎（webapi） ====================
//
// 数据通道（走 webapi + Cookie，不依赖已暂停服务的开放平台）：
//   - 全量：webapi.115.com/files 递归遍历目录
//   - 增量：behavior/detail 拉取生活事件（见 life115.go）
//
// 文件条目字段（webapi files 接口返回）：
//   f = "0" 文件夹 / "1" 文件；n 文件名；fid 文件id；cid 目录id；s 文件大小

const (
	webapi115   = "https://webapi.115.com"
	fileListAPI = "https://webapi.115.com/files/"
	pageSize    = 1150
)

// webapiFileOrigins 文件列表接口的镜像域名轮换池（p115client get_webapi_origin 同款）
// 单域名被风控（开小差）时切换下一个镜像即可继续使用
var webapiFileOrigins = []string{
	"https://webapi.115.com",
	"http://web.api.115.com",
	"https://115cdn.com/webapi",
	"https://115vod.com/webapi",
}

// httpStatusError 115 返回的非 200。带上状态码，调用方才能按码决定降级/重试 ——
// 生活事件的 proapi 通道被风控时返回 405，要据此切到 webapi（见 life115.go）
type httpStatusError struct{ Code int }

func (e *httpStatusError) Error() string { return fmt.Sprintf("115 接口返回 HTTP %d", e.Code) }

// isHTTPStatus 判断错误是否为指定状态码
func isHTTPStatus(err error, code int) bool {
	var he *httpStatusError
	return errors.As(err, &he) && he.Code == code
}

// remoteFile 115 网盘上的一个文件
type remoteFile struct {
	CopyHint string `json:"-"` // 本轮重命名前的技术信息，不改写实际文件名
	Fid      string `json:"fid"`
	Name     string `json:"name"`
	Path     string `json:"path"` // 相对媒体库根目录的路径
	Size     int64  `json:"size"`
	PickCode string `json:"pickcode"` // 下载直链用
	Sha1     string `json:"sha1"`     // 文件 sha1（整理去重用）
	IsAsset  bool   `json:"is_asset"` // 附属文件（图片/字幕/nfo 等，需实体落盘）
	// Acct 附加账号的文件（acctlibs.go）：直链写 {账号}~{pickcode}，台账 fid / pickcode 带账号前缀
	Acct uint `json:"acct,omitempty"`
}

// ledgerFid 这个文件在台账里的 FileID：就是 115 的 fid（全局编号，账号另记在 SyncedFile.Account）
func (f remoteFile) ledgerFid() string { return f.Fid }

// playID 这个文件在直链与台账里的播放标识（附加账号是 {账号}~{pickcode}）
func (f remoteFile) playID() string { return encodePlayID(f.Acct, f.PickCode) }

// syncFilter 全量同步的文件分类过滤器
type syncFilter struct {
	videoExts map[string]bool // 视频：生成 .strm
	assetExts map[string]bool // 附属（图片/字幕/元数据）：下载为真实文件
}

// httpGet115 带 Cookie 的 GET 请求（使用默认 UA）
func httpGet115(api string, query url.Values, cookie string, timeout time.Duration) ([]byte, error) {
	return httpGet115UA(api, query, cookie, "", timeout)
}

// httpGet115UA 带 Cookie 和自定义 UA 的 GET 请求
// UA 必须和扫码登录时的设备类型匹配，否则 115 返回"服务器开小差了"
func httpGet115UA(api string, query url.Values, cookie, ua string, timeout time.Duration) ([]byte, error) {
	return httpGet115Full(api, query, cookie, ua, timeout, nil)
}

// httpGet115Full 完整版请求：可自定义 UA 和额外请求头
func httpGet115Full(api string, query url.Values, cookie, ua string, timeout time.Duration, extraHeaders map[string]string) ([]byte, error) {
	throttle115(api) // 全局节流，防止触发 115 风控
	if ua == "" {
		ua = ua115Unified()
	}
	full := api
	if len(query) > 0 {
		full = api + "?" + query.Encode()
	}
	req, err := http.NewRequest(http.MethodGet, full, nil)
	if err != nil {
		return nil, err
	}
	// UA + Cookie + Referer（浏览器同源请求特征；openStrm 同款）
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Referer", "https://115.com/")
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	// 115 专属客户端：部分节点证书缺 SAN，容忍主机名不匹配（证书链仍校验）
	resp, err := client115(timeout).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	throttle115Done(api) // 节流锚点推进到本请求完成时刻
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode}
	}
	return body, nil
}

// fetch115FilesPage 从 webapi 拉取一页文件列表（文件+文件夹）
// 主域名被风控返回"开小差"时自动切换镜像域名（p115client get_webapi_origin 轮换同款）
// 返回条目列表、总数、命中的域名
func fetch115FilesPage(cookie, ua, cid string, offset int) ([]map[string]interface{}, int, string, error) {
	query := build115FileQuery(cid, offset)
	var lastErr error
	for _, origin := range webapiFileOrigins {
		body, err := httpGet115UA(origin+"/files", query, cookie, ua, 20*time.Second)
		if err != nil {
			lastErr = err
			log.Printf("[诊断] %s 请求失败: %v", origin, err)
			continue
		}
		var result struct {
			State bool                     `json:"state"`
			Error string                   `json:"error"`
			Data  []map[string]interface{} `json:"data"`
			Count int                      `json:"count"`
			// 下面两项只用来校验「返回的确实是我要的那个目录」，见 assert115SameDir
			Cid  json.RawMessage `json:"cid"`
			Path []struct {
				Cid json.RawMessage `json:"cid"`
			} `json:"path"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			lastErr = fmt.Errorf("解析 115 目录失败: %v", err)
			log.Printf("[诊断] %s 响应无法解析: %s", origin, truncateStr(string(body), 200))
			continue
		}
		if !result.State {
			lastErr = fmt.Errorf("115 返回错误: %s", result.Error)
			log.Printf("[诊断] %s 拒绝: %s", origin, result.Error)
			// Cookie 失效类错误换镜像也没用，直接返回
			if strings.Contains(result.Error, "登录") || strings.Contains(result.Error, "acc") {
				return nil, 0, "", lastErr
			}
			continue // 风控类错误，尝试下一个镜像
		}
		// 成功日志仅在走了镜像回退时记录（主域名成功是常态，不刷屏）
		if origin != webapiFileOrigins[0] {
			log.Printf("[诊断] %s 镜像接管: count=%d, 条目数=%d", origin, result.Count, len(result.Data))
		}
		// ⚠️ 目录不存在时 115 不报错，而是静默返回**网盘根目录**的内容，
		// 必须自己核对返回的 cid（p115client fs_files 同款守卫，见下方注释）
		var pathCid json.RawMessage
		if n := len(result.Path); n > 0 {
			pathCid = result.Path[n-1].Cid
		}
		if err := verify115Listing(cid, result.Cid, pathCid, len(result.Data) == 0); err != nil {
			if errors.Is(err, errDirGone) {
				return nil, 0, "", err // 换镜像也是同样的结果
			}
			// 空结果说不清是哪个目录：换个镜像再问，都这样就按「读不出来」返回
			lastErr = err
			log.Printf("[诊断] %s %v（cid=%s）", origin, err, cid)
			continue
		}
		// state=true 但 count>0 而 data 为空：响应异常，换镜像
		if result.Count > 0 && len(result.Data) == 0 {
			lastErr = fmt.Errorf("响应异常：count=%d 但未返回数据", result.Count)
			continue
		}
		for _, e := range result.Data {
			normalize115Entry(e)
		}
		return result.Data, result.Count, origin, nil
	}
	return nil, 0, "", lastErr
}

// errEmptyUnverified 列目录成功但一个条目都没有，响应里又没有 cid / path 能证明说的是哪个目录。
// 空结果是破坏性动作的依据（空目录清理会直接删、快速全量会把整个台账判失效），
// 证明不了就当「读不出来」，调用方本来就都按「不知道就不动」处理
var errEmptyUnverified = errors.New("列目录返回空结果，但响应里没有目录标识，无法确认")

// verify115Listing 列目录结果的身份核对：cid / path 对不上 → errDirGone（assert115SameDir）；
// 结果为空时更严 —— cid 或 path 至少要有一个、而且对得上，才相信「这个目录真是空的」。
// 2026-10-14 现场：主域名超时、镜像接手回了 count=0，空结果被直接当真就可能删掉一个有内容的目录
func verify115Listing(want string, respCid, pathCid json.RawMessage, empty bool) error {
	if !assert115SameDir(want, respCid, pathCid) {
		return errDirGone
	}
	if empty && want != "" && want != "0" && rawStr(respCid) == "" && rawStr(pathCid) == "" {
		return errEmptyUnverified
	}
	return nil
}

// assert115SameDir 核对「列出来的确实是我请求的那个目录」。
//
// ⚠️⚠️ 115 的列目录接口对不存在 / 已删除 / 已进回收站的 cid **不报错**：
// 返回 HTTP 200 + state:true，但内容是**网盘根目录**，响应里的 cid 变成 0、
// path 只剩根那一级。认不出这一点，一个失效的 cid 就会被当成「网盘根」，
// 于是清理空目录的递归会从用户的整个网盘根开始爬 —— 线上真实发生过。
//
// 参考 p115client（ChenyangGao，MIT）`p115client/tool/fs_files.py`：
// 每次 fs_files 返回后都校验 `resp["cid"] == 请求的 cid`，不等就抛 ENOENT。
// 校验放在**列目录这一层**而不是各个调用方，是因为所有遍历/清理/整理链路
// 共用这一个入口，漏一处就是一次误删。
//
// respCid / pathCid 任一存在且与请求 cid 不符即判定「已消失」；两者都缺
// （某些方言不回这两个字段）时只能放行 —— 宁可退回旧行为，也不要把正常
// 的目录误判成不存在而中断整理
func assert115SameDir(want string, respCid, pathCid json.RawMessage) bool {
	if want == "" || want == "0" {
		return true // 请求的就是根目录，无从校验也无需校验
	}
	for _, raw := range []json.RawMessage{respCid, pathCid} {
		if got := rawStr(raw); got != "" && got != want {
			return false
		}
	}
	return true
}

// normalize115Entry 归一化 webapi / open 两种条目方言，统一为 webapi 形态：
//   - webapi: f=="0" 目录（cid=目录自身 id）、n=名称、fid=文件 id
//   - open:   fc/file_category==0 目录（fid=自身 id）、fn/file_name=名称
func normalize115Entry(m map[string]interface{}) {
	if _, ok := m["f"]; !ok {
		dir := false
		if v, ok := m["fc"]; ok && fmt.Sprint(v) == "0" {
			dir = true
		}
		if v, ok := m["file_category"]; ok && fmt.Sprint(v) == "0" {
			dir = true
		}
		if dir {
			m["f"] = "0"
		} else {
			m["f"] = "1"
		}
	}
	if fmt.Sprint(m["f"]) == "0" && (fmt.Sprint(m["cid"]) == "" || fmt.Sprint(m["cid"]) == "<nil>") {
		m["cid"] = m["fid"]
	}
	if fmt.Sprint(m["n"]) == "" || fmt.Sprint(m["n"]) == "<nil>" {
		m["n"] = m["fn"]
	}
}

// list115Entries 拉取指定目录的一页条目（文件 + 文件夹），返回条目列表和总数
func list115Entries(cookie, cid string, offset int) ([]map[string]interface{}, int, error) {
	entries, count, _, err := fetch115FilesPage(cookie, ua115Unified(), cid, offset)
	return entries, count, err
}

// ==================== 目录遍历的范围与中断控制 ====================
//
// 遍历是整条链路上最贵的动作：每列一次目录都要过全局 1 秒读节流
// （见 ratelimit.go），所以「遍历一棵多大的树」直接等于「这一轮要跑多久、
// 要把任务互斥锁攥多久」。改造前 walk115Dir 只有一个模式——无限深度递归，
// 于是一条「往 影视/剧集 里丢了个文件」的增量事件，就能把整个 剧集 分类
// （成百上千个目录）重扫一遍，几十分钟锁不放。
//
// walkCtl 给遍历加了三样东西：深度上限、中断回调、以及计数（写进日志用于溯源）。
// nil 表示老行为：不限深度、不可中断（全量同步走这条）。
type walkCtl struct {
	tag      string        // 日志前缀，如 "[同步#12]"；空则用 "[同步]"
	maxDepth int           // >0 时限制递归层数：1 = 只列目标目录本层，不下钻
	abort    func() string // 非 nil 且返回非空时中止遍历，返回值即中止原因
	// panAbs 遍历起点在网盘上的绝对路径。非空时把沿途列到的子目录记进路径缓存，
	// 网盘上删目录时增量才能按目录 id 认出删的是哪一个（见 lookupDirAbsAnyAge）
	panAbs string

	// 观测计数，遍历结束后由调用方写进日志
	dirs     int // 访问过的目录数
	pages    int // 列目录请求次数（≈ 本次遍历的 115 请求数与秒数）
	depthCut int // 因深度上限没有下钻的子目录数
}

func (c *walkCtl) logTag() string {
	if c == nil || c.tag == "" {
		return "[同步]"
	}
	return c.tag
}

// errWalkAborted 遍历被主动中止（让路给排队中的任务），不是失败。
// 调用方据此把本轮判成「未消费」：事件保持 pending，下一轮原样重来
type errWalkAborted struct{ reason, dir string }

func (e errWalkAborted) Error() string {
	return fmt.Sprintf("遍历已让路给 %s（中断于 %s）", e.reason, e.dir)
}

// entryLister 遍历只用得到「列一页目录」这一件事。
// 抽出来是为了让深度上限与让路中断这两条逻辑能单测——
// 它们决定一轮增量要跑多久、锁要攥多久，是这块最该有测试的地方
type entryLister interface {
	listEntries(cid string, offset int) ([]map[string]interface{}, int, error)
}

// walk115Dir 递归遍历目录，按过滤器分别收集视频（生成 strm）和附属文件（实体落盘）
// assets 为 nil 时只收集视频（整理管线等场景）；skipCids 非空时跳过这些 cid 的子树
// （整理工作区：待整理/已存在/冗余/转存目录，同步库根时不应生成 STRM）
func walk115Dir(ops entryLister, cid, basePath string, videos, assets *[]remoteFile, f *syncFilter, skipCids map[string]bool) error {
	return walk115DirCtl(ops, cid, basePath, videos, assets, f, skipCids, nil)
}

// walk115DirCtl 带范围/中断控制的遍历。ctl 为 nil 时等价于 walk115Dir
func walk115DirCtl(ops entryLister, cid, basePath string, videos, assets *[]remoteFile,
	f *syncFilter, skipCids map[string]bool, ctl *walkCtl) error {
	if ctl == nil {
		ctl = &walkCtl{}
	}
	return walk115DirDepth(ops, cid, basePath, strings.TrimSuffix(ctl.panAbs, "/"), videos, assets, f, skipCids, ctl, 1)
}

// panAbs 是 cid 自己在网盘上的绝对路径，空 = 不记路径缓存
func walk115DirDepth(ops entryLister, cid, basePath, panAbs string, videos, assets *[]remoteFile,
	f *syncFilter, skipCids map[string]bool, ctl *walkCtl, depth int) error {
	dirLabel := basePath
	if dirLabel == "" {
		dirLabel = "(根目录)"
	}
	ctl.dirs++
	offset := 0
	for {
		// 中断检查放在「发请求之前」：让路要的是立刻停下来别再排队等 1 秒
		if ctl.abort != nil {
			if why := ctl.abort(); why != "" {
				return errWalkAborted{reason: why, dir: dirLabel}
			}
		}
		entries, count, err := ops.listEntries(cid, offset)
		if err != nil {
			return err
		}
		ctl.pages++
		// 等待时长并入目录行；简洁模式静默逐目录遍历
		if w := throttle115LastWait(); w > 0 {
			vlog("[网盘读取] 正在读取目录：%s（请求限速等待 %.1f 秒）", dirLabel, w.Seconds())
		} else {
			vlog("[网盘读取] 正在读取目录：%s",dirLabel)
		}
		var seenDirs []model.PathCache
		for _, d := range entries {
			isDir := fmt.Sprint(d["f"]) == "0"
			name := fmt.Sprint(d["n"])
			if isDir {
				subCid := fmt.Sprint(d["cid"])
				if skipCids != nil && skipCids[subCid] {
					log.Printf("%s ○ 跳过整理工作区目录: %s", ctl.logTag(), path.Join(basePath, name))
					continue
				}
				subAbs := ""
				if panAbs != "" {
					subAbs = panAbs + "/" + name
					seenDirs = append(seenDirs, model.PathCache{FileID: subCid, ParentID: cid, Name: name, Path: subAbs})
				}
				// 深度上限：浅遍历只看目标目录这一层。事件带来的文件就在这一层，
				// 往下钻等于把整棵子树重扫一遍（改造前的真实行为）
				if ctl.maxDepth > 0 && depth >= ctl.maxDepth {
					ctl.depthCut++
					continue
				}
				subPath := path.Join(basePath, name)
				if err := walk115DirDepth(ops, subCid, subPath, subAbs, videos, assets, f, skipCids, ctl, depth+1); err != nil {
					return err
				}
			} else {
				ext := strings.ToLower(path.Ext(name))
				size := int64(0)
				if s, ok := d["s"].(float64); ok {
					size = int64(s)
				}
				sha1 := fmt.Sprint(d["sha"])
				if sha1 == "<nil>" {
					sha1 = ""
				}
				rf := remoteFile{
					Fid:      fmt.Sprint(d["fid"]),
					Name:     name,
					Path:     basePath,
					Size:     size,
					PickCode: fmt.Sprint(d["pc"]),
					Sha1:     sha1,
				}
				switch {
				case len(f.videoExts) > 0 && f.videoExts[ext]:
					if videos != nil {
						*videos = append(*videos, rf)
					}
				case len(f.assetExts) > 0 && f.assetExts[ext]:
					rf.IsAsset = true
					if assets != nil {
						*assets = append(*assets, rf)
					}
				}
			}
		}
		rememberDirPaths(seenDirs)
		if len(entries) == 0 || offset+len(entries) >= count {
			break
		}
		offset += len(entries)
	}
	return nil
}

// downloadAssetBytes 下载附属文件内容，按 UA/Cookie 组合重试
// UA 必须与直链签发时一致（headers["User-Agent"]），直链对该 UA 绑定
func downloadAssetBytes(rawURL string, cdnHeaders map[string]string, loginCookie string) ([]byte, error) {
	dlUA := cdnHeaders["User-Agent"]
	if dlUA == "" {
		dlUA = ua115Unified()
	}
	setCookie := cdnHeaders["Cookie"]
	combined := setCookie
	if combined != "" && loginCookie != "" {
		combined += "; "
	}
	combined += loginCookie
	type attempt struct{ ua, cookie string }
	var attempts []attempt
	if setCookie != "" {
		attempts = append(attempts, attempt{dlUA, setCookie}) // 同 UA + 直链下发 Cookie（f=3）
	}
	attempts = append(attempts,
		attempt{dlUA, ""},       // openStrm 实战组合：同 UA，不带 Cookie
		attempt{dlUA, combined}, // 直链 Cookie + 登录 Cookie
		attempt{dlUA, loginCookie},
	)
	var lastErr error
	for _, a := range attempts {
		data, err := httpDownloadUA(rawURL, a.ua, a.cookie)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "403") {
			return nil, err // 非 403（如 404/超时）重试无意义
		}
	}
	return nil, fmt.Errorf("CDN 下载被拒(403)：已尝试 UA/Cookie 全部组合，%v", lastErr)
}

// httpDownloadUA 下载文件内容到内存（附属文件均为小文件），UA 可为空串（发空 UA 头）
func httpDownloadUA(rawURL, ua, cookieHeader string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ua)
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
