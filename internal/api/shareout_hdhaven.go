package api

// 栖影发布分享（shareout.go 调）。基于站点「我来分享」表单与 OpenAPI 字段规范：
//   - 支持 115 分享与 ED2K 离线链接；栖影不支持通过分享表单发布磁力链接（直接跳过）。
//   - 发布前可调 POST /api/account/inspect-link 让站点解析链接大小与文件预览（失败不阻断，用本地整理记录补全）。
//   - 发布接口：POST /api/resources，重复链接与 4xx 拒收均判为跳过不重试。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func hdhavenResolutionOf(pix string) string {
	switch strings.ToLower(strings.TrimSpace(pix)) {
	case "4320p":
		return "8K"
	case "2160p":
		return "4K"
	case "1440p":
		return "2K"
	case "1080p":
		return "1080P"
	case "720p":
		return "720P"
	case "480p", "576p":
		return "480P"
	}
	return ""
}

func hdhavenSourceOf(ri ResourceInfo, ext string) string {
	t := strings.ToUpper(strings.TrimSpace(ri.Type))
	ve := strings.ToUpper(ri.VideoEncode)
	if t == "REMUX" || strings.Contains(ve, "REMUX") {
		return "蓝光原盘/REMUX"
	}
	if strings.EqualFold(ext, "iso") {
		return "蓝光原盘/ISO"
	}
	switch t {
	case "BLURAY":
		return "BDRip/BluRayEncode"
	case "WEB-DL", "WEBRIP":
		return "WEB-DL/WEBRip"
	case "HDTV", "HDTVRIP":
		return "HDTV/HDTVRip"
	}
	return ""
}

func hdhavenVideoCodecOf(ve string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, p := range strings.Split(strings.ToUpper(ve), ".") {
		switch p {
		case "H265", "HEVC", "X265":
			add("HEVC")
		case "H264", "AVC", "X264":
			add("H.264")
		case "AV1":
			add("AV1")
		}
	}
	return out
}

func hdhavenAudioOf(audio string) (codecs []string, channels []string) {
	a := strings.ToUpper(audio)
	if a == "" {
		return nil, nil
	}
	for _, ch := range []string{"7.1", "5.1", "2.0"} {
		if strings.Contains(a, ch) {
			channels = append(channels, ch)
			break
		}
	}
	if strings.Contains(a, "ATMOS") {
		codecs = append(codecs, "杜比全景声")
	}
	compact := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.SplitN(a, ".ATMOS", 2)[0])
	switch {
	case strings.HasPrefix(compact, "TRUEHD"):
		codecs = append(codecs, "TrueHD")
	case strings.HasPrefix(compact, "DTSHD") && strings.Contains(compact, "MA"), strings.HasPrefix(compact, "DTSHDMA"):
		codecs = append(codecs, "DTS-HD MA")
	case strings.HasPrefix(compact, "DTS"):
		codecs = append(codecs, "DTS")
	case strings.HasPrefix(compact, "DDP"), strings.HasPrefix(compact, "DD+"), strings.HasPrefix(compact, "EAC3"):
		codecs = append(codecs, "DDP")
	case strings.HasPrefix(compact, "AC3"):
		codecs = append(codecs, "AC3")
	case strings.HasPrefix(compact, "AAC"):
		codecs = append(codecs, "AAC")
	}
	return codecs, channels
}

func hdhavenEpisodeRange(pl shareOutPayload) string {
	if pl.MediaType != "tv" || len(pl.Seasons) == 0 {
		return ""
	}
	if len(pl.Seasons) > 1 {
		total := 0
		for _, s := range pl.Seasons {
			total += len(pl.Episodes[s])
		}
		mark := fmt.Sprintf("S%02d-S%02d", pl.Seasons[0], pl.Seasons[len(pl.Seasons)-1])
		if total > 0 {
			return fmt.Sprintf("%s · 共 %d 集", mark, total)
		}
		return mark
	}
	s := pl.Seasons[0]
	eps := pl.Episodes[s]
	if len(eps) == 0 {
		return fmt.Sprintf("第%d季", s)
	}
	lo, hi := eps[0], eps[0]
	for _, e := range eps {
		lo, hi = min(lo, e), max(hi, e)
	}
	if lo == hi {
		return fmt.Sprintf("第%d季 · 第%d集", s, lo)
	}
	if hi-lo+1 == len(eps) {
		return fmt.Sprintf("第%d季 · 第%d-%d集", s, lo, hi)
	}
	return fmt.Sprintf("第%d季 · 共 %d 集", s, len(eps))
}

// hdhavenShareBody 发布到栖影的请求体（纯函数）；校验不过返回 errShareOutSkip
func hdhavenShareBody(pl shareOutPayload, cfg shareOutSiteCfg) (map[string]any, error) {
	if pl.Offline == "magnet" {
		return nil, shareOutSkipf("栖影不支持发布磁力链接")
	}
	if pl.Offline == "" && pl.ShareCode == "" {
		return nil, shareOutSkipf("不是 115 分享链接")
	}
	if shareOutBadSource(pl.Info) {
		return nil, shareOutSkipf("枪版资源，不发布到栖影")
	}
	panType := "115"
	if pl.Offline == "ed2k" {
		panType = "ed2k"
	}
	body := map[string]any{
		"media_type":    pl.MediaType,
		"type":          pl.MediaType,
		"tmdb_id":       pl.TmdbID,
		"pan_type":      panType,
		"url":           pl.URL,
		"title":         shareOutHeadline(pl),
		"unlock_points": cfg.UnlockPoints,
		"hide_link":     true,
	}
	if pl.Offline == "" && pl.Code != "" {
		body["access_code"] = pl.Code
	}
	if s := humanSize(pl.SizeBytes); s != "" {
		body["share_size"] = s
	}
	if ep := hdhavenEpisodeRange(pl); ep != "" {
		body["episode_range"] = ep
	}
	if r := hdhavenResolutionOf(pl.Info.Pix); r != "" {
		body["video_resolution"] = []string{r}
	}
	if src := hdhavenSourceOf(pl.Info, pl.Ext); src != "" {
		body["source"] = []string{src}
	}
	if vc := hdhavenVideoCodecOf(pl.Info.VideoEncode); len(vc) > 0 {
		body["video_codec"] = vc
	}
	if ac, ch := hdhavenAudioOf(pl.Info.AudioEncode); len(ac) > 0 || len(ch) > 0 {
		if len(ac) > 0 {
			body["audio"] = ac
		}
		if len(ch) > 0 {
			body["audio_channels"] = ch
		}
	}
	if pl.HasSubs {
		body["subtitle_type"] = []string{"外挂"}
		if len(pl.SubLangs) > 0 {
			body["subtitle_language"] = pl.SubLangs
		}
	}
	if len(pl.Files) > 0 {
		files := pl.Files
		if len(files) > 100 {
			files = files[:100]
		}
		body["file_preview"] = files
		body["file_count"] = len(pl.Files)
	}
	if r := shareOutRemark(pl); r != "" {
		body["remark"] = r
	}
	return body, nil
}

// hdhavenPublishShare 发到栖影（shareOutPublishers 里注册）
func hdhavenPublishShare(pl shareOutPayload, cfg shareOutSiteCfg) (string, int, error) {
	if !hdhavenConfigured(loadHdhavenCfg()) {
		return "", 0, shareOutSkipf("还没配置栖影账号")
	}
	body, err := hdhavenShareBody(pl, cfg)
	if err != nil {
		return "", 0, err
	}
	var ref string
	var points int
	err = hdhavenWeb(fmt.Sprintf("发布分享 %s/%d", pl.MediaType, pl.TmdbID), true, 2*time.Minute, func(c *hdhavenCaller) error {
		// 115 分享可先调一次 inspect-link，顺手补齐站点识别的体积与文件列表（失败不影响提交）
		if pl.Offline == "" {
			req := map[string]string{"url": pl.URL}
			if pl.Code != "" {
				req["access_code"] = pl.Code
			}
			if raw, ierr := c.do("POST", "/api/account/inspect-link", req); ierr == nil {
				var ins struct {
					Data struct {
						Size      string            `json:"size"`
						Files     []json.RawMessage `json:"files"`
						FileCount int               `json:"file_count"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &ins) == nil {
					if ins.Data.Size != "" && body["share_size"] == nil {
						body["share_size"] = ins.Data.Size
					}
					if len(ins.Data.Files) > 0 {
						body["file_preview"] = ins.Data.Files
						if ins.Data.FileCount > 0 {
							body["file_count"] = ins.Data.FileCount
						}
					}
				}
			}
		}
		raw, err := c.do("POST", "/api/resources", body)
		if err != nil {
			var ae *hdhavenAPIErr
			if errors.As(err, &ae) {
				if ae.Status >= 400 && ae.Status < 500 && ae.Status != 429 && !ae.needLogin() && !ae.needSessionVerify() {
					return shareOutRefusal("栖影", ae.Error())
				}
			}
			return err
		}
		var out struct {
			Data struct {
				Slug         string `json:"slug"`
				RewardPoints int    `json:"reward_points"`
				PointsEarned int    `json:"points_earned"`
				Earned       int    `json:"earned"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &out)
		ref = strings.TrimSpace(out.Data.Slug)
		points = max(out.Data.RewardPoints, max(out.Data.PointsEarned, out.Data.Earned))
		return nil
	})
	if err == nil {
		hdhavenForgetLists()
	}
	return ref, points, err
}
