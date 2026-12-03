# VICETK 合并评估文档（custom 分支 → master）

> 本文档面向 115-station 上游维护者，说明 custom 分支相对 master 的全部改动，
> 供合并前评估。分两部分：**本轮同步/删除链路重做**（详见 §1-§4，含设计取舍与测试证据）
> 与 **既有定制功能一览**（§5，101 个提交的功能地图）。

---

## 0-0. 项目背景与技术方案确认

VICETK 是 115-station 的生产定制分支，2026-11-25 正式确认技术方案：

| 决策项 | 内容 |
|---|---|
| 平台底座 | **115-station**（115 网盘生态：STRM 生成、增量同步、302 直链） |
| 能力集成一 | **emby-toolkit（ETK）的网盘与整理流程**——115 网盘接入 + 媒体文件整理链路 |
| 能力集成二 | **emby-toolkit 的角色中文化**——演员/角色名称中文化（豆瓣/IMDb 补源 + AI 翻译） |
| 测试环境 | **192.168.50.18**（内网测试机，Docker Compose 部署，同机跑 Emby Server） |

设计取向：不 fork ETK 的 Python 全家桶，而是**把 ETK 里验证过的行为对齐进 115-station 的
Go 单二进制**——ETK 的生活事件监控已停用（改全量差集），VICETK 反其道行之：
保留上游增量轮询架构，补上「移动/改名按 fid 认旧位置」「删除按名反向确认」两条链路，
使实时性与正确性同时成立（ETK 只能二选一）。角色中文化同样按 ETK 的翻译闭环
（豆瓣补源 → AI 翻译 → 回写 NFO `<role>` → 刷 Emby）在 Go 里重实现。

### 测试环境现状（192.168.50.18）

- Docker Compose：源码与构建目录 `/opt/115-station`，compose 文件 `docker-compose.vicetk.yml`
  ，容器 `vicetk`，端口 6060（管理后台）/ 6086（302 直链）
- 挂载卷：`./config` `./data` `./media` `./logs`（重建容器不丢数据）
- 同机容器：`emby`（Emby Server，VICETK 通过 API 对接做刮削/入库/刷新）、
  `115cookie`（Cookie 保活）、`dpanel`
- 发布流程：备份 → 上传源码 → `docker compose build`（容器内 npm ci + go build，
  约 18 分钟）→ `up -d`
- 环境变量提供 `AUTH_USER/AUTH_PASSWORD`、`TZ`、TMDB/AI 出网代理（`HTTP(S)_PROXY`）

方案确认时提出的三个关键点均已落地：部署方式采用 **Docker Compose**；
Emby Server **已在同机容器运行**并完成 API 对接（版本 4.8+）；
115 登录态由独立的 **115cookie 容器定时保活**。

---

## 0. 快速摘要

| 项 | 内容 |
|---|---|
| 分支 | `custom`（基于 `master`，领先 105 个提交） |
| 规模 | 约 10,000 行（本轮删除/移动链路约 2,200 行含测试） |
| 测试 | `go test ./internal/api/` 全绿（唯一失败 `TestVicetkCoverRender` 为 2026-11-26 既有像素测试，与本轮无关，master 基线上同样失败） |
| 破坏性 | 配置缺省行为有变化（§1.4），其余向后兼容 |
| 新依赖 | 无新增第三方依赖（`encoding/xml`、`regexp`、`os`、`path/filepath` 全是标准库） |
| 数据库 | 新表 `deep_delete_tombstones`（AutoMigrate 自动建，无需手工迁移） |

本轮核心改动一句话：**把「删除」和「移动/改名」两条链路从「能删 STRM」补成「本地镜像与网盘收敛」**——Emby 删、网盘删、网盘移动改名，三条路径都能把本地 STRM 树、海报墙、台账一次收干净，且各有防误删护栏。

---

## 1. Emby 删除联动拆双档（deepdel.pan_source）

### 1.1 问题

上游原逻辑：Emby webhook 触发深度删除 = 连 115 网盘源文件一起删。实际使用中，
在 Emby 里点删除九成是「不想在媒体库里看到」，不等于要销毁网盘原始视频。
另外守卫「非剧/季布局」把 `剧/S01/文件` 平铺布局（用户手动建的目录）拦下了。

### 1.2 方案

```
deepdel 配置新增 pan_source *bool（默认 nil = false）

Emby webhook 删除:
  pan_source=false → runLocalMirrorDelete（deepdel_tomb.go）
                     只删本地 STRM 树 + NFO/剧照 + 台账行
                     每个删掉的路径写一条 DeepDeleteTombstone 墓碑
  pan_source=true  → 原有全链路（删网盘 → 清本地 → 清空目录）

整理记录上的「深度删除」按钮: 不受开关影响，始终连网盘删
  （点这个按钮是明确的销毁意图；deepDelLocalOnly(reason) 只豁免 reasonEmbyWebhook）
```

### 1.3 墓碑机制（deepdel_tomb.go，376 行）

只清本地时网盘文件还在，下一次全量同步会把 STRM 原样生成回来——删除等于白做。
墓碑表 `DeepDeleteTombstone{RelPath, Kind}` 挡住重建：

- `applySyncResults` 增加第 11 参 `tombs tombstoneSet`（`buildTombstoneSet` 一次读全表）；
  目录走前缀匹配、文件走全等，命中的视频不写 STRM、附属不下载、日志提示去「深度删除」页恢复
- `RestoreDeepDelete`（`POST /sync/deep-delete/records/:id/restore`）按记录的 rel_paths 清墓碑，
  下次全量同步 STRM 自然回来；列表接口多返回 `restorable` / `tomb_cnt`（有墓碑才显示恢复按钮）
- 手动「同步 STRM」单个目录**不认墓碑**并顺手清掉该目录下的墓碑（`clearTombstonesUnder`）——
  手动重做是最终意图；整理（orgstrm）同样传空集，因为整理时已顺手清了该片墓碑

### 1.4 守卫放宽（deepdel_scope.go）

只清本地的场景下删错代价低（有墓碑可恢复），守卫按「证据」分档：

```go
checkDeepDelScopeMode → local / pan 两档
local 档: deepDelTitleEvidence 判「这目录是不是一部剧」
  - 宽松版 tmdb 标签（认 {tmdb=} 花括号）
  - 直系 tvshow.nfo
  - 直系子目录是季目录（deepDelSeasonDir 现在也认「第一季」）或文件名带 SxxExx
```

连网盘删的档维持原严格守卫不动。

### 1.5 已知行为变化（合并者需知）

`deepdel` 配置里没有 `pan_source` 字段的老部署，升级后 Emby 删除从「连网盘删」
变成「只清本地」。这是**有意的默认**（原行为对数据破坏性大），但升级说明里要写明。

---

## 2. 增量删除按名定位（incrdeldir.go，217 行）

### 2.1 问题

网盘上删掉整个剧目录时，115 事件的 parent_id 指向已不存在的目录，读不出它原来在哪。
增量同步此前只能打一行「认不出它在哪，本地没有处理」，本地 STRM 全部残留。

### 2.2 方案：第四条定位路

`evDelete` 目录事件的定位顺序：

```
1. 事件父目录解析（原路）
2. 路径缓存 dirGone（原路）
3. 回收站（原路）
4. followByTitleName（新，incrdeldir.go）:
   a. locateDeletedTitleDir — 在各媒体库的分类目录下精确匹配同名目录
      （布局 titleOf 认三种命名 + parseTitleDir 证据回退）
   b. confirmPanTitleGone — 回 115 反向确认：dirChildCid 列父目录，
      里面确实没有这个名字才动手
   c. 删本地整树 + 台账行
```

**关键约束**（2026-10-17 误删三部片的教训）：`dirChildCid` 从两返回改成三返回
`(cid, found, err)`——`found=false` **只能**表示「父目录列成功且里面没有这个名字」；
列不出来（无句柄、115 读失败、风控）必须走 `err`，调用方整棵跳过。
把「查不到」当「已删」正是那次误删的判据。接口抽到 `incrdeps.go`，测试桩用
`childDirs=nil` 表示「答不了」锁死这条语义。

---

## 3. 移动 / 改名 = 删除旧位置 > 新增新位置（incrmove.go，161 行）

### 3.1 问题

115 的移动/改名不改 file_id，但生活事件只带**新位置**（fid + 新父 cid）。
上游只有手动「同步 STRM」单目录有旧位置清理，**增量同步没有**：目录改名/跨分类搬片时
路径缓存一旦对不上（过期、重启、升级前已在库里的老目录），新位置重建了 STRM，
旧位置的 STRM 与空目录留在原地——海报墙显示一部已经搬走的剧，
失效 STRM 检测也发现不了（台账还在、本地文件也在）。

### 3.2 方案：按 fid 认旧位置

`cleanStaleAfterMove` 是增量与 dirsync 共用的唯一实现：

```go
// 落盘前后各取一次台账快照
relsBefore := h.ledgerRelsOf(batchFids)
st := d.applyResults(...)
relsAfter  := h.ledgerRelsOf(batchFids)
h.cleanStaleAfterMove(localRoot, libLocal, relsBefore, relsAfter)
```

判据只看 fid：**115 移动、改名、跨目录搬动都不改 file_id**，所以「fid 相同而
rel_path 不同」只可能是这份内容换了地方——不依赖路径缓存、不靠名字猜、
精确到单个文件，且是零 115 请求的纯内存比对。

**三道保险，任何一道不过就不删**：

| 保险 | 判据 | 场景 |
|---|---|---|
| `ledgerRelTaken(old)` | 旧路径还被台账里别的行占着 | 两个文件互换路径、同基名换写法 |
| 前缀不在 `libLocal` 下 | 旧路径属于另一个库 | 跨库搬动，归那个库的遍历管 |
| `os.Remove` 失败 | 权限/已被手动删 | 记日志继续，不影响别的文件 |

**旧壳收拢**：收旧的目录时以 `commonDirPrefix(oldDir, newParentDir)`（整段比较的
分叉点）为停止点。不用 `renameRootOf`——它靠「共同的结尾几级」找改名那一级，
而移动常改结构（`剧/X/Season 1` → `剧/Y` 一级都剥不掉，实测踩过）。
`purgeStaleTitleDir` 自带守卫（无 STRM、无台账行才删，分类目录绝不碰）。

**移出媒体库的半边**：搬到冗余/已存在/普通目录时没有「新增」，只剩删除。
事件分支里按路径缓存 `movedFrom` 反推旧 rel → `removeSyncedDir` 整树收掉；
认不出旧位置只打一行日志，交给全量失效检测兜底，不猜。

**echo 排除**：返回值 `echo` 是「落盘后仍挂台账的新路径」——这些 fid 库里本来就有，
重建的 STRM 不是新片，不交给自动刮削。必须带 `old != now` 条件（否则本地 STRM 被删后
重新同步的「原样重建」也被当移动，刮削被跳过——实测踩过）；整目录搬移
（`relocateLocalDir`）台账已换新路径、echo 认不出来，由 `underAnyDir(rel, movedDirs)` 补排除。

### 3.3 测试证据（incrmove_test.go 224 行 + dirsync_test.go 增补）

| 用例 | 锁住的语义 |
|---|---|
| `TestIncrMoveDirOutOfLibraryDeletesLocal` | 移出库：本地目录消失、台账清空、不推网盘删除 |
| `TestIncrRenameDirRebuildsAndCleansOld` | 改名且缓存无旧位置：新位置有 STRM、旧目录整棵没了 |
| `TestIncrMoveDirInsideLibraryRelocates` | 库内跨分类搬：本地跟着搬、旧分类不留壳 |
| `TestCleanStaleAfterMoveOnlyTouchesMovedFids` | 只删换了位置的 fid；同前缀邻居不动；echo 严格 old!=now |
| `TestCleanStaleAfterMoveKeepsSharedPath` | 旧路径被别的 fid 占着时不删 |
| `TestApplyDirSyncRebuildsDeletedStrmAsNew` | 本地 STRM 丢了重新同步：重建的要交给自动刮削 |

---

## 4. 海报墙修正（ledger.go）与同步明细日志

### 4.1 片名季尾巴

目录名 `伟大的长征(2026).S01`（用户手动按「剧名(年份).Sxx」建的单季目录）此前
解析成片名「伟大的长征.S01」。`parseTitleDir` 补摘尾部季标记
（`S01` / `S01E05` / `Season 2` / `第3季`），两道护栏：只在尾部摘
（`S.W.A.T.S03` → `S.W.A.T` 同样正确）；前一个字符必须是 `- . _` 或空格分隔符。

### 4.2 NFO 回读编号

海报墙卡片的 `tmdb_id`（以及挂在它上面的「无编号」徽章、「存疑」分类、刮削的
按名识别路径）此前**只**来自 `parseTitleDir(目录名)`——目录名没写 `{tmdb=}` 的片目，
刮得再对也永远「无编号」。现在 `scanLedgerTitles` 聚合后追加
`nfoFillMissingTmdbIDs`：读片目目录里已刮削的 `tvshow.nfo` / `movie.nfo`
（`<uniqueid type="tmdb">` 或旧式 `<tmdbid>`，复用 scrape.go 的 `nfoUniqueID`）回填编号。
读不出维持 0 不猜。附带效果：手动建的目录刮削一次后自动「转正」，
后续刮削/改名/深度删除守卫都用得上准确编号。

### 4.3 同步明细日志

`applySyncResults` 生成 STRM 的成功路径此前完全静默（只有末尾汇总数）。
现在：新写 STRM 逐条打 `[同步] + STRM: <相对路径>`（单批上限 300 条，超出补一行说明）；
建目录真新建时打 `[同步] + 建目录: <网盘路径>`；`enqueueSyncScrape` 每个
「不刮」分支补原因行（触发时机/库策略/NFO 图片开关/TMDB 配置/分类归属），
改造前全是静默 `return false`。

---

## 5. 既有定制功能一览（custom 分支前 97 个提交）

以下功能在 2026-11-24 至 12-02 间陆续合入 custom，多数标注 `VICETK:` 前缀。
上游可按需挑选，互相之间基本独立：

### 5.1 同步与整理链路

| 功能 | 提交 | 说明 |
|---|---|---|
| 统一待整理 + 跨库分流 | `baf8414` | 转存/待整理/离线下载统一进一个目录，识别后按库分流（原上游每库独立待整理） |
| 分类记忆 | `3ec9758` | TMDB 类型 → 分类目录的映射记忆，同系列不再重复识别 |
| 网盘目录一键建库 | `d670e6a` `6874afa` | 网盘目录自动建本地库 + 目录树智能分层扫描 |
| 本地影视库（Kind=local） | `6874afa` | 本地已有的文件目录也能挂成库参与统一视图 |
| 同步媒体库一条龙 | `fd3ba77` | 参照 ETK 编排：增量→刮削→演职→媒体信息→刷 Emby 单任务串行 |
| Strm 管理模块开关 | `fc49b1e` | 页面级功能开关，不用到的模块整页隐藏 |

### 5.2 Emby 协同

| 功能 | 提交 | 说明 |
|---|---|---|
| 同步媒体数据（Emby 文本元数据落库） | `9bb5dc6` | 海报墙/统计/补全读本地库，不再逐次打 Emby API |
| 演职人员刮削源：豆瓣 + IMDb | `f5567a0` `1c56989` | TMDB 无中文的演员/角色从豆瓣 frodo 接口补（imdb 接口已 404，走片名搜索） |
| 角色名 AI 中文化 | `3ec9758` → 多提交 | TMDB 原文角色名经 AI 翻译回写 NFO `<role>`；带测试接口、缓存退避、日志 |
| 演职排序与「饰」前缀 | `9e34155` | 导演不再压前排；角色名默认加「饰」（可关） |
| NFO `<lockdata>true</lockdata>` | `17d5881` | 防止 Emby 刷新时覆盖本站写的演职员顺序 |

### 5.3 海报墙与视觉

| 功能 | 提交 | 说明 |
|---|---|---|
| 幻彩叠影封面（ETK 同款） | `ce6885b` `ea97343` 等 | 复用 ETK 原版 Python/PIL 渲染器（Docker 镜像带 python3-pil），预乘混合与旋转方向按 PIL 校准 |
| 数字角标 | `9c2cfb6` `552a90e` | 库封面数字角标 + ETK WDCH 字体，支持用户上传字体 |
| 媒体库海报提速 | `e962831` | Python 按目标分辨率渲染 + 缩略图缓存 |
| 库映射行 [☁]→[💾] | `cb28d47` | 网盘路径与本地路径并排展示 |

### 5.4 任务与 UI

- 任务中心分区：手动任务 / 维护任务（`fc49b1e`）；维护任务链支持 cron 定时、
  最大运行时长、任务序列与短路（`9fd4599` `b42f9fe`）
- 播放日志一行制：动作-pickcode-文件名-客户端-UA-IP，直链带 `.mkv` 也能查台账名
  （`c863544` `e3f8e89`）
- 通知渠道未配置时静默丢弃，不再无限重试刷日志（`a617a83`）

---

## 6. 合并建议

**建议整分支 review，按 §1-§4（本轮删除/移动链路）与 §5 分批合入。**

- §1-§4 是一条完整的问题线（用户现场：Emby 删剧 → 海报墙残留 → 移动改名残留 →
  逐层补齐），适合作为一个系列合入；它们只动 `internal/api` 的增量/删除路径，
  与 §5 各功能无交叉依赖
- §5 各功能相互独立，可逐个评估；上游如果不想要 UI 定制（橙色按钮等纯样式提交），
  跳过对应提交不影响功能
- 数据库唯一新表 `deep_delete_tombstones` 走 AutoMigrate；无字段删除、无重命名，
  回滚只需切回 master 重建
- 唯一需要升级说明的是 §1.4 的默认行为变化（pan_source 缺省 = 只清本地）

## 7. 验证清单

```bash
# 单元测试（243s，全部通过；TestVicetkCoverRender 为 11-26 既有失败，与分支无关）
go test ./internal/api/ -count=1 -timeout 900s

# 编译与前端
go build ./...
cd webui && npm run build   # vue-tsc 类型检查 + vite 打包均通过

# 生产部署验证（Docker Compose，192.168.50.18 已运行本轮版本）
# - Emby 删条目 → 只清本地 + 墓碑 + 恢复按钮可用
# - 网盘删目录 → 按名定位反向确认后整树清理
# - 网盘改名/移动 → 新位置重建 + 旧位置收拢 + 不重刮
# - 海报墙 → 片名不带 .S01、无编号徽章按 NFO 回读消失
```

---

*生成于 2026-12-03，对应 custom 分支 `20696e9`。*
