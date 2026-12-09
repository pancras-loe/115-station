package api

import (
	"log"
	"sync"
)

// 网络预载不访问personRunner可变状态，结果通过关闭通道发布给唯一写入worker。
type personPreload struct {
	ready   chan struct{}
	credits *titleCredits
	douban  []vicetkDoubanCelebrity
}

func startPersonPreloads(targets []personTarget, tc *TmdbClient) map[string]*personPreload {
	out := map[string]*personPreload{}
	var jobs []personTarget
	for _, tg := range targets {
		if _, ok := out[tg.key()]; ok {
			continue
		}
		out[tg.key()] = &personPreload{ready: make(chan struct{})}
		jobs = append(jobs, tg)
	}
	var mu sync.Mutex
	next := 0
	for i := 0; i < 2; i++ {
		go func() {
			for {
				mu.Lock()
				if next >= len(jobs) {
					mu.Unlock()
					return
				}
				tg := jobs[next]
				next++
				mu.Unlock()
				entry := out[tg.key()]
				func() {
					defer close(entry.ready)
					defer func() {
						if v := recover(); v != nil {
							log.Printf("[演职人员] 资料预载失败，入库后重试: %v", v)
						}
					}()
					if personLane.stopRequested() || stopRequestedGlobal() {
						return
					}
					if tc != nil {
						entry.credits, _ = fetchTitleCredits(tc, tg.Kind == "tv", tg.TmdbID)
					}
					if tg.Title != "" && tg.Year != "" {
						entry.douban = vicetkDoubanPeopleFor(tg.Title, tg.Year, tg.Kind)
					}
				}()
			}
		}()
	}
	return out
}

func (r *personRunner) usePersonPreload(tg personTarget, it embyTitleItem, loads map[string]*personPreload) {
	entry := loads[tg.key()]
	if entry == nil {
		return
	}
	select {
	case <-entry.ready:
		if entry.credits != nil {
			if r.credits == nil {
				r.credits = map[string]*titleCredits{}
			}
			r.credits[it.Type+":"+providerID(it.ProviderIds, "Tmdb")] = entry.credits
		}
		// 剧集仍需合并季资料；电影可直接复用完整结果。
		if it.Type == "Movie" && len(entry.douban) > 0 {
			if r.douban == nil {
				r.douban = map[string][]vicetkDoubanCelebrity{}
			}
			r.douban[it.ID] = entry.douban
		}
	default:
		// 不阻塞已入库条目的处理，未完成的预载不参与共享缓存写入。
	}
}
