package api

// VICETK（2026-11-28）：刮削生成的 NFO 内容缓存（按 tmdbID），用于 Emby FullRefresh
// 覆写后的回写（vicetktransmark.go vicetkRewriteNFOAfterRefresh）。
// Emby 刷新会把磁盘 NFO 换成它自己的导出格式（剥 order/thumb），我们延迟 15s
// 把原版写回。缓存只留最近刮削的片目（LRU 50 条，刮削场景足够）。

import (
	"strconv"
	"sync"
)

type vicetkNFOEntry struct {
	path string
	body []byte
}

var (
	vicetkNFOmu    sync.Mutex
	vicetkNFOcache = map[string]vicetkNFOEntry{} // key: "movie:661579" / "tv:949"
	vicetkNFOorder []string                      // LRU 顺序
)

// vicetkCacheScrapedNFO 记一次刮削写盘的 NFO（movieNFO/tvNFO 写盘成功后调用）
func vicetkCacheScrapedNFO(mediaType string, tmdbID int, path string, body []byte) {
	if tmdbID <= 0 || path == "" || len(body) == 0 {
		return
	}
	key := mediaType + ":" + strconv.Itoa(tmdbID)
	vicetkNFOmu.Lock()
	defer vicetkNFOmu.Unlock()
	vicetkNFOcache[key] = vicetkNFOEntry{path: path, body: append([]byte(nil), body...)}
	for i, existing := range vicetkNFOorder {
		if existing == key {
			vicetkNFOorder = append(vicetkNFOorder[:i], vicetkNFOorder[i+1:]...)
			break
		}
	}
	vicetkNFOorder = append(vicetkNFOorder, key)
	for len(vicetkNFOorder) > 50 {
		old := vicetkNFOorder[0]
		vicetkNFOorder = vicetkNFOorder[1:]
		delete(vicetkNFOcache, old)
	}
}

// vicetkLatestScrapedNFO 拿一部片最近刮削的 NFO（无缓存返回空 path）
func vicetkLatestScrapedNFO(tmdbID int, mediaType string) vicetkNFOEntry {
	vicetkNFOmu.Lock()
	defer vicetkNFOmu.Unlock()
	return vicetkNFOcache[mediaType+":"+strconv.Itoa(tmdbID)]
}
