package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"115-station/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const releaseGroupMemoryKey = "release-group-memory"

var releaseGroupMemoryMu sync.Mutex

type releaseGroupMemory struct {
	Learned map[string]string `json:"learned"`
	Removed map[string]bool   `json:"removed"`
}

func normalizeReleaseGroup(name string) string {
	runes := []rune(strings.ToLower(strings.TrimSpace(name)))
	if len(runes) > 0 {
		runes[0] = unicode.ToUpper(runes[0])
	}
	return string(runes)
}

func normalizeReleaseGroupMemory(m releaseGroupMemory) releaseGroupMemory {
	out := releaseGroupMemory{Learned: map[string]string{}, Removed: map[string]bool{}}
	for key, removed := range m.Removed {
		if removed {
			out.Removed[strings.ToLower(strings.TrimSpace(key))] = true
		}
	}
	for _, name := range m.Learned {
		name = normalizeReleaseGroup(name)
		key := strings.ToLower(name)
		if name != "" && !out.Removed[key] {
			out.Learned[key] = name
		}
	}
	return out
}

func readReleaseGroupMemory(db *gorm.DB) (releaseGroupMemory, error) {
	m := releaseGroupMemory{Learned: map[string]string{}, Removed: map[string]bool{}}
	if db == nil {
		return m, nil
	}
	var row model.Setting
	err := db.Where("key = ?", releaseGroupMemoryKey).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err = json.Unmarshal([]byte(row.Value), &m); err != nil {
		return m, err
	}
	if m.Learned == nil {
		m.Learned = map[string]string{}
	}
	if m.Removed == nil {
		m.Removed = map[string]bool{}
	}
	return normalizeReleaseGroupMemory(m), nil
}
func writeReleaseGroupMemory(db *gorm.DB, m releaseGroupMemory) error {
	b, err := json.Marshal(normalizeReleaseGroupMemory(m))
	if err != nil {
		return err
	}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&model.Setting{Key: releaseGroupMemoryKey, Value: string(b)}).Error
}
func invalidateReleaseGroupCache() {
	customTeamMu.Lock()
	customTeamsAt = time.Time{}
	customTeamMu.Unlock()
}
func learnedReleaseGroups(db *gorm.DB) []string {
	m, err := readReleaseGroupMemory(db)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(m.Learned))
	for k, g := range m.Learned {
		if !m.Removed[k] {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// 只从明确的末尾 -GROUP 学习，不能拿已学习名单自证，亦不把技术字段、集号和年份当发布组。
var learnedGroupTail = regexp.MustCompile(`-([\p{L}\p{N}@_]{2,40})$`)

func releaseGroupFromName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSuffix(name, ".strm")
	if classifyFile(name) == FileTypeSubtitle {
		return ""
	}
	if classifyFile(name) == FileTypeVideo {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	name = stripVariant(name)
	m := learnedGroupTail.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	g := m[1]
	if isAllDigits(g) {
		return ""
	}
	if rePix.MatchString(g) || reVideo.MatchString(g) || reAudio.MatchString(g) || reType.MatchString(g) || reEffect.MatchString(g) || reDisc.MatchString(g) || reVersion.MatchString(g) || reSeasonEpisode.MatchString(g) {
		return ""
	}
	if strings.EqualFold(g, "DL") || strings.EqualFold(g, "MA") || strings.EqualFold(g, "bit") {
		return ""
	}
	letter := false
	for _, r := range g {
		if unicode.IsLetter(r) {
			letter = true
			break
		}
	}
	if !letter {
		return ""
	}
	return normalizeReleaseGroup(g)
}
func rememberReleaseGroupNames(db *gorm.DB, names []string) error {
	if db == nil {
		return nil
	}
	candidates := map[string]string{}
	for _, name := range names {
		if g := releaseGroupFromName(name); g != "" {
			k := strings.ToLower(g)
			if _, ok := candidates[k]; !ok {
				candidates[k] = g
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	changed := false
	err := func() error {
		releaseGroupMemoryMu.Lock()
		defer releaseGroupMemoryMu.Unlock()
		m, err := readReleaseGroupMemory(db)
		if err != nil {
			return err
		}
		for k, g := range candidates {
			if _, ok := m.Learned[k]; !ok && !m.Removed[k] {
				m.Learned[k] = g
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return writeReleaseGroupMemory(db, m)
	}()
	if err == nil && changed {
		invalidateReleaseGroupCache()
	}
	return err
}
func learnReleaseGroupsFromRecord(db *gorm.DB, rec *model.OrganizeRecord) error {
	if rec == nil || rec.Status != "success" {
		return nil
	}
	var names []string
	for _, f := range unmarshalRecordFiles(rec.Files) {
		if f.Kind == "video" {
			name := f.Orig
			if name == "" {
				name = f.Name
			}
			names = append(names, name)
		}
	}
	return rememberReleaseGroupNames(db, names)
}

// 从本地台账补历史信息，不发任何网盘请求；分页处理，不将整库载入内存。
func scanReleaseGroupMemory(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var rows []model.SyncedFile
	if err := db.Where("kind = ? AND orphan_at IS NULL", "video").FindInBatches(&rows, 500, func(tx *gorm.DB, batch int) error {
		names := make([]string, 0, len(rows)*2)
		for _, sf := range rows {
			names = append(names, ledgerName(sf), sf.AdoptName)
		}
		return rememberReleaseGroupNames(db, names)
	}).Error; err != nil {
		return err
	}
	var recs []model.OrganizeRecord
	return db.Where("status = ?", "success").FindInBatches(&recs, 200, func(tx *gorm.DB, batch int) error {
		for i := range recs {
			if err := learnReleaseGroupsFromRecord(db, &recs[i]); err != nil {
				return err
			}
		}
		return nil
	}).Error
}
func removeReleaseGroupMemory(db *gorm.DB, group string) error {
	group = strings.TrimSpace(group)
	if group == "" || len(group) > 160 {
		return errors.New("发布组名称无效")
	}
	err := func() error {
		releaseGroupMemoryMu.Lock()
		defer releaseGroupMemoryMu.Unlock()
		m, err := readReleaseGroupMemory(db)
		if err != nil {
			return err
		}
		key := strings.ToLower(group)
		delete(m.Learned, key)
		m.Removed[key] = true
		return writeReleaseGroupMemory(db, m)
	}()
	if err == nil {
		invalidateReleaseGroupCache()
	}
	return err
}

// 启动时学习现有库，后续低频补充由全量/增量同步带来的新名称。
func startReleaseGroupLearning(h *Handler) {
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			if err := scanReleaseGroupMemory(h.DB); err != nil {
				log.Printf("[识别规则] 发布组记忆扫描失败: %v", err)
			}
			select {
			case <-ticker.C:
			case <-stopCh:
				return
			}
		}
	}()
}

func renameReleaseGroupMemory(db *gorm.DB, old, name string) error {
	old, name = strings.TrimSpace(old), normalizeReleaseGroup(name)
	if old == "" || name == "" || len([]rune(name)) > 40 || strings.ContainsAny(name, "\r\n/\\\\") {
		return errors.New("发布组名称无效")
	}
	err := func() error {
		releaseGroupMemoryMu.Lock()
		defer releaseGroupMemoryMu.Unlock()
		m, err := readReleaseGroupMemory(db)
		if err != nil {
			return err
		}
		key, next := strings.ToLower(old), strings.ToLower(name)
		if _, ok := m.Learned[key]; !ok {
			return errors.New("原发布组已移除，请刷新")
		}
		delete(m.Learned, key)
		if key != next {
			m.Removed[key] = true
		}
		delete(m.Removed, next)
		m.Learned[next] = name
		return writeReleaseGroupMemory(db, m)
	}()
	if err == nil {
		invalidateReleaseGroupCache()
	}
	return err
}

func (h *Handler) RenameReleaseGroup(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入发布组名称"})
		return
	}
	if err := renameReleaseGroupMemory(h.DB, c.Param("group"), req.Name); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": learnedReleaseGroups(h.DB), "message": "已修改发布组记忆"})
}

func (h *Handler) ListReleaseGroups(c *gin.Context) {
	if err := scanReleaseGroupMemory(h.DB); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": learnedReleaseGroups(h.DB)})
}
func (h *Handler) DeleteReleaseGroup(c *gin.Context) {
	if err := removeReleaseGroupMemory(h.DB, c.Param("group")); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已移除，不再自动学习此发布组；需要时可手动添加"})
}
