# CHANGELOG — 变更记录

> 每次修改、修复 bug、增减功能都追加一条（最新在上）。
> 格式：`## [日期] 类型: 标题` + 改了什么 / 为什么改 / 怎么验证 / 影响范围。

---

## [2026-12-07] fix: 新建影片库默认启用 VICETK 模板

**改了什么**
- 未配置 `emby_lib_defaults` 时默认启用新建库自动套模板，检查间隔默认 5 分钟。
- 保留用户显式 `enabled=false` 的关闭选择，并对过小的间隔恢复为默认值。
- 更新 tick 测试，区分未配置默认开启与显式关闭。

**为什么改**
- Emby Web UI 新建媒体库不经过 VICETK 建库接口，必须由后台 tick 发现新库并回写模板；此前默认状态为关闭，导致该流程完全不执行。

**怎么验证**
- `go test ./...` 全仓通过。

**影响范围**：仅影响 `emby_lib_defaults` 未配置或间隔非法的实例；已有显式关闭配置不变。

## [2026-12-07] feat: 插件承接通知 Emby 更新（refresh-notify 通道）

**改了什么**
- 新增 `internal/api/link_refresh.go`：出站薄封装 `POST <emby>/api/link/refresh-notify`（双头 `X-Emby-Token` + `X-Link-Token`，8s 超时，Accepted==0 视为失败）
- 新增 `internal/api/link_token.go`：`linkServiceEventToken()` 自动发现插件 EventToken（读 `/opt/link-service/state.json` 的 `event_token`，`LINK_SERVICE_STATE_FILE` 可覆盖，60s TTL + 401/403 强制重读）
- 修改 `internal/api/embyrefresh.go`：`notifyEmbyPathsAs` 拆「公共前缀 → tryNotifyEmbyPlugin → notifyEmbyDirect」
- 单测：`link_refresh_test.go` + `embyrefresh_test.go` 补插件优先/兜底/降级用例
- `docker-compose.vicetk.example.yml`：volumes 加 `- /opt/link-service/state.json:/opt/link-service/state.json:ro`

**为什么改**
- 把「通知 Emby 更新」从 VICETK 直连 Emby API 演进为交给 Link 插件在 Emby 进程内执行（刷新 + 媒体信息回填 / 只删条目），删除场景根除「Emby 连目录一起删」的坑；直连逻辑完整保留为 fallback，可随时回退

**怎么验证**
- `go test ./internal/api/ -run 'TestLink|TestNotifyEmby'` 全过
- 真机联调：token 自动发现、新增叶子/库级回填、删除只删条目、event_token 缺失回退直连 四项均通过

**影响范围**：需配合插件 `Emby.Plugin.Link` 部署；单库/未部署插件用户零感知（event_token 读不到即走直连）
