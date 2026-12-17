package api

// 同片多份按重命名前的线索分组；字幕只作标注，不拿来推断音轨。
// 名称分段识别的思路参考本机 NameTool SceneNameParser，未引入其代码或 ffprobe 依赖。
import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"115-station/internal/model"
)

type mediaCopiesConfig struct {
	Resolution bool `json:"multi_resolution"`
	Audio      bool `json:"multi_audio"`
	Version    bool `json:"multi_version"`
	configured bool
}

func loadMediaCopiesConfig() mediaCopiesConfig {
	var c mediaCopiesConfig
	raw := modelSettingValue("org-basic")
	_ = json.Unmarshal([]byte(raw), &c)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &fields)
	// 老配置没有新字段时保留原人工选择流程；首次保存新表单后停用旧超时。
	for _, k := range []string{"multi_resolution", "multi_audio", "multi_version"} {
		if _, ok := fields[k]; ok {
			c.configured = true
		}
	}
	if !c.Resolution { c.Audio=false; c.Version=false }
	return c
}

type mediaCopyFacts struct {
	Pix       string
	Audio     map[string]bool
	Versions  string
	Subtitles map[string]bool
}

var copyDimensions = regexp.MustCompile(`(?i)\b(\d{3,4})\s*[x×*]\s*(\d{3,4})\b`)
var copyLanguageParts = regexp.MustCompile(`[.+＋/、|｜\[\]【】()（）;；]+`)
var copyParallelAudio = regexp.MustCompile(`([国國粤粵英日韩韓法德俄普]{2,})(?:语|語|双语|雙語|多语|多語|多音轨|音轨|配音)`)
var copyVersionTokens = regexp.MustCompile(`(?i)\b(IMAX|DOVI|DV|DOLBY[ ._-]*VISION|EXTENDED|EXT|DIRECTOR[ ._'’-]*S?[ ._-]*CUT|DC|3D)\b|杜比视界|杜比視界|加长版|加長版|导演剪辑版|導演剪輯版`)

func copyLanguageMarks(text string) map[string]bool {
	out := map[string]bool{}
	aliases := map[string][]string{
		"国": {"国语", "國語", "普通话", "普通話", "国配", "國配", "mandarin", "cmn"},
		"粤": {"粤语", "粵語", "粤配", "粵配", "cantonese", "yue"},
		"英": {"英语", "英語", "english", "eng"}, "日": {"日语", "日語", "japanese", "jpn"},
		"韩": {"韩语", "韓語", "korean", "kor"}, "法": {"法语", "法語", "french"},
		"德": {"德语", "德語", "german"}, "俄": {"俄语", "俄語", "russian"},
	}
	lower := strings.ToLower(text)
	for lang, words := range aliases {
		for _, word := range words {
			if strings.Contains(lower, word) && (len([]rune(word)) != len(word) || condTokenHit(lower, "", word)) {
				out[lang] = true
				break
			}
		}
	}
	for _, m := range copyParallelAudio.FindAllStringSubmatch(text, -1) {
		for _, r := range m[1] {
			k := string(r)
			switch k {
			case "國", "普":
				k = "国"
			case "粵":
				k = "粤"
			case "韓":
				k = "韩"
			}
			out[k] = true
		}
	}
	return out
}

func mediaCopyFactsOf(name string) mediaCopyFacts {
	f := mediaCopyFacts{Pix: ParseResourceInfo(name).Pix, Audio: map[string]bool{}, Subtitles: map[string]bool{}}
	if m := copyDimensions.FindStringSubmatch(name); m != nil {
		w, _ := strconv.Atoi(m[1])
		h, _ := strconv.Atoi(m[2])
		f.Pix = probePix(w, h)
	}
	switch f.Pix {
	case "4320p", "1440p": // 超出四档的不与既有四档混同。
	case "576p":
		f.Pix = "480p"
	}
	for _, part := range copyLanguageParts.Split(name, -1) {
		subtitle := strings.Contains(part, "字幕") || strings.Contains(part, "中字") || strings.Contains(part, "双字")
		// 先切开字幕段，避免「国粤音轨+简繁英字幕」被判成国粤英音轨。
		if subtitle {
			for _, k := range []string{"简", "繁", "中", "英"} {
				if strings.Contains(part, k) {
					f.Subtitles[k] = true
				}
			}
			continue
		}
		for k := range copyLanguageMarks(part) {
			f.Audio[k] = true
		}
	}
	versions := map[string]bool{}
	for _, token := range copyVersionTokens.FindAllString(name, -1) {
		t := strings.ToUpper(token)
		switch {
		case t == "IMAX":
			versions["IMAX"] = true
		case t == "3D":
			versions["3D"] = true
		case t == "EXT" || t == "EXTENDED" || strings.Contains(t, "加长") || strings.Contains(t, "加長"):
			versions["加长版"] = true
		case t == "DC" || strings.Contains(t, "DIRECTOR") || strings.Contains(t, "导演") || strings.Contains(t, "導演"):
			versions["导演剪辑版"] = true
		default:
			versions["杜比视界"] = true
		}
	}
    for _,token:=range []string{"REMUX","BLURAY","WEB-DL","WEBRIP","ITUNES"}{if condTokenHit(strings.ToLower(name),"",strings.ToLower(token)){versions[token]=true}}
	var keys []string
	for k := range versions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	f.Versions = strings.Join(keys, "+")
	return f
}

const copyAudioCoveredReason = "库内同分辨率版本的音轨已包含新版音轨"

func copyAudioCovered(why string) bool { return why == copyAudioCoveredReason }

func copySetContains(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for k := range b {
		if !a[k] {
			return false
		}
	}
	return true
}

// relation：-2 可共存；-1 旧音轨覆盖新；1 新音轨覆盖旧；0 同组按洗版画质比较。
func (c mediaCopiesConfig) relation(a, b mediaCopyFacts) int {
    if !c.Resolution { if a.Pix!=""&&b.Pix!=""&&a.Pix!=b.Pix { rank:=func(p string)int{n,_:=strconv.Atoi(strings.TrimSuffix(strings.ToLower(p),"p"));return n};if rank(a.Pix)>rank(b.Pix){return 3};return -3 };return 0 }
	if c.Resolution && a.Pix != "" && b.Pix != "" && a.Pix != b.Pix {
		return -2
	}
	if c.Version && a.Versions != b.Versions {
		return -2
	}
	if !c.Audio || len(a.Audio) == 0 || len(b.Audio) == 0 {
		return 0
	}
	// 不允许跨分辨率以音轨覆盖关系淘汰旧版。
	if a.Pix != "" && b.Pix != "" && a.Pix != b.Pix {
		return 0
	}
	ab, ba := copySetContains(a.Audio, b.Audio), copySetContains(b.Audio, a.Audio)
	if ab && !ba {
		return 1
	}
	if ba && !ab {
		return -1
	}
	if !ab && !ba {
		return -2
	}
	return 0
}

// copyJudgeName 保留实际文件名中的季集信息，将原目录/原名仅作为技术信息补充。
func copyJudgeName(name, hint string) string {
	f := mediaCopyFactsOf(name)
	h := mediaCopyFactsOf(hint)
	if copyDimensions.MatchString(name) {
		name = rePix.ReplaceAllString(name, "")
	}
	if f.Pix == "" {
		f.Pix = h.Pix
	}
	// 文件上的具体标注优先于整包目录的合集标注，避免把「国粤合集/粤语版.mkv」误认为国粤音轨。
	if len(f.Audio) == 0 {
		for k := range h.Audio {
			f.Audio[k] = true
		}
	}
	if f.Versions == "" {
		f.Versions = h.Versions
	}
	var audio []string
	for _, k := range []string{"国", "粤", "英", "日", "韩", "法", "德", "俄"} {
		if f.Audio[k] {
			audio = append(audio, k)
		}
	}
	extra := f.Pix + "." + f.Versions
	if len(audio) > 0 {
		extra += "." + strings.Join(audio, "") + "语音轨"
	}
	// 用已知视频扩展名收尾，让后续 probeJudgeName 不会把补充标记当作扩展名剥掉。
	stem := name
	ext := pathExt(name)
	if classifyFile(name) == FileTypeVideo {
		stem = strings.TrimSuffix(name, ext)
	} else {
		ext = ""
	}
	if m := reTeam.FindStringIndex(stem); m != nil {
		return stem[:m[0]] + "." + extra + stem[m[0]:] + ext
	}
	return stem + "." + extra + ext
}

func copyRemoteName(f remoteFile) string {
	if f.CopyHint != "" {
		return f.CopyHint
	}
	name := copyJudgeName(f.Name, f.Path)
	if info, ok := cachedProbe(probeKey(f)); ok && info != nil {
		name = probeJudgeName(name, &mediaOverlay{Res: probeResource(info)})
	}
	return name
}

// 只读取这部片已有的整理记录；原目录在首次整理时保存，后续改名不丢语言线索。
func copyLedgerNames(media *TmdbMedia, rows []model.SyncedFile) map[string]string {
	out := map[string]string{}
	for _, sf := range rows {
		out[sf.FileID] = ledgerName(sf)
	}
	if model.DB == nil || media == nil {
		return out
	}
	var recs []model.OrganizeRecord
	model.DB.Select("files", "source").Where("tmdb_id = ? AND media_type = ?", media.TmdbID, media.MediaType).Order("id ASC").Find(&recs)
	for _, rec := range recs {
		for _, f := range unmarshalRecordFiles(rec.Files) {
			if _, ok := out[f.Fid]; !ok {
				continue
			}
			orig := f.Orig
			if orig == "" {
				orig = f.Name
			}
			out[f.Fid] = copyJudgeName(ledgerNameOfFile(rows, f.Fid), copyJudgeName(orig, f.Dir+"/"+rec.Source))
		}
	}
	for _, sf := range rows {
		if info, ok := cachedProbe(probeKey(remoteFile{PickCode: sf.PickCode, Sha1: sf.Sha1})); ok && info != nil {
			res := probeResource(info)
			if info.Video != nil && info.Video.Width == 1920 {
				res.Pix = "1080p"
			}
			out[sf.FileID] = probeJudgeName(out[sf.FileID], &mediaOverlay{Res: res})
		}
	}
	return out
}

func ledgerNameOfFile(rows []model.SyncedFile, fid string) string {
	for _, sf := range rows {
		if sf.FileID == fid {
			return ledgerName(sf)
		}
	}
	return ""
}

// 同批先按电影/季集筛选，避免模板带画质字段时绕过查重；只筛当前批，不提前搬动库内文件。
func selectMediaCopies(videos []remoteFile, keyOf func(remoteFile) string, rules []washRule) (keep, drop []remoteFile) {
	c := loadMediaCopiesConfig()
	if !c.configured {
		return videos, nil
	}
	for _, v := range videos {
		rejected := false
		var losers []int
		for i, old := range keep {
			if keyOf(v) != keyOf(old) {
				continue
			}
			if v.Sha1 != "" && strings.EqualFold(v.Sha1, old.Sha1) {
				rejected = true
				break
			}
			a, b := copyRemoteName(v), copyRemoteName(old)
			r := c.relation(mediaCopyFactsOf(a), mediaCopyFactsOf(b))
			if r == -2 {
				continue
			}
			cmp := r
			if r == 0 {
				cmp, _ = washCompareFiles(washFile{Name: a, Size: v.Size}, washFile{Name: b, Size: old.Size}, rules)
			}
			if cmp <= 0 {
				rejected = true
				break
			}
			losers = append(losers, i)
		}
		if rejected {
			drop = append(drop, v)
			continue
		}
		for i := len(losers) - 1; i >= 0; i-- {
			j := losers[i]
			drop = append(drop, keep[j])
			keep = append(keep[:j], keep[j+1:]...)
		}
		keep = append(keep, v)
	}
	return
}

// 已有 #B、#C 时也不能重复分配，必须核对真实台账的所有名字。
func nextCopyName(name string, rows []model.SyncedFile) string {
	used := map[string]bool{}
	for _, sf := range rows {
		used[path.Base(sf.RelPath)] = true
	}
	for l := 'A'; l <= 'Z'; l++ {
		n := withVariant(name, string(l))
		if !used[strmNameOf(n)] && !used[legacyStrmNameOf(n)] {
			return n
		}
	}
	for i := 27; ; i++ {
		n := withVariant(name, strconv.Itoa(i))
		if !used[strmNameOf(n)] && !used[legacyStrmNameOf(n)] {
			return n
		}
	}
}

func normalizeMediaCopiesSetting(raw string) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return "", err
	}
	for _, key := range []string{"multi_resolution", "multi_audio", "multi_version"} {
		if value, ok := fields[key]; ok {
			var enabled bool
			if err := json.Unmarshal(value, &enabled); err != nil || string(value) == "null" {
				return "", fmt.Errorf("%s 必须为布尔开关", key)
			}
		}
	}
    if string(fields["multi_resolution"])=="false" {fields["multi_audio"]=json.RawMessage("false");fields["multi_version"]=json.RawMessage("false")}
	delete(fields, "dup_auto_hours")
	delete(fields, "dup_auto_action")
	data, err := json.Marshal(fields)
	return string(data), err
}

func copyIdentity(mediaType string, f remoteFile, dir string) string {
	if mediaType == "tv" {
		if k := washRangeKey(f.Name); k != "" {
			return dir + "/" + k
		}
		return dir + "/unknown/" + f.Fid
	}
	return path.Clean(dir)
}
