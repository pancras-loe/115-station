package api

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
)

// ==================== Link 插件 EventToken 自动发现 ====================
//
// 权威来源：link-service 的 /opt/link-service/state.json 的 event_token 字段
// （link-service 安装时 gen_token() 生成，同时写入插件配置与 state.json；插件重装会轮换）。
// VICETK 经 compose 只读挂载读取，零网络、零新端点、零鉴权、零前端配置；
// token 轮换靠重读文件自然感知。
//
// 与 vicetkprobe.go 的 vicetkLinkToken()（setting vicetk.link_token，抄 push_token）**不是一回事**：
// 那是对 link-service 转发的令牌；这里是直调插件 /api/link/* 用的插件 EventToken。
//
// 设计 §6.3 已拍板：event_token 自动发现，不在 EmbyTab.vue 加任何输入框。

// linkServiceStateTTL event_token 内存缓存 TTL
const linkServiceStateTTL = 60 * time.Second

// linkServiceStatePath 默认读 link-service 的 state.json，可用环境变量覆盖（测试/多实例用）
func linkServiceStatePath() string {
	if p := strings.TrimSpace(os.Getenv("LINK_SERVICE_STATE_FILE")); p != "" {
		return p
	}
	return "/opt/link-service/state.json"
}

var linkServiceTokenCache struct {
	mu    sync.Mutex
	at    time.Time
	token string
}

// linkServiceEventToken 读 state.json 的 event_token（60s TTL 缓存）。
// 文件缺失 / 解析失败 / event_token 空 → 返回空串 → 调用方走直连 fallback。
func linkServiceEventToken() string {
	linkServiceTokenCache.mu.Lock()
	defer linkServiceTokenCache.mu.Unlock()
	if time.Since(linkServiceTokenCache.at) < linkServiceStateTTL {
		return linkServiceTokenCache.token
	}
	linkServiceTokenCache.token = linkServiceReadEventToken()
	linkServiceTokenCache.at = time.Now()
	return linkServiceTokenCache.token
}

// linkServiceEventTokenForce 强制重读并刷新缓存（调插件 401/403 失效兜底用）。
func linkServiceEventTokenForce() string {
	linkServiceTokenCache.mu.Lock()
	defer linkServiceTokenCache.mu.Unlock()
	token := linkServiceReadEventToken()
	linkServiceTokenCache.token = token
	linkServiceTokenCache.at = time.Now()
	return token
}

// linkServiceReadEventToken 无缓存地读一次 state.json 的 event_token。
func linkServiceReadEventToken() string {
	b, err := os.ReadFile(linkServiceStatePath())
	if err != nil {
		return ""
	}
	var st struct {
		EventToken string `json:"event_token"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return ""
	}
	return strings.TrimSpace(st.EventToken)
}
