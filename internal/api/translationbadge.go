package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"115-station/internal/model"
)

// 按当前片目本地复核标记显示，不把仅命中翻译缓存当作完成。
func localTitleTranslationVerified(root, key string) bool {
	dir := filepath.Join(root, filepath.FromSlash(key))
	pattern := filepath.Join(dir, "*.nfo.vicetk-translation.json")
	if isSoloTitleKey(key) {
		pattern = filepath.Join(filepath.Dir(dir), soloTitleStem(key)+".nfo.vicetk-translation.json")
	}
	files, _ := filepath.Glob(pattern)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var mark model.MediaAudit
		if json.Unmarshal(raw, &mark) != nil || mark.Scope != "translation" || mark.State != "verified" || mark.Issues != "[]" {
			continue
		}
		// NFO 更新后旧标记失效，等中文化复核重新确认。
		nfo := strings.TrimSuffix(file, ".vicetk-translation.json")
		ns, err := os.Stat(nfo)
		if err != nil {
			continue
		}
		ms, err := os.Stat(file)
		if err == nil && !ns.ModTime().After(ms.ModTime()) {
			return true
		}
	}
	return false
}
