package api

// ==================== 来源链接 TMDB 绑定继承 ====================
//
// 用户在「发现与订阅」或机器人里先选定 TMDB 条目再提交离线下载 / 115 分享转存时，
// DownloadLink 会记下 TmdbID 与 MediaType。
// 自动整理认领到这条来源链接时直接继承该 TMDB 条目，跳过 TMDB 搜索、重名待确认
// （twinHold）、AI 停顿（aiHold）与全局人工确认（ManualConfirm）。
//
// 两道保护避免误绑：
//   1) 多部合集容器目录（含多个非季子目录）拆分后的子条目，不继承顶层容器的绑定；
//      单层套娃目录和多季剧集目录（Season 1 / Season 2 / Specials）仍正常继承。
//   2) 类型冲突保护：绑定为电影但目录内包含多集剧集结构时，放弃继承并回退常规识别。

import (
	"fmt"
	"regexp"
	"strings"

	"115-station/internal/model"
)

// reBindSeasonDir 匹配季目录或特别篇/花絮目录（用于区分「多季剧集」和「多部合集容器」）
var reBindSeasonDir = regexp.MustCompile(`(?i)^((season[ ._-]*|s)\d+|第\s*[\d一二三四五六七八九十百]+\s*季|specials?|sp(\s*\d*)?|ova(\s*\d*)?|oad(\s*\d*)?|extras?|featurettes|bonus)$`)

// isBindSeasonDir 这个目录名是不是季目录 / 特别篇目录
func isBindSeasonDir(name string) bool {
	return reBindSeasonDir.MatchString(strings.TrimSpace(name))
}

// isMultiTitleContainer 容器目录里的直接子目录是否像「多部影片合集」：
//   - 只有 1 个子目录（单层套娃）→ 不是合集，仍属同一部
//   - 多个子目录但全是季目录 / 特别篇（多季剧集）→ 不是合集，仍属同一部
//   - 多个子目录且含非季目录 → 视为多部合集，不把单个 TMDB 绑定套给子条目
func isMultiTitleContainer(subDirs []dirEntry) bool {
	if len(subDirs) <= 1 {
		return false
	}
	for _, d := range subDirs {
		if !isBindSeasonDir(d.Name) {
			return true
		}
	}
	return false
}

// hasBindTypeConflict 绑定的类型与实际目录内容明显冲突：
// 绑定为 movie 时，如果视频列表里出现 2 集及以上不同集号，说明实际是多集剧集，不能强行按电影入库。
// 绑定为 tv 时单集文件很常见，不算冲突。
func hasBindTypeConflict(mediaType string, videoFiles []remoteFile, replaceRules []ReplaceRule) bool {
	if mediaType != "movie" || len(videoFiles) < 2 {
		return false
	}
	type epNum struct{ s, e int }
	eps := map[epNum]bool{}
	for _, f := range videoFiles {
		name := f.Name
		if len(replaceRules) > 0 {
			name = applyReplaceRules(name, replaceRules)
		}
		p := parseFileName(name)
		if p != nil && p.Episode > 0 {
			eps[epNum{s: p.Season, e: p.Episode}] = true
			if len(eps) >= 2 {
				return true
			}
		}
	}
	return false
}

// inheritBoundMedia 检查待整理条目是否命中了带 TMDB 绑定的来源链接，命中则直接拉取该 TMDB 条目。
// 未命中、容器多部合集、类型冲突、或 TMDB 暂时不可达时返回 nil，由调用方平滑回退常规识别。
func (c *orgCtx) inheritBoundMedia(label string, multiContainer bool, fids, names []string, videoFiles []remoteFile) *TmdbMedia {
	if c == nil || c.tc == nil || model.DB == nil {
		return nil
	}
	qFids := append([]string(nil), fids...)
	qNames := append([]string(nil), names...)
	if !multiContainer {
		if c.topFid != "" {
			qFids = append(qFids, c.topFid)
		}
		if c.top != "" {
			qNames = append(qNames, c.top)
		}
	}
	tmdbID, mediaType, ok := dlLinkTmdbFor(model.DB, qFids, qNames)
	if !ok {
		return nil
	}
	if hasBindTypeConflict(mediaType, videoFiles, c.rules) {
		c.onLog(fmt.Sprintf("⚠ %s 来源绑定为电影（tmdb=%d），但目录内含多集剧集，放弃继承并回退常规识别", label, tmdbID))
		return nil
	}
	media, err := c.tc.getByTmdbID(tmdbID, mediaType == "tv")
	if err != nil || media == nil {
		if err != nil {
			c.onLog(fmt.Sprintf("○ %s 继承来源绑定（tmdb=%d）失败，回退常规识别: %v", label, tmdbID, err))
		}
		return nil
	}
	media.matchHow = "来源绑定"
	c.onLog(fmt.Sprintf("✦ 继承提交时绑定的 TMDB: %s → %s (%s)", label, media.Title, media.Year))
	return media
}
