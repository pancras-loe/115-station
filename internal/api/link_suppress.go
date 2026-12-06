package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// link_suppress.go —— 「抑制窗口」出站薄封装。
//
// 状态**只放在 Link 插件里**（MediaInfoRefreshGuard 的自触发刷新抑制表），本站不存。
// 所以这里不做中转路由，也不在本站加 /api/link/suppress —— 那会和插件同名路径语义打架，
// 还要在本站再维护一份 TTL 表。本站调用方（T05 的手动编辑检测闭环）直接用下面两个函数。
//
// 契约（插件侧 Controllers/LinkSuppressController.cs）：
//   POST /api/link/suppress        {"itemId":123,"seconds":5}      或 {"itemIdHex":"<32位hex>","seconds":5}
//   POST /api/link/suppress-batch  {"itemIds":[1,2],"seconds":30}  或 {"itemIdsHex":["<hex>",…],"seconds":30}
//   → {"Ok":true,"Count":N}
//
// 鉴权：插件配置了 EventToken 时，请求必须带 X-Link-Token。

const (
	linkSuppressPath      = "/api/link/suppress"
	linkSuppressBatchPath = "/api/link/suppress-batch"
)

// linkSuppressResponse 插件返回体（插件用 PascalCase 字段）。
type linkSuppressResponse struct {
	Ok     bool   `json:"Ok"`
	Count  int    `json:"Count"`
	Detail string `json:"Detail"`
}

// linkSuppressItem 单条抑制。embyBase 是 Emby（也就是 Link 插件所在服务）的基地址，
// itemID 用 Emby 对外 id（GUID N 格式 32 位十六进制）。
func linkSuppressItem(embyBase, linkToken, itemID string, seconds int) error {
	if itemID == "" {
		return fmt.Errorf("itemId 为空")
	}
	body, err := json.Marshal(map[string]interface{}{
		"itemIdHex": itemID,
		"seconds":   seconds,
	})
	if err != nil {
		return err
	}
	return linkSuppressPost(embyBase, linkToken, linkSuppressPath, body)
}

// linkSuppressItems 批量抑制。items 用 Emby 对外 id（GUID N 格式）。
//
// 用途（T05 接）：VICETK 自己写 Emby 之前（演员中文化、封面推送）先声明窗口，
// 插件在窗口内不把这次变化当成「用户手动编辑」，自动刮削不会因此永久停摆。
func linkSuppressItems(embyBase, linkToken string, itemIDs []string, seconds int) error {
	if len(itemIDs) == 0 {
		return nil
	}
	body, err := json.Marshal(map[string]interface{}{
		"itemIdsHex": itemIDs,
		"seconds":    seconds,
	})
	if err != nil {
		return err
	}
	return linkSuppressPost(embyBase, linkToken, linkSuppressBatchPath, body)
}

// linkSuppressPost 统一发送：5s 超时，UA 标出本站身份，失败返回 error 由调用方决定是否记日志。
func linkSuppressPost(embyBase, linkToken, path string, body []byte) error {
	if embyBase == "" {
		return fmt.Errorf("Emby 地址为空")
	}
	u := trimTrailingSlash(embyBase) + path
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", uaVicetkLink())
	if linkToken != "" {
		req.Header.Set("X-Link-Token", linkToken)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("抑制接口 HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var out linkSuppressResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		// 插件返回非 JSON 也不算致命：HTTP 2xx 已说明写入成功
		return nil
	}
	if !out.Ok {
		return fmt.Errorf("抑制接口返回 ok=false: %s", out.Detail)
	}
	return nil
}

// trimTrailingSlash 去掉基地址尾部斜杠，避免拼出 //api/...
func trimTrailingSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
