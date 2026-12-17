package api

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// ==================== 目录浏览 ====================

// dirCacheEntry 目录列表缓存（避免选择器反复点开同一路径时重复请求 115）
type dirCacheEntry struct {
	dirs    []gin.H
	count   int
	origin  string
	expires time.Time
}

var (
	dirCacheMu sync.Mutex
	dirCache   = map[string]dirCacheEntry{}
)

const dirCacheTTL = 5 * time.Minute

// List115Dirs 浏览 115 网盘目录（只返回文件夹）
// GET /storage/115/dirs?cid=0[&refresh=1]
func (h *Handler) List115Dirs(c *gin.Context) {
	cid := c.Query("cid")
	if cid == "" {
		cid = "0"
	}
	// 命中缓存直接返回（5 分钟）。refresh=1 是选择器上的「刷新」按钮：
	// 用户刚在 115 上新建的文件夹，没有它要等缓存过期才看得到。
	// 只跳过读缓存，结果照常写回，后续普通打开拿到的就是新列表
	refresh := c.Query("refresh") == "1"
	// ?account= 浏览附加账号（account115.go）；缓存键按账号分开
	acct, err := acctOfQuery(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	key := dirCacheKey(acct, cid)
	if e, ok := dirCacheGet(key); ok && !refresh {
		c.JSON(http.StatusOK, gin.H{"data": e.dirs, "cid": cid, "count": e.count, "origin": e.origin, "channel": "cache"})
		return
	}

	// 统一操作通道：主号 OpenAPI 优先、Cookie 回退；附加账号只走 Cookie
	ops, err := h.opsFor(acct)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	dirs, count, origin, err := ops.listDirs(cid)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	dirCachePut(key, dirs, count, origin)

	c.JSON(http.StatusOK, gin.H{"data": dirs, "cid": cid, "channel": ops.channelName(), "count": count, "origin": origin})
}

func dirCacheGet(cid string) (dirCacheEntry, bool) {
	dirCacheMu.Lock()
	defer dirCacheMu.Unlock()
	e, ok := dirCache[cid]
	if !ok || !time.Now().Before(e.expires) {
		return dirCacheEntry{}, false
	}
	return e, true
}

// dirCachePut 写入缓存（超过 500 项时清空防止膨胀）
func dirCachePut(cid string, dirs []gin.H, count int, origin string) {
	dirCacheMu.Lock()
	defer dirCacheMu.Unlock()
	if len(dirCache) > 500 {
		dirCache = map[string]dirCacheEntry{}
	}
	dirCache[cid] = dirCacheEntry{dirs: dirs, count: count, origin: origin, expires: time.Now().Add(dirCacheTTL)}
}

// cachedListDirs 目录选择器用的读：先看缓存，没有再列并写回
func cachedListDirs(ops *pan115Ops, cid string) ([]gin.H, error) {
	key := dirCacheKey(ops.acct, cid)
	if e, ok := dirCacheGet(key); ok {
		return e.dirs, nil
	}
	dirs, count, origin, err := ops.listDirs(cid)
	if err != nil {
		return nil, err
	}
	dirCachePut(key, dirs, count, origin)
	return dirs, nil
}

// fetch115Dirs 调用 115 webapi 获取目录下的文件夹列表（多镜像自动回退）
// 返回文件夹列表、目录总条目数、命中的域名
func fetch115Dirs(cookie, ua, cid string) ([]gin.H, int, string, error) {
	if cookie == "" {
		return nil, 0, "", fmt.Errorf("Cookie 为空，请先扫码登录")
	}

	// 翻页取全：目录选择器此前只取第一页（1150 条），大目录后面的文件夹看不到
	dirs := make([]gin.H, 0, 64)
	count, origin := 0, ""
	offset := 0
	for {
		entries, c, o, err := fetch115FilesPage(cookie, ua, cid, offset)
		if err != nil {
			return nil, 0, "", err
		}
		count, origin = c, o
		for _, d := range entries {
			if fmt.Sprint(d["f"]) == "0" {
				dirs = append(dirs, gin.H{"cid": fmt.Sprint(d["cid"]), "name": fmt.Sprint(d["n"])})
			}
		}
		offset += len(entries)
		if len(entries) == 0 || offset >= count {
			break
		}
	}
	return dirs, count, origin, nil
}

// Resolve115Path 把网盘绝对路径逐段解析为 cid（供前端手填路径时换算）
// GET /storage/115/resolve?path=/影视测试/俱乐部
// 逐段匹配目录名，与选择器共用目录列表缓存：此前每次都逐段现查，
// 选择器里「上级」「跳转」一次就是路径深度那么多次 115 请求（每次还要等节流）
func (h *Handler) Resolve115Path(c *gin.Context) {
	p := strings.Trim(c.Query("path"), "/ \t")
	if p == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "路径为空"})
		return
	}
	acct, err := acctOfQuery(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ops, err := h.opsFor(acct)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	cid := "0"
	for i, seg := range strings.Split(p, "/") {
		dirs, err := cachedListDirs(ops, cid)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "读取目录失败: " + err.Error()})
			return
		}
		found := ""
		for _, d := range dirs {
			if fmt.Sprint(d["name"]) == seg {
				found = fmt.Sprint(d["cid"])
				break
			}
		}
		if found == "" {
			c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("路径不存在：/%s（第 %d 段 %q 未找到）", p, i+1, seg)})
			return
		}
		cid = found
	}
	c.JSON(http.StatusOK, gin.H{"cid": cid, "path": "/" + p})
}

// Resolve115CID 把 cid 反查为可读的网盘绝对路径，供配置页回显历史配置。
// GET /storage/115/path?cid=123456
func (h *Handler) Resolve115CID(c *gin.Context) {
	cid := strings.TrimSpace(c.Query("cid"))
	if cid == "" || cid == "0" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cid 为空"})
		return
	}
	acct, err := acctOfQuery(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	cookie, err := h.cookieOf(acct)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var p string
	if acct == acctMain {
		p = absPathOf(cookie, cid)
	} else if abs, err := acctDirAbs(cookie, cid); err == nil {
		p = abs // 附加账号不写路径缓存（account115.go 文件头）
	}
	if p == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "无法解析该 cid 对应的目录路径"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"cid": cid, "path": p})
}

// build115FileQuery 构造 115 文件列表查询参数
// 与 p115client web 通道默认参数一致（asc/cid/cur/fc_mix/o/offset/limit/show_dir），
// 多余参数曾被怀疑参与触发风控，保持最简
func build115FileQuery(cid string, offset int) url.Values {
	return url.Values{
		"asc":      {"1"},
		"cid":      {cid},
		"cur":      {"1"},
		"fc_mix":   {"1"},
		"o":        {"user_ptime"},
		"offset":   {fmt.Sprint(offset)},
		"limit":    {"1150"},
		"show_dir": {"1"},
	}
}

// localDirLimit 本地目录单次返回上限（有界读取，大目录/网络挂载不全量扫描）
const localDirLimit = 1000

// ListLocalDirs 浏览本地文件系统目录
// GET /storage/local/dirs?path=C:\media
// 注意：浏览的是 115-Station 进程所在机器（Docker 部署时是容器内文件系统，卷挂载点也在其中）
func (h *Handler) ListLocalDirs(c *gin.Context) {
	path := c.Query("path")
	if path == "" {
		// 空路径时返回顶层：Windows 枚举盘符，Linux/Docker 列根目录
		if runtime.GOOS == "windows" {
			c.JSON(http.StatusOK, gin.H{"data": listWindowsDrives(), "path": ""})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": localMountedDirs(), "path": ""})
		return
	}

	// 有界读取：NAS 挂载（CIFS/NFS）下大目录全量 readdir + 排序可能要求数秒，
	// 只读前 localDirLimit+1 条即可判断截断；ReadDir(n) 不会预读整个目录
	f, err := os.Open(path)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	defer f.Close()
	entries, readErr := f.ReadDir(localDirLimit + 1)
	if readErr != nil && len(entries) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": readErr.Error()})
		return
	}
	truncated := len(entries) > localDirLimit
	if truncated {
		entries = entries[:localDirLimit]
	}

	dirs := make([]gin.H, 0)
	// 父目录
	parent := filepath.Dir(path)
	if parent != path {
		dirs = append(dirs, gin.H{"path": parent, "name": ".."})
	}
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, gin.H{"path": filepath.Join(path, e.Name()), "name": e.Name()})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return fmt.Sprint(dirs[i]["name"]) < fmt.Sprint(dirs[j]["name"]) })

	c.JSON(http.StatusOK, gin.H{"data": dirs, "path": path, "truncated": truncated})
}

// localMountedDirs 从运行时挂载表获取Compose YAML实际生效的容器目标路径。
// 不依赖容器持有宿主Compose文件，也不向前端暴露宿主源路径。
func localMountedDirs() []gin.H {
 b,e:=os.ReadFile("/proc/self/mountinfo");if e!=nil{return listUnixRootDirs()};out:=[]gin.H{};seen:=map[string]bool{}
 for _,line:=range strings.Split(string(b),"\n"){fields:=strings.Fields(line);if len(fields)<6{continue};p:=strings.NewReplacer(`\040`," ",`\011`,"\t",`\134`,`\`).Replace(fields[4]);if p=="/"||p=="/proc"||strings.HasPrefix(p,"/proc/")||p=="/sys"||strings.HasPrefix(p,"/sys/")||p=="/dev"||strings.HasPrefix(p,"/dev/"){continue};if st,e:=os.Stat(p);e==nil&&st.IsDir()&&!seen[p]{seen[p]=true;out=append(out,gin.H{"path":p,"name":p})}}
 sort.Slice(out,func(i,j int)bool{return fmt.Sprint(out[i]["path"])<fmt.Sprint(out[j]["path"])});if len(out)==0{return listUnixRootDirs()};return out
}
// listWindowsDrives 枚举 Windows 盘符
func listWindowsDrives() []gin.H {
	var drives []gin.H
	for _, letter := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		p := string(letter) + ":\\"
		if _, err := os.Stat(p); err == nil {
			drives = append(drives, gin.H{"path": p, "name": p})
		}
	}
	return drives
}

// listUnixRootDirs 列出 Linux/Docker 根目录下的文件夹（/media、/data 等挂载点在此可见）
func listUnixRootDirs() []gin.H {
	entries, err := os.ReadDir("/")
	if err != nil {
		return []gin.H{}
	}
	dirs := make([]gin.H, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, gin.H{"path": "/" + e.Name(), "name": e.Name()})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return fmt.Sprint(dirs[i]["name"]) < fmt.Sprint(dirs[j]["name"]) })
	return dirs
}
