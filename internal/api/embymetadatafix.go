package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// ==================== 批量把已有媒体库的元数据保存器改成只开 VICETK NFO ====================
//
// 2026-12 需求：新建库的默认值改成只开 VICETK NFO（embylibcreate.go 的 buildEmbyLibOptionsEx），
// 已经建好的库不能只靠用户逐个去 Emby 里点——这里一次性改过去（用户明确选了「直接批量改」，不弹二次确认）。
//
// 只动 LibraryOptions 里的两项：MetadataSavers、SaveLocalMetadata。**其余字段必须原样回写**，
// 所以读列表时用 map[string]any 接原始 JSON，而不是 embyVirtualFolder（那个只解析了用得到的几项，
// 拿它拼回去会把下载器、图像选项、语言、路径信息统统清掉）。
//
// 跳过规则：合集 / 播放列表没有元数据保存器；Emby 没给 LibraryOptions 或者里面没有 MetadataSavers 字段
// （版本太老 / 这个库本来就不管元数据）也不动；已经是只开 VICETK NFO 的算跳过，重复点也安全（幂等）。
//
// 只调 Emby、零 115 请求，跟建库共用 embyLibCreateMu：两边同时改同一个库的选项会互相盖掉。

// embySaverSkip 一个没动的库
type embySaverSkip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// embySaverFail 一个改失败的库
type embySaverFail struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// embySaverUpdate 一个要回写的库：Options 是 Emby 原样给的 LibraryOptions，只换了保存器那两项
type embySaverUpdate struct {
	ID      string
	Name    string
	Options map[string]any
}

// embySaverNoSaverTypes 这些 collectionType 的「库」在 Emby 里没有元数据保存器这一说，跳过
var embySaverNoSaverTypes = map[string]bool{
	"boxsets":     true, // 合集
	"playlists":   true, // 播放列表
	"musicvideos": true,
}

// saverSkipByScrape 这个 Emby 库按它的刮削方式该不该动（modes 来自 embyFolderScrapeModes：
// 它覆盖的本站库各是什么刮削方式）。返回非空理由 = 不改。
//
// 交给 Emby 刮（off）的库本来就应该由 Emby 自己写 NFO，换成 VICETK NFO + SaveLocalMetadata=true
// 是静默的行为变更——用户没点过这个，不能替他改；混库时无法两全，宁可不动。
// modes 为空 = 这个 Emby 库的目录换算不到任何本站库（路径映射缺失 / 不是本站管的），
// 那它就不属于这条规则的范围，跟随大流照改
func saverSkipByScrape(modes []string) string {
	if len(modes) == 0 {
		return ""
	}
	off, on := 0, 0
	for _, m := range modes {
		if m == libScrapeOff {
			off++
		} else {
			on++
		}
	}
	switch {
	case off > 0 && on > 0:
		return "覆盖的库刮削方式不一致（含交给 Emby 刮的），为免误伤先不改"
	case off > 0:
		return "交给 Emby 刮削，保留 Emby 自带的 Nfo 写入器"
	}
	return ""
}

// planSaverFix 纯函数：算出哪些库要改、哪些跳过（不发请求，测试直接喂 JSON 解出来的 map）。
//
// saverName 是要写进去的保存器写法，必须是 Emby 的 AvailableOptions 里真有的那一个——调用方先校验
// 插件在不在再把它传进来（大小写 / 空格以 Emby 为准）。传空串说明校验没做或插件不在：
// 这时**一个库都不改**，全部记成跳过，绝不硬写本地常量 —— 写个 Emby 不认识的保存器名字，
// Emby 会存下一个指向不存在插件的条目，结果是没人写 NFO，而界面上看起来"已经设置好了"，
// 比留着空更难查
//
// modesOf 给一个库的刮削方式（embyFolderScrapeModes 的结果），判定见 saverSkipByScrape。
// 用回调而不是先算好一张表：纯函数测试直接喂假的 modes 就行，不用起假 Emby；传 nil 等于
// 「不知道这个库归谁管」，按 modes 为空处理（照改）
func planSaverFix(folders []map[string]any, saverName string, modesOf func(f map[string]any) []string) (updates []embySaverUpdate, skipped []embySaverSkip) {
	updates = []embySaverUpdate{}
	skipped = []embySaverSkip{}
	if strings.TrimSpace(saverName) == "" {
		for _, f := range folders {
			name := strings.TrimSpace(jsonAnyString(f["Name"]))
			if name == "" {
				name = strings.TrimSpace(jsonAnyString(f["ItemId"]))
			}
			skipped = append(skipped, embySaverSkip{Name: name,
				Reason: "Emby 里没找到 " + vicetkNfoSaverName + " 保存器，不敢改（插件没装或没启用）"})
		}
		return updates, skipped
	}
	for _, f := range folders {
		name := strings.TrimSpace(jsonAnyString(f["Name"]))
		id := strings.TrimSpace(jsonAnyString(f["ItemId"]))
		if name == "" {
			name = id
		}
		if name == "" {
			// 连名字都没有的条目：改了也说不清是哪个库，跳过
			skipped = append(skipped, embySaverSkip{Name: id, Reason: "Emby 没给这个库的名字"})
			continue
		}
		if ct := strings.ToLower(strings.TrimSpace(jsonAnyString(f["CollectionType"]))); embySaverNoSaverTypes[ct] {
			skipped = append(skipped, embySaverSkip{Name: name, Reason: "这类库（" + ct + "）没有元数据保存器"})
			continue
		}
		raw, ok := f["LibraryOptions"].(map[string]any)
		if !ok || raw == nil {
			skipped = append(skipped, embySaverSkip{Name: name, Reason: "Emby 没给这个库的媒体库选项"})
			continue
		}
		cur, has := raw["MetadataSavers"]
		if !has {
			skipped = append(skipped, embySaverSkip{Name: name, Reason: "这个库的选项里没有元数据保存器"})
			continue
		}
		if id == "" {
			skipped = append(skipped, embySaverSkip{Name: name, Reason: "Emby 没给这个库的 ItemId，选项没法回写"})
			continue
		}
		// 刮削方式是产品口径，优先于"已经是目标状态"说：用户更该知道的是「这个库我故意没碰」
		if modesOf != nil {
			if why := saverSkipByScrape(modesOf(f)); why != "" {
				skipped = append(skipped, embySaverSkip{Name: name, Reason: why})
				continue
			}
		}
		have := jsonAnyStrings(cur)
		// 已经是目标状态：比较时忽略大小写 / 空格，跟 embySaverName 一个口径
		if len(have) == 1 && strings.EqualFold(strings.TrimSpace(have[0]), strings.TrimSpace(saverName)) {
			skipped = append(skipped, embySaverSkip{Name: name, Reason: "已经是只开 " + vicetkNfoSaverName})
			continue
		}
		// 浅拷贝就够：只替换两项，其余字段（含嵌套的 TypeOptions）原样带回去
		opts := make(map[string]any, len(raw))
		for k, v := range raw {
			opts[k] = v
		}
		opts["MetadataSavers"] = []string{saverName}
		opts["SaveLocalMetadata"] = true
		updates = append(updates, embySaverUpdate{ID: id, Name: name, Options: opts})
	}
	return updates, skipped
}

// jsonAnyString JSON 解出来的任意值当字符串用（数字 / 字符串都认）
func jsonAnyString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

// jsonAnyStrings JSON 解出来的数组当字符串切片用（Emby 的 MetadataSavers 是 ["Nfo"] 这种）
func jsonAnyStrings(v any) []string {
	out := []string{}
	list, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return append(out, ss...)
		}
		return out
	}
	for _, item := range list {
		if s := jsonAnyString(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// embyVirtualFoldersRaw GET /Library/VirtualFolders 的原始 JSON。
// 批量改选项必须拿原样的一份回去再回写，理由见本文件开头
func embyVirtualFoldersRaw(cfg embyRefreshCfg) ([]map[string]any, error) {
	resp, err := embyRequest(http.MethodGet, cfg.ServerURL, cfg.APIKey, "/Library/VirtualFolders", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("连不上 Emby：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("HTTP %d：改媒体库选项要管理员的 API 密钥", resp.StatusCode)
		}
		return nil, fmt.Errorf("读取 Emby 媒体库失败：HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("Emby 媒体库响应无法解析：%v", err)
	}
	return out, nil
}

// EmbyLibFixMetadataSavers POST /emby/libraries/fix-metadata-savers。
// 把 Emby 里现有媒体库的元数据保存器统一改成只开 VICETK NFO（新建库的默认值，见 buildEmbyLibOptionsEx）
func (h *Handler) EmbyLibFixMetadataSavers(c *gin.Context) {
	cfg, ok := loadEmbyRefreshCfg()
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "还没配置 Emby（设置 → Emby）"})
		return
	}
	// 跟建库同一把锁：两边同时回写同一个库的 LibraryOptions 会互相盖掉
	if !embyLibCreateMu.TryLock() {
		c.JSON(http.StatusConflict, gin.H{"error": "上一次建库 / 批量修正还没做完"})
		return
	}
	defer embyLibCreateMu.Unlock()

	folders, err := embyVirtualFoldersRaw(cfg)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	cl := embyLibClient{cfg}
	// 先确认插件真的在，并记下 Emby 给这个保存器的写法。
	// 为什么必须先查：插件没装 / 没启用时把 "VICETK NFO" 写进 MetadataSavers，Emby 会存下一条
	// 指向不存在插件的记录 —— 谁都不写 NFO，而界面上看起来"已经设置好了"，比留着空更难查
	avail, err := cl.availOptions(embyLibMixed)
	if err != nil {
		log.Printf("[Emby建库] ✗ 批量改元数据保存器：读不到 Emby 的可选保存器（%v），一个库都没改", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "读不到 Emby 的元数据保存器清单（" + err.Error() + "），一个库都没改"})
		return
	}
	saverName := embySaverName(avail.MetadataSavers, vicetkNfoSaverName)
	if saverName == "" {
		log.Printf("[Emby建库] ✗ 批量改元数据保存器：Emby 里没有 %s 保存器，一个库都没改", vicetkNfoSaverName)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Emby 里没找到 " + vicetkNfoSaverName + " 保存器：" +
			"Emby.Plugin.Link 插件没装或没启用。装好后重启 Emby 再点这个按钮"})
		return
	}
	// 每个 Emby 库按它覆盖的本站库各是什么刮削方式决定动不动（判据见 saverSkipByScrape）：
	// 交给 Emby 刮的库保留 Emby 自带的 Nfo 写入器，不替用户改成 VICETK NFO
	policy := loadLibScrapePolicy()
	root := strings.TrimRight(filepath.ToSlash(mediaRoot()), "/")
	modesOf := func(f map[string]any) []string {
		return embyFolderScrapeModes(cfg.PathMapping, jsonAnyStrings(f["Locations"]), root, policy)
	}
	updates, skipped := planSaverFix(folders, saverName, modesOf)
	log.Printf("[Emby建库] ▶ 批量改元数据保存器：%d 个库要改、%d 个跳过（写入名 %q）", len(updates), len(skipped), saverName)

	failed := []embySaverFail{}
	done := 0
	for _, u := range updates {
		body := map[string]any{"Id": u.ID, "LibraryOptions": u.Options}
		if err := cl.do(http.MethodPost, "/Library/VirtualFolders/LibraryOptions", url.Values{"id": {u.ID}}, body); err != nil {
			failed = append(failed, embySaverFail{Name: u.Name, Error: err.Error()})
			log.Printf("[Emby建库] ✗ %s：改元数据保存器失败：%v", u.Name, err)
			continue
		}
		done++
		log.Printf("[Emby建库] ✓ %s：元数据保存器已改成只开 %s", u.Name, saverName)
	}

	msg := fmt.Sprintf("%d 个库已改成只开 %s", done, vicetkNfoSaverName)
	if done == 0 && len(failed) == 0 {
		msg = fmt.Sprintf("没有要改的库：都已只开 %s（或不属于能改的类型）", vicetkNfoSaverName)
	}
	if len(failed) > 0 {
		msg += fmt.Sprintf("，%d 个没改成", len(failed))
	}
	if len(skipped) > 0 {
		msg += fmt.Sprintf("，%d 个跳过", len(skipped))
	}
	log.Printf("[Emby建库] ■ 批量改元数据保存器结束：改了 %d 个、失败 %d 个、跳过 %d 个", done, len(failed), len(skipped))
	c.JSON(http.StatusOK, gin.H{"ok": done, "failed": failed, "skipped": skipped, "message": msg})
}
