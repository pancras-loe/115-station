package api

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// 增量同步的「封面收尾」：本轮真动过路径（ChangedPaths 非空）时，
// 延迟合并并只重画变动路径命中的媒体库封面，不重画未变动的库。

const incrCoverDebounce = 15 * time.Second
const incrCoverRetryGap = 10 * time.Second

var incrCoverTail = struct {
	sync.Mutex
	timer *time.Timer
	paths []string
}{}

// changedEmbyPaths 把「本轮变动的本地路径」换算成 Emby 视角的路径。
func changedEmbyPaths(local []string) []string {
	if len(local) == 0 {
		return nil
	}
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		return local
	}
	return mapChangedEmbyPaths(cfg, local)
}

func mapChangedEmbyPaths(cfg embyRefreshCfg, local []string) []string {
	if len(local) == 0 {
		return nil
	}
	out := make([]string, 0, len(local))
	for _, p := range local {
		out = append(out, embyPathOf(cfg, p))
	}
	return dedupeStrings(out)
}

// noteIncrCoverChanged 记下本轮变动的本地路径，稍后合并成一次定向重画
func (h *Handler) noteIncrCoverChanged(changed []string) {
	if len(changed) == 0 {
		return
	}
	if cfg, ok := loadEmbyRefreshCfg(); !ok || !cfg.enabled() {
		return
	}
	incrCoverTail.Lock()
	defer incrCoverTail.Unlock()
	incrCoverTail.paths = append(incrCoverTail.paths, changed...)
	if incrCoverTail.timer != nil {
		incrCoverTail.timer.Stop()
	}
	incrCoverTail.timer = time.AfterFunc(incrCoverDebounce, func() { h.flushIncrCover() })
}

// flushIncrCover 攒够了：只重画变动路径命中的媒体库
func (h *Handler) flushIncrCover() {
	incrCoverTail.Lock()
	paths := dedupeStrings(incrCoverTail.paths)
	incrCoverTail.paths = nil
	incrCoverTail.timer = nil
	incrCoverTail.Unlock()
	if len(paths) == 0 {
		return
	}
	defer func() { _ = recover() }()
	embyPaths := changedEmbyPaths(paths)
	for attempt := 0; ; attempt++ {
		n, done, skipped, err := h.runCoverGenScoped(embyPaths)
		if err == nil {
			note := fmt.Sprintf("[媒体库海报] ✓ 增量收尾：重画 %d 个媒体库（%s）", n, strings.Join(done, "、"))
			if len(skipped) > 0 {
				note += "；跳过 " + strings.Join(skipped, "；")
			}
			log.Printf("%s", note)
			return
		}
		if !strings.Contains(err.Error(), "正在生成") || attempt >= 3 {
			log.Printf("[媒体库海报] ○ 增量收尾没画成：%v", err)
			return
		}
		time.Sleep(incrCoverRetryGap)
	}
}
