package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"115-station/internal/model"
)

// 按当前片目本地复核标记显示，不把仅命中翻译缓存当作完成。
func localTitleTranslationVerified(root, key string) bool {ok,_:=localTitleTranslationState(root,key);return ok}

func localTitleTranslationState(root,key string)(bool,[]string) {
	dir := filepath.Join(root, filepath.FromSlash(key))
	pattern := filepath.Join(dir, "*.nfo.vicetk-translation.json")
	if isSoloTitleKey(key) {
		pattern = filepath.Join(filepath.Dir(dir), soloTitleStem(key)+".nfo.vicetk-translation.json")
	}
	files, _ := filepath.Glob(pattern)
    var issues []string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var mark model.MediaAudit
        if json.Unmarshal(raw,&mark)!=nil||mark.Scope!="translation"{continue}
        nfoPath:=strings.TrimSuffix(file,".vicetk-translation.json");if _,e:=os.Stat(nfoPath);e!=nil{continue}
        if mark.State!="verified"||mark.Issues!="[]"{var pending []string;if json.Unmarshal([]byte(mark.Issues),&pending)==nil{issues=append(issues,pending...)};continue}
		// NFO 更新后旧标记失效，等中文化复核重新确认。
		nfo := strings.TrimSuffix(file, ".vicetk-translation.json")
		ns, err := os.Stat(nfo)
		if err != nil {
			continue
		}
		ms, err := os.Stat(file)
		if err == nil && !ns.ModTime().After(ms.ModTime()) {
			return true,nil
		}
	}
    if len(issues)==0{issues=[]string{"尚无有效中文化复核记录，或NFO更新后需要重新复核"}}
	return false,dedupeStrings(issues)
}
