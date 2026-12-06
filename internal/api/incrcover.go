package api

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// 增量同步的「封面收尾」（2026-12-05）
//
// 用户口径：库里少了一部片 / 多了一部片 → 只重画那个媒体库的封面 + 更新角标数字，
// 没变动的库一张都不许重画。
//
// 此前只有「同步媒体库」流水线的 ⑧ 阶段干这件事，而 ⑧ 看的是 ② 阶段刚算出来的
// ChangedPaths：定时增量（30 秒一轮）先把事件吃掉之后，② 永远是一轮空转，
// ⑧ 就永远报「本轮无变动，无需重画媒体库海报」——2026-12-05 现场：
// 星河战队：入侵 移出动漫电影、Emby 条目已删除，五个库封面的 md5 一个都没变。
//
// 所以在增量轮自己收尾：本轮真的动过路径（ChangedPaths 非空）就排一次
// **只针对命中库**的重画。流水线跑的时候让路给它自己的 ⑧ 阶段（incrParams.NoCoverTail）。

// incrCoverDebounce 攒多久再画。30 秒一轮的定时同步一次只动一两个目录，
// 但整理 / 刮削连着跑时会连着来好几轮，攒一下再画，别让同一个库一分钟内重画五遍。
// 同时给 Emby 留出把删掉的条目算进 ItemCount 的时间（角标数字取的是它）
const incrCoverDebounce = 15 * time.Second

// incrCoverRetryGap 覆盖生成正在跑（手动 / 流水线 ⑧）时的重试间隔
const incrCoverRetryGap = 10 * time.Second

var incrCoverTail = struct {
	sync.Mutex
	timer *time.Timer
	paths []string
}{}

// noteIncrCoverChanged 记下本轮变动的本地路径，稍后合并成一次定向重画
func (h *Handler) noteIncrCoverChanged(changed []string) {
	if len(changed) == 0 {
		return
	}
	if cfg, ok := loadEmbyRefreshCfg(); !ok || !cfg.enabled() {
		return // 没配 Emby：封面推给谁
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
	// 路径必须是 Emby 视角的：媒体库的 Locations 是宿主机挂载点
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
		// 正在画（用户手动点了、或者流水线 ⑧ 在跑）：等一会儿再来，别把这一轮丢掉，
		// 否则角标数字就停在旧值上，直到下一次有变动
		if !strings.Contains(err.Error(), "正在生成") || attempt >= 3 {
			log.Printf("[媒体库海报] ○ 增量收尾没画成：%v", err)
			return
		}
		time.Sleep(incrCoverRetryGap)
	}
}
