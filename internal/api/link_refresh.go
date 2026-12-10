package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ==================== Link 2.0：刷新通知出口（Go 侧，T03） ====================
//
// POST <embyBase>/api/link/refresh-notify —— 把「通知 Emby 更新」这件事交给
// Link 插件在 Emby 进程内执行（刷新 + 媒体信息回填 / 只删条目不碰磁盘），
// 替代 VICETK 直连 Emby API 的刷新/删除编排。直连逻辑整体保留为降级兜底（embyrefresh.go）。
//
// 双头直调铁律（设计 §10.6.1）：必须同时带
//   X-Emby-Token: <emby api_key>      过 Emby 4.10 全局鉴权（只带 X-Link-Token 会 401）
//   X-Link-Token: <插件 EventToken>    过插件自身 CheckToken()
// 与 vicetkprobe.go 经 link-service 转发的 mediaInfo 不同：那里只带 X-Link-Token，
// 由 link-service 注入 Emby 令牌；这里是直调插件端点，两头都要自己带。

// linkRefreshNotifyTimeout 刷新通知是主链路，比抑制（5s）略宽
const linkRefreshNotifyTimeout = 8 * time.Second

// errLinkTokenInvalid 插件 401/403：令牌可能被轮换，调用方强制重读 state.json 后重试一次
var errLinkTokenInvalid = errors.New("link token invalid (401/403)")

// linkRefreshItem 单条刷新通知。Go 侧发 camelCase，插件 DTO PascalCase
// （ServiceStack 反序列化大小写不敏感，与 itemIdHex→ItemIdHex 同款）。
type linkRefreshItem struct {
	Path         string `json:"path"`
	ItemID       string `json:"itemId,omitempty"`
	Action       string `json:"action"`       // added / updated / deleted
	RestoreMedia bool   `json:"restoreMedia"` // 刷新后是否回填 MediaStreams（默认开）
	ReScrape     bool   `json:"reScrape"`     // false=Default 重扫读 NFO；true=FullRefresh 重刮
}

// linkRefreshNotifyResp 插件响应（PascalCase，与 link_mediainfo.go 读 PascalCase 同款）。
type linkRefreshNotifyResp struct {
	Accepted int `json:"Accepted"`
	Rejected int `json:"Rejected"`
}

// linkRefreshNotify 出站薄封装。成功（至少受理一条）返回 nil；
// HTTP 错 / 超时 / 非 2xx / 插件全量拒绝 都返回 error，由调用方记日志 + 回退直连。
func linkRefreshNotify(embyBase, apiKey, linkToken string, items []linkRefreshItem) error {
	if strings.TrimSpace(embyBase) == "" || strings.TrimSpace(linkToken) == "" || len(items) == 0 {
		return fmt.Errorf("缺少 Emby 地址 / Link 令牌 / 通知条目")
	}

	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(embyBase, "/")+"/api/link/refresh-notify", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	embyAuthHeader(req, apiKey) // X-Emby-Token（+ MediaBrowser Token）
	req.Header.Set("X-Link-Token", linkToken)

	client := &http.Client{Timeout: linkRefreshNotifyTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errLinkTokenInvalid
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var out linkRefreshNotifyResp
	if err := json.Unmarshal(raw, &out); err != nil {
		// 响应体解析失败也按失败处理，回退直连兜底
		return fmt.Errorf("解析响应失败: %v", err)
	}
	if out.Accepted == 0 {
		return fmt.Errorf("插件未受理任何条目（accepted=0 rejected=%d）", out.Rejected)
	}
	return nil
}
