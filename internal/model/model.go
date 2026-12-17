package model

import (
	"log"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Admin struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	Username  string    `json:"username" gorm:"uniqueIndex;size:50;not null"`
	Password  string    `json:"-" gorm:"size:255;not null"`
	CreatedAt time.Time `json:"created_at"`
}

type Storage struct {
	ID         uint    `json:"id" gorm:"primaryKey"`
	Name       string  `json:"name" gorm:"size:100;not null"`
	Type       string  `json:"type" gorm:"size:50;not null"` // 115, openlist, webdav
	Cookie     string  `json:"-" gorm:"type:text"`
	CookiePath string  `json:"cookie_path" gorm:"size:255"` // Cookie 文件路径
	Device     string  `json:"device" gorm:"size:50"`       // 设备类型：ios/android
	Interval   float64 `json:"interval" gorm:"default:3"`   // API 请求间隔（秒）
	Status     string  `json:"status" gorm:"size:20;default:'offline'"`
	FileCount  int64   `json:"file_count" gorm:"default:0"`
	// 115 开放平台（OpenAPI）
	OpenapiEnabled bool   `json:"openapi_enabled" gorm:"default:false"`
	AppID          string `json:"app_id" gorm:"size:100"`
	AppKey         string `json:"app_key" gorm:"size:100"`
	AppSecret      string `json:"-" gorm:"size:100"`
	// Main 主账号（2026-10-20，MULTI-ACCOUNT-PLAN.md §4）：整理、转存、订阅、机器人都只用它。
	// 其余 type=115 的行是附加账号，Name 是用户起的名字、UserName 是 115 用户名
	Main      bool      `json:"main" gorm:"default:false"`
	UserName  string    `json:"user_name" gorm:"size:100"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type StrmFile struct {
	ID         uint      `json:"id" gorm:"primaryKey"`
	StorageID  uint      `json:"storage_id" gorm:"index"`
	RemotePath string    `json:"remote_path" gorm:"size:500;not null"`
	LocalPath  string    `json:"local_path" gorm:"size:500;not null"`
	StreamURL  string    `json:"stream_url" gorm:"size:500"`
	Status     string    `json:"status" gorm:"size:20;default:'active'"` // active, invalid
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type SyncTask struct {
	ID           uint       `json:"id" gorm:"primaryKey"`
	StorageID    uint       `json:"storage_id" gorm:"index"`
	Name         string     `json:"name" gorm:"size:100;not null"`
	RemotePath   string     `json:"remote_path" gorm:"size:500"`
	LocalPath    string     `json:"local_path" gorm:"size:500"`
	ArchivePath  string     `json:"archive_path" gorm:"size:500"`                   // 归档回写目录
	SyncMode     string     `json:"sync_mode" gorm:"size:20;default:'incremental'"` // full, incremental
	Cron         string     `json:"cron" gorm:"size:50"`
	IsFullSync   bool       `json:"is_full_sync"`
	SyncDelete   bool       `json:"sync_delete" gorm:"default:true"`
	RenameDetect bool       `json:"rename_detect" gorm:"default:true"`
	MetaStrategy string     `json:"meta_strategy" gorm:"size:20;default:'keep'"` // keep, delete, upload
	VideoExt     string     `json:"video_ext" gorm:"size:200;default:'.mp4,.mkv,.ts'"`
	MinVideoSize int64      `json:"min_video_size" gorm:"default:0"`
	ExcludeNames string     `json:"exclude_names" gorm:"size:200"`
	Concurrency  int        `json:"concurrency" gorm:"default:10"`
	Status       string     `json:"status" gorm:"size:20;default:'stopped'"` // running, stopped, completed
	LastSyncAt   *time.Time `json:"last_sync_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

type TmdbConfig struct {
	ID            uint   `json:"id" gorm:"primaryKey"`
	ApiKey        string `json:"api_key" gorm:"size:255"`
	ApiUrl        string `json:"api_url" gorm:"size:255;default:'https://api.themoviedb.org'"`
	ImageApiUrl   string `json:"image_api_url" gorm:"size:255;default:'https://image.tmdb.org'"`
	Language      string `json:"language" gorm:"size:10;default:'zh-CN'"`
	ImageLanguage string `json:"image_language" gorm:"size:10;default:'zh-CN'"`
	EnableProxy   bool   `json:"enable_proxy"`
	ProxyUrl      string `json:"proxy_url" gorm:"size:255"`
}

// Setting 通用键值配置（STRM / 代理 / EMBY 等）
type Setting struct {
	ID    uint   `json:"id" gorm:"primaryKey"`
	Key   string `json:"key" gorm:"uniqueIndex;size:50;not null"`
	Value string `json:"value" gorm:"type:text"` // JSON 配置
}

type ScrapeRule struct {
	ID      uint   `json:"id" gorm:"primaryKey"`
	Type    string `json:"type" gorm:"size:50;not null"` // recognizer, rename_rule, metadata, cleanup, category
	Enabled bool   `json:"enabled" gorm:"default:true"`
	Config  string `json:"config" gorm:"type:text"` // JSON 配置
}

type CategoryRule struct {
	ID         uint   `json:"id" gorm:"primaryKey"`
	MediaType  string `json:"media_type" gorm:"size:20;not null;index"` // movie, tv
	Name       string `json:"name" gorm:"size:100;not null"`            // 库内相对目录，如 电影/华语电影、动漫番剧
	Cid        string `json:"cid" gorm:"size:100"`                      // 115 文件夹 CID
	ArchiveDir string `json:"archive_dir" gorm:"size:200"`              // 归档子目录路径
	// Library 这一类整理进哪个媒体库（YAML 的 library 键）：库目录名或 cid，空 = 主媒体库。
	// 不是匹配条件：只写了它的规则照样是兜底。
	// 2026-10-20 起（MULTI-ACCOUNT-V2-PLAN.md §10.1）作废：放进哪个库由转存文件夹决定，这一列只为老数据留着
	Library string `json:"library" gorm:"size:200"`
	// SchemeID 属于哪一套分类方案（CategoryScheme.ID）。老数据迁移成方案 1「默认」
	SchemeID uint `json:"scheme_id" gorm:"index;default:0"`

	// 匹配维度（对齐 CMS 的 YAML 策略，逗号分隔多值）
	GenreIds         string `json:"genre_ids" gorm:"size:200"`         // TMDB 类型ID，如 "16,99"
	OriginalLanguage string `json:"original_language" gorm:"size:100"` // 原语言，如 "zh,cn,bo,za"
	OriginCountry    string `json:"origin_country" gorm:"size:100"`    // 原产地，如 "CN,TW,HK"
	Ext              string `json:"ext" gorm:"size:100"`               // 文件后缀，如 "iso"
	CustomRegex      string `json:"custom_regex" gorm:"size:500"`      // 自定义正则（匹配标题或原名）
	// 以下两项对齐 MoviePilot 的 category.yaml
	ProductionCountries string `json:"production_countries" gorm:"size:100"` // 制片国家（TMDB production_countries 的 iso_3166_1）
	ReleaseYear         string `json:"release_year" gorm:"size:100"`         // 发行年份，支持 2000-2010 范围
	// 以下五项 2026-10-30 起（api/catrule.go）：片名 / TMDB 标签按子串匹配；series_* 命中时在分类下加「X系列」子目录
	Keywords        string `json:"keywords" gorm:"size:500"`
	IncludeKeywords string `json:"include_keywords" gorm:"size:500"`
	SeriesKeywords  string `json:"series_keywords" gorm:"size:500"`
	SeriesActors    string `json:"series_actors" gorm:"size:500"`
	SeriesDirectors string `json:"series_directors" gorm:"size:500"`
	// Optional YAML 里写成 ?字段 的可选条件（字段键，逗号分隔）：可选条件之间「或」，至少命中一个
	Optional string `json:"optional" gorm:"size:200"`
	// YAML 里认不出的条件键（或值写成了映射等认不出的形态），逗号分隔。非空时这条规则永不匹配：
	// 此前它们被静默丢掉，一条只写了这些条件的规则会变成兜底，把后面的规则全吞掉
	Unsupported string `json:"unsupported" gorm:"size:200"`

	IsDefault bool `json:"is_default" gorm:"default:false"` // 是否兜底（未匹配任何分类时归入）
	Priority  int  `json:"priority" gorm:"default:0"`       // 优先级，从小到大，先匹配到先停止
}

// MediaLibrary 已整理的媒体记录（用于去重）
type MediaLibrary struct {
	ID            uint      `json:"id" gorm:"primaryKey"`
	TmdbID        int       `json:"tmdb_id" gorm:"index"`
	Title         string    `json:"title" gorm:"size:255"`
	OriginalTitle string    `json:"original_title" gorm:"size:255"`
	Year          string    `json:"year" gorm:"size:10"`
	MediaType     string    `json:"media_type" gorm:"size:20;index"` // movie, tv
	Category      string    `json:"category" gorm:"size:50;index"`   // 仪表盘按分类聚合高频查询
	TargetPath    string    `json:"target_path" gorm:"size:500"`
	OrigLanguage  string    `json:"original_language" gorm:"size:20"`
	OrigCountry   string    `json:"origin_country" gorm:"size:100"`
	PosterPath    string    `json:"poster_path" gorm:"size:255"` // TMDB 海报路径
	VoteAverage   float64   `json:"vote_average"`
	Overview      string    `json:"overview" gorm:"type:text"`
	CreatedAt     time.Time `json:"created_at"`
}

// UploadMark 已上传元数据文件的指纹（监控/兜底两引擎共用）。
// 持久化到 DB：重启后不再重复上传；Emby 重新刮削覆盖文件时
// mtime/size 变化，指纹不匹配即触发重传。
type UploadMark struct {
	ID      uint   `json:"id" gorm:"primaryKey"`
	Path    string `json:"path" gorm:"uniqueIndex;size:500"`
	ModTime int64  `json:"mod_time"` // unix nano
	Size    int64  `json:"size"`
}

// SyncEvent 115 生活事件落库（增量同步两阶段：先落库去重，再应用到本地）
type SyncEvent struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	EventID   string `json:"event_id" gorm:"uniqueIndex;size:64;not null"` // 115 事件 id（单调递增，可作游标）
	Type      string `json:"type" gorm:"size:40"`
	FileID    string `json:"file_id" gorm:"index;size:64"`
	FileName  string `json:"file_name" gorm:"size:500"`
	Cid       string `json:"cid" gorm:"size:64"`
	PickCode  string `json:"pick_code" gorm:"size:64"`    // 事件自带；有则零遍历直推 STRM，不必重遍历目录
	FileCat   string `json:"file_category" gorm:"size:4"` // "0"=目录 "1"=文件
	Size      int64  `json:"size"`
	EventTime int64  `json:"event_time"`                              // unix 秒
	Status    string `json:"status" gorm:"size:20;default:'pending'"` // pending / applied
	// Account 哪个 115 账号的事件（0 = 主账号，2026-10-20 V2）。别的账号的 EventID 带前缀 a{账号}:，
	// 事件 id 跨账号会不会撞没验证过，按最坏情况分开
	Account uint `json:"account" gorm:"index;default:0"`
	// Note 消费时怎么处理的，只给「Strm 管理 → 增量同步」的最近事件看（2026-10-23）：
	// self = 整理自己产生、整理时已落盘，跳过；outside = 不涉及媒体库（转存 / 已存在 / 冗余，或本地本来就没有）；空 = 照常处理
	Note      string     `json:"note" gorm:"size:16"`
	CreatedAt time.Time  `json:"created_at"`
	AppliedAt *time.Time `json:"applied_at"`
}

// SyncedFile 已同步到本地的文件台账（ strm 与附属文件），供 move/delete 事件精确定位
type SyncedFile struct {
 LocalSignature string `json:"-" gorm:"size:80"`
	ID       uint   `json:"id" gorm:"primaryKey"`
	FileID   string `json:"file_id" gorm:"uniqueIndex;size:64;not null"` // 115 文件 id
	PickCode string `json:"pick_code" gorm:"size:64"`
	Sha1     string `json:"sha1" gorm:"index;size:40"`               // 文件 sha1（整理去重用）
	RelPath  string `json:"rel_path" gorm:"size:500;not null;index"` // 相对本地库根的路径（含文件名）
	Kind     string `json:"kind" gorm:"size:10;index"`               // video / asset
	Size     int64  `json:"size"`
	// Account 这个文件在哪个 115 账号上（0 = 主账号，其他是 Storage.ID）。
	// FileID 按 115 的 fid 原样存：fid 是 115 全局的编号（openStrm 多账号也按 file_id 一个主键存），
	// 万一撞了，写台账时 applySyncResults 拒绝覆盖别的账号的行（不悄悄串号）
	Account uint `json:"account" gorm:"index;default:0"`
	// AdoptName 接管别的项目的 STRM 时（adopt.go），本地 STRM 名不是本站的两种写法，记下当时的网盘文件名。
	// 网盘上没改过名（文件名还是它）就一直沿用本地现有的 STRM 名（strmNameFor），否则全量会在旁边按本站写法再写一份；
	// 改过名就照本站写法走。空 = 不是这种情况
	AdoptName string `json:"adopt_name,omitempty" gorm:"size:500"`
	// OrphanAt 最近一次「完整」全量扫描中该文件在网盘上已不存在的时刻。
	// 非空即为失效 STRM 候选：本地 strm/附属还在，源文件没了（网页版手动删除、
	// 增量同步停机期间的变动等生活事件漏掉的情况）。只做标记不自动删除，
	// 由用户在同步页看过预览后手动触发清理
	OrphanAt *time.Time `json:"orphan_at" gorm:"index"`
	// VanishAt 仅保留旧数据库兼容。事件删除不再读写此标记，避免遗留候选扩大删除范围。
	VanishAt  *time.Time `json:"vanish_at" gorm:"index"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// DeepDeleteRecord 深度删除流水：一条 = 一次执行（一批文件）。
//
// 留痕不是为了好看：删除进的是 115 回收站，用户事后要还原时得知道
// 当时删的是哪几个 fid —— 台账行那时已经跟着删掉了，不留这张表就再也查不出来。
type DeepDeleteRecord struct {
	ID     uint   `json:"id" gorm:"primaryKey"`
	Reason string `json:"reason" gorm:"index;size:16"` // emby_webhook / manual_record（旧来源仅保留历史）
	Title  string `json:"title" gorm:"size:255"`       // 从 rel_path 推出的片名，给人看的
	// RelPaths / Fids 都是 JSON 数组。Fids 是回收站还原的凭据，别省
	RelPaths string `json:"rel_paths" gorm:"type:text"`
	Fids     string `json:"fids" gorm:"type:text"`

	VideoCnt  int       `json:"video_cnt"`
	AssetCnt  int       `json:"asset_cnt"`
	PanDirs   int       `json:"pan_dirs"`                    // 顺带清理掉的网盘空目录数
	Status    string    `json:"status" gorm:"index;size:16"` // done / rejected / failed（dry_run 仅为历史记录）
	Message   string    `json:"message" gorm:"size:500"`     // 被阈值拦下或失败时写原因
	CreatedAt time.Time `json:"created_at" gorm:"index"`
}

// DeepDeleteTombstone 「只清本地」删除留下的墓碑。
//
// 背景：Emby 里删条目，九成是「不想在媒体库里看到」，不等于要销毁 115 上的原始视频。
// 所以深度删除默认只删本地 STRM 树与台账行。但网盘文件还在，下一次全量同步会照着
// 网盘清单把 STRM 原样生成回来、海报墙重新出现 —— 删除等于白做。
//
// 这里按本地相对路径记一笔，applySyncResults 落盘前据此跳过。
// 用户在深度删除流水页点「恢复」就删掉这行，再扫一次库片就回来了。
// 只记 dir / file 两种粒度：整目录删的记目录，认不出布局退化成逐文件删的记文件。
type DeepDeleteTombstone struct {
	ID      uint   `json:"id" gorm:"primaryKey"`
	RelPath string `json:"rel_path" gorm:"index;size:500"` // 本地相对路径（含库名前缀）
	Kind    string `json:"kind" gorm:"size:16"`            // dir / file
	Title   string `json:"title" gorm:"size:255"`          // 从路径推出的片名，给人看的
	Reason  string `json:"reason" gorm:"size:32"`          // 来源：emby_webhook / manual …

	CreatedAt time.Time `json:"created_at" gorm:"index"`
}

// DownloadLink 来源链接：一条 = 一次提交的磁力/ed2k/HTTP/FTP 离线下载，
// 或一次 115 分享转存。它自己不再单独成页，只给整理记录当「来源」——
// 内容整理时按产物 fid / 名字认领（OrganizeRecord.LinkID），记录页据此带出原始链接。
//
// ⚠️ 认领产物**不允许新增任何 115 请求**，只能用已经在手的数据：
//   - 离线任务：监视器本来就在 30 秒轮询任务列表，顺手摘 file_id（产物 fid）与任务名
//   - 分享转存：/share/snap 的返回里本来就有顶层条目名，转存后 115 保留原名
type DownloadLink struct {
	ID     uint   `json:"id" gorm:"primaryKey"`
	Kind   string `json:"kind" gorm:"index;size:16"` // magnet / ed2k / http / ftp / share
	URL    string `json:"url" gorm:"size:1000"`      // 原始链接（分享链接不含提取码）
	Hash   string `json:"hash" gorm:"index;size:64"` // 磁力 btih / ed2k 文件 hash / 分享 share_code，与 115 任务列表对账用
	Name   string `json:"name" gorm:"size:500"`      // 任务名 / 分享标题 / 链接文件名（提交时取得到多少算多少，回填时补全）
	Source string `json:"source" gorm:"size:32"`     // 提交来源：web / 机器人 / 观影 / 影巢（老数据里还有已删除的 TG订阅）

	// ResultFids / ResultNames 产物在转存目录里的定位信息（JSON 数组），
	// 整理认领时用：fid 精确（离线任务的 file_id），名字兜底（分享转存只有名字）
	ResultFids  string `json:"result_fids" gorm:"type:text"`
	ResultNames string `json:"result_names" gorm:"type:text"`

	// ShareOut 整理完后要把这条分享发去哪些站（re0 / dian，逗号分隔，见 api/shareout.go）。
	// 提交时按当时的开关写下，之后改开关不影响已经提交的；空 = 不分享。
	// Code 是分享的访问码：URL 不带访问码，发布要用，只在打了分享标记的行上存
	ShareOut string `json:"share_out,omitempty" gorm:"index;size:32"`
	Code     string `json:"-" gorm:"size:16"`
	// ShareOuts 发布结果，列表接口按需填（不是表字段）
	ShareOuts []ShareOut `json:"share_outs,omitempty" gorm:"-"`

	CreatedAt time.Time `json:"created_at" gorm:"index"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ShareOut 一条来源链接发到一个站点的记账（api/shareout.go）：一站一行，也用来查重——
// 同一站、同一分享码发成过一次就不再发
type ShareOut struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	LinkID    uint   `json:"link_id" gorm:"index"`
	Site      string `json:"site" gorm:"index;size:8"` // re0 / dian
	ShareCode string `json:"share_code" gorm:"index;size:64"`
	TmdbID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type" gorm:"size:8"`
	// Status done = 发成了 / skipped = 不发（原因在 Message）/ failed = 失败，到期还会重试（Attempts 用完为止）
	Status   string    `json:"status" gorm:"index;size:16"`
	Message  string    `json:"message" gorm:"size:255"`
	Ref      string    `json:"ref" gorm:"size:64"` // 站点那边的编号（RE0 的 slug / 资源 id，癫影的 resource_id）
	Points   int       `json:"points"`             // 发布奖励的积分（癫影首次发布）
	Attempts int       `json:"attempts"`
	RetryAt  time.Time `json:"-"`
	// HiddenAt 用户在分享记录里「删除」的：界面上不再列出、失败的不再自动重试，行本身留着——
	// 它是这条链接在这个站「处理过了」的记账，也是同一分享码的去重依据，真删了定时那一轮会重发
	HiddenAt  *time.Time `json:"-" gorm:"index"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// PanSource 别的网盘的账号，只当「搬进 115」的来源用（2026-10-24，api/ali2115.go）：
// 不挂载、不生成 STRM、不播放。不放进 Storage —— 那张表很多地方默认只有 115 账号。
// 一种网盘可以登记好几个账号
type PanSource struct {
	ID   uint   `json:"id" gorm:"primaryKey"`
	Kind string `json:"kind" gorm:"index;size:16"` // ali（以后 guangya / p123）
	Name string `json:"name" gorm:"size:64"`       // 界面上的名字，默认取网盘昵称
	// Token 阿里云盘的 refresh token：每次刷新都会轮换，刷完必须写回，否则下次用旧的被拒
	Token     string     `json:"-" gorm:"size:1024"`
	UserID    string     `json:"user_id" gorm:"size:64"`
	DriveID   string     `json:"drive_id" gorm:"size:64"` // 存分享用的盘（资源盘，没有才是默认盘）
	Nick      string     `json:"nick" gorm:"size:64"`
	LastErr   string     `json:"last_err" gorm:"size:255"`
	LastOK    *time.Time `json:"last_ok"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ShareSource 分享 STRM 的一个 115 分享（2026-10-31，api/sharestrm.go，设计见 docs/115-station-notes/SHARE-STRM-PLAN.md）：
// 不转存，本地 STRM 直接指向别人的分享，播放时按分享换直链。分享里的文件不是本账号的，
// 所以不进 SyncedFile（深删、洗版、sha1 去重都按自己网盘的文件设计）
type ShareSource struct {
	ID          uint   `json:"id" gorm:"primaryKey"`
	ShareCode   string `json:"share_code" gorm:"uniqueIndex;size:32;not null"`
	ReceiveCode string `json:"-" gorm:"size:16"` // 提取码：不写进 STRM，改了只改这一行
	Title       string `json:"title" gorm:"size:500"`
	// Account 用哪个 115 账号的 Cookie 取直链（0 = 主号）。直链签给这个账号，播放算在它名下
	Account uint `json:"account" gorm:"default:0"`
	// LocalDir 分享根在本地的位置：分享 STRM 根（setting sharestrm.root）下的相对路径
	LocalDir string `json:"local_dir" gorm:"size:500;not null"`
	Layout   string `json:"layout" gorm:"size:16"` // keep 原样（阶段 1 只有这一种）
	// State ok / gone（分享已取消 / 过期）/ badcode（提取码错误）/ error / paused
	State      string     `json:"state" gorm:"size:16;index"`
	ShareState string     `json:"share_state" gorm:"size:8"` // 115 snap 的 shareinfo.share_state 原值
	LastError  string     `json:"last_error" gorm:"size:500"`
	LastCheck  *time.Time `json:"last_check"`
	Files      int        `json:"files"`                 // 本地写着的 STRM 数
	Assets     int        `json:"assets"`                // 下载到本地的附属文件数
	WalkDirs   int        `json:"walk_dirs"`             // 上一次列全时有几个目录：大分享追更间隔自动拉长
	Source     string     `json:"source" gorm:"size:32"` // 从哪添加的：web / 机器人
	// FollowHours 追更：隔几小时重新列一次分享，补新增的、收掉分享里没了的。0 = 不追更（只在点「立即检查」时检查）
	FollowHours int        `json:"follow_hours"`
	NextCheck   *time.Time `json:"next_check" gorm:"index"`
	Paused      bool       `json:"paused"`
	// FailStreak 连续几次网络 / 风控出错（按它退避）；GoneStreak 连续几次查到分享已失效（满 3 次才认定、通知一次）
	FailStreak int  `json:"fail_streak"`
	GoneStreak int  `json:"gone_streak"`
	Notified   bool `json:"-"` // 这次失效 / 提取码错误已经通知过
	// Ignored 待清理里点了「先留着」：失效了也不再列进待清理
	Ignored bool `json:"ignored"`
	// 本地整理（Layout = organize）认出的条目。TmdbID 认出后存下来，之后的检查按编号取、不再按名字搜（不会漂）；
	// Manual = 用户手动指定的。认不出时文件按原样放在 LocalDir 下，RecogNote 写原因
	TmdbID     int    `json:"tmdb_id"`
	MediaType  string `json:"media_type" gorm:"size:8"`
	MediaTitle string `json:"media_title" gorm:"size:300"`
	Category   string `json:"category" gorm:"size:200"`
	Manual     bool   `json:"manual"`
	RecogNote  string `json:"recog_note" gorm:"size:300"`
	// TitleDir 本地整理算出的标题目录（相对分享根）：刮削写在这里，删除分享时只剩元数据就整个收掉
	TitleDir string `json:"title_dir" gorm:"size:500"`
	// Adopted 从别的项目（p115strmhelper）接管来的：原样放时已有文件留在原来的位置（路径一变 Emby 观看记录就没了）
	Adopted bool `json:"adopted"`
	// SubID 订阅建的（订阅交付方式为分享 STRM，internal/api/subsharestrm.go）：这个订阅盘点时把这里的集算「已有」
	SubID uint `json:"sub_id" gorm:"index"`
	// OnlyFids 只建这些文件（JSON 数组，分享里的 fid）：订阅只要缺的那几集，空 = 整个分享都建
	OnlyFids string `json:"-" gorm:"type:text"`
	// Transferred 用户点了「转存这份」：分享已转进某个库的转存文件夹，等整理入库后按 sha1 收掉这里的 STRM
	Transferred *time.Time `json:"transferred"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// ShareFile 分享里本站写过 STRM（或下载过附属文件）的一个文件
type ShareFile struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	SourceID  uint   `json:"source_id" gorm:"uniqueIndex:idx_share_file;not null"`
	FileID    string `json:"file_id" gorm:"uniqueIndex:idx_share_file;size:32;not null"` // 分享内的 fid
	Sha1      string `json:"sha1" gorm:"index;size:40"`
	Size      int64  `json:"size"`
	Name      string `json:"name" gorm:"size:500"`
	SharePath string `json:"share_path" gorm:"size:1000"` // 分享内路径（含文件名）
	// RelPath 本地文件相对分享 STRM 根的路径（视频是 .strm）
	RelPath string `json:"rel_path" gorm:"size:1000;index"`
	Kind    string `json:"kind" gorm:"size:10"` // video / asset
	// GoneAt 某一轮完整检查里分享中已经没有这个文件：再一轮（隔 30 分钟以上）还没有才删本地（SHARE-STRM-PLAN.md §7.2）
	GoneAt *time.Time `json:"gone_at"`
	// Blocked 用户在 Emby 里删了它：行留着，之后的检查不再生成回来
	Blocked   bool      `json:"blocked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PtSite PT 站签到的一个站点（2026-10-26，api/ptsignin.go，设计见 docs/115-station-notes/PT-SIGNIN-PLAN.md）。
// 和 115 没有关系，不放进 Storage。Cookie / Token 只在这张表里，接口只回有没有、日志里不打印
type PtSite struct {
	ID      uint   `json:"id" gorm:"primaryKey"`
	Preset  string `json:"preset" gorm:"size:32"` // 预置站 key；自定义的站为空，走通用流程
	Name    string `json:"name" gorm:"size:64"`
	BaseURL string `json:"base_url" gorm:"size:255"` // https://站点/（带 attendance.php 的保留原样）
	Cookie  string `json:"-" gorm:"type:text"`
	Token   string `json:"-" gorm:"size:1024"`  // Rousi Pro 的 API Token
	UA      string `json:"ua" gorm:"size:512"`  // 空 = 内置的 Chrome UA
	Proxy   bool   `json:"proxy"`               // 走全局代理
	Mode    string `json:"mode" gorm:"size:16"` // signin 签到 / keep 只保号（只访问首页）
	Enabled bool   `json:"enabled"`
	// NeedFix 上一次是 Cookie / Token 失效：界面描红；改了凭据清掉
	NeedFix   bool      `json:"need_fix"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PtSigninLog 一个站一次签到的结果，保留含当天 14 天
type PtSigninLog struct {
	ID      uint      `json:"id" gorm:"primaryKey"`
	SiteID  uint      `json:"site_id" gorm:"index"`
	Day     string    `json:"day" gorm:"index;size:10"` // 2006-01-02
	At      time.Time `json:"at"`
	Trigger string    `json:"trigger" gorm:"size:16"` // cron / manual / bot / retry
	Result  string    `json:"result" gorm:"size:8"`   // ok 签到成功 / login 只确认登录 / fail 失败
	Reason  string    `json:"reason" gorm:"size:16"`  // 失败原因分类：cookie / token / cf / net / http / unknown
	Message string    `json:"message" gorm:"size:255"`
}

// EmbyExtractMark 请 Emby 提前探测媒体信息的记账（按 Emby 条目 id，见 api/embyextract.go）。
// 每次探测都经 302 取一次 115 直链，所以同一个条目的尝试次数与间隔必须有硬上限，
// 且重启后仍然有效 —— 失败 / 超时的条目绝不能每次入库确认、每次刮削都再探一遍。成功即删行
type EmbyExtractMark struct {
	ItemID   string    `json:"item_id" gorm:"primaryKey;size:64"`
	Attempts int       `json:"attempts"`
	LastAt   time.Time `json:"last_at" gorm:"index"`
	LastErr  string    `json:"last_err" gorm:"size:255"`
	// Label 条目怎么称呼（剧名 S01E02 / 片名）：任务中心列失败清单用，老记账为空
	Label string `json:"label" gorm:"size:255"`
	// IgnoredAt 用户在任务中心的失败清单里点了「忽略」：不再列出、也不再自动探测。
	// 只打标记不删行 —— 删了自动入口的次数就清零，下次入库确认又会再请求两次（§6.16 禁止重复探测）。
	// 手动探测照常可以，手动请求时清掉标记，再失败就重新出现在清单里
	IgnoredAt *time.Time `json:"ignored_at,omitempty"`
}

// MediaProbe 整理时读到的视频流信息（api/mediaprobe.go，补全命名里的画质变量用）。
// 按内容身份 sha1 记（没有 sha1 的按 pickcode），改名、搬移、重新整理都还认得：
// 读一次要取一次 115 直链，重新整理时同一份文件不能再读。成功的一直留着，失败的过一段时间才再试
type MediaProbe struct {
	Key      string    `json:"key" gorm:"primaryKey;size:64"` // sha1，或「pc:」+ pickcode
	Name     string    `json:"name" gorm:"size:512"`          // 读的时候叫什么（排查用）
	Info     string    `json:"info" gorm:"type:text"`         // mediaprobe.Info 的 JSON；失败时为空
	Err      string    `json:"err" gorm:"size:255"`
	Blocks   int       `json:"blocks"` // 发了几次 Range 请求
	Bytes    int64     `json:"bytes"`
	ProbedAt time.Time `json:"probed_at" gorm:"index"`
}

// PersonMeta TMDB 人物的中文名 / 头像 / 中文简介缓存（按 TMDB 人物 id，见 api/embypeople.go）。
// 演职人员补全任务查过一次就落这里：下次任务、以及刮削写 NFO 的演员名都读它，
// 同一个人不必再问 TMDB。ZhName 为空 = 查过但 TMDB 没有中文名
type PersonMeta struct {
	TmdbID      int       `json:"tmdb_id" gorm:"primaryKey;autoIncrement:false"`
	Name        string    `json:"name" gorm:"size:255"` // TMDB 原名
	ZhName      string    `json:"zh_name" gorm:"size:255"`
	ProfilePath string    `json:"profile_path" gorm:"size:128"`
	ZhBio       string    `json:"zh_bio" gorm:"type:text"`
	FetchedAt   time.Time `json:"fetched_at"`
}

// VicetkRoleMeta VICETK 定制：AI 翻译的角色名缓存（按 TMDB 人物 id + 角色原文）。
// 同一演员在不同片里角色不同，所以联合主键带上 Character 原文。
// ZhRole 为空 = 翻译过但失败 / AI 给不出结果，配合 FetchedAt 做退避，不反复烧 Token。
// 写 NFO 的 <role> 前查它（api/roletranslate.go），命中就不再调 AI
type VicetkRoleMeta struct {
	TmdbID    int       `json:"tmdb_id" gorm:"primaryKey;autoIncrement:false"`
	Character string    `json:"character" gorm:"primaryKey;size:255"` // 角色名原文
	ZhRole    string    `json:"zh_role" gorm:"size:255"`
	FetchedAt time.Time `json:"fetched_at"`
}

// VicetkTranslatedMark VICETK：片目级「已翻译」标记（api/vicetktransmark.go）。
// NFO 带中文角色名落盘成功后写一条；再刮削时命中即跳过 AI 角色翻译（防重复烧 Token，
// 对齐 ETK processed_log）。深度模式清空全表重翻。
// MediaAudit 保存片目复核的实际缺项与修复任务；不以已翻译标记代替内容检查。
type MediaAudit struct {
	Fingerprint string    `json:"fingerprint" gorm:"size:64"` // 已通过复核的输入版本；变化后重新检查。
	Key         string    `json:"key" gorm:"primaryKey;size:160"`
	ItemID      string    `json:"item_id" gorm:"index"`
	Name        string    `json:"name"`
	Scope       string    `json:"scope" gorm:"index"`
	Issues      string    `json:"issues" gorm:"type:text"`
	State       string    `json:"state" gorm:"index"`
	Jobs        string    `json:"jobs"`
	CheckedAt   time.Time `json:"checked_at"`
	TriedAt     time.Time `json:"tried_at"`
}

type VicetkTranslatedMark struct {
	TmdbID    int       `json:"tmdb_id" gorm:"primaryKey;autoIncrement:false"`
	MediaType string    `json:"media_type" gorm:"primaryKey;size:20"` // movie / tv
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// VicetkTextMeta VICETK：通用 AI 文本翻译缓存（api/vicetkpeopleai.go）。
// Kind = name（人名）/ bio（简介）；Src 原文，Zh 中文，FetchedAt 退避。
// TMDB 缺中文名/简介时（zh_name_ai / zh_bio_ai 开关）用，命中即不调 AI。
type VicetkTextMeta struct {
	Kind      string    `json:"kind" gorm:"primaryKey;size:20"`
	Src       string    `json:"src" gorm:"primaryKey;size:500"`
	Zh        string    `json:"zh" gorm:"size:500"`
	FetchedAt time.Time `json:"fetched_at"`
}

// VicetkDoubanCast VICETK：豆瓣演员表的缓存（api/vicetkdouban.go）。
// IMDbID 主键（frodo 按 imdb 反查豆瓣 subject）；CastJSON = 演员中文名→角色中文名；
// 空串 = 拉取失败记退避（7 天），免得每轮刮削都撞豆瓣速率限制。
type VicetkDoubanCast struct {
	IMDbID    string    `json:"imdb_id" gorm:"primaryKey;size:20"`
	CastJSON  string    `json:"cast_json" gorm:"type:text"`
	FetchedAt time.Time `json:"fetched_at"`
}

// EmbyPersonMark 演职人员补全对 Emby 人物条目的记账（按 Emby 人物 id）。
// TMDB 上没有头像 / 没有中文名 / 对不上号的人物很多，不记账的话每晚都要把它们重新问一遍。
// 补全成功（头像、中文名都有了）即删行
type EmbyPersonMark struct {
	PersonID  string    `json:"person_id" gorm:"primaryKey;size:64"`
	Name      string    `json:"name" gorm:"size:255"`
	TmdbID    int       `json:"tmdb_id"`
	State     string    `json:"state" gorm:"size:32"` // no_match / no_image / no_zh / failed
	Tries     int       `json:"tries"`
	NextAt    time.Time `json:"next_at" gorm:"index"` // 此前不再处理
	Note      string    `json:"note" gorm:"size:255"`
	UpdatedAt time.Time `json:"updated_at"`
}

// EmbyMeta VICETK「同步媒体数据」：Emby 已入库影片/剧集的文本元数据快照（api/vicetkembymeta.go）。
// 只存文本（编号 / 标题 / 年份 / 类型 / 演员 / 简介 / 路径 / 集数），图片与媒体文件不落库。
// 海报墙、自动整理确认、元数据补全、演员信息、媒体库统计都读这张表，不再每次去 Emby 分页拉
type EmbyMeta struct {
	ItemID          string    `json:"item_id" gorm:"primaryKey;size:64"` // Emby 条目 id（Movie / Series）
	Type            string    `json:"type" gorm:"size:20;index"`         // movie / tv
	Name            string    `json:"name" gorm:"size:512"`              // Emby 条目名
	TmdbID          string    `json:"tmdb_id" gorm:"size:32;index"`      // ProviderIds.Tmdb（空 = Emby 没认出）
	ImdbID          string    `json:"imdb_id" gorm:"size:24"`
	Year            int       `json:"year"`
	GenresJSON      string    `json:"genres_json" gorm:"size:512"`     // 类型（JSON 数组）
	PeopleJSON      string    `json:"people_json" gorm:"type:text"`    // 演职人员（JSON：name/character/role/tmdb_person_id）
	Overview        string    `json:"overview" gorm:"type:text"`       // 简介
	Path            string    `json:"path" gorm:"size:1024;index"`     // Emby 条目路径（换算本地用）
	LocalKey        string    `json:"local_key" gorm:"size:512;index"` // 对上的台账片目 key（对不上为空）
	CommunityRating float64   `json:"community_rating"`
	RuntimeMin      int       `json:"runtime_min"`
	HasPoster       bool      `json:"has_poster"` // Emby 里有主图（图片本身不下载，只记有无）
	HasBackdrop     bool      `json:"has_backdrop"`
	SyncedAt        time.Time `json:"synced_at" gorm:"index"`
}

// EmbyPlayEvent Link 2.0 事件通道（api/link_events.go）：Emby 行为事件一行一条。
// 播放 5 类（start/pause/halfway/stop）+ 评分（item.rate）落这里，
// 「最近播放 / 继续观看 / 评分同步」的数据底座（link2 设计 §7.1 P2）。
//
// ⚠️ 有意不落 SyncEvent：那是 115 生活事件的游标驱动表（EventID 单调递增参与
// fullSync 游标推进、pending 流水线按 115 事件名分发），混入 Emby 行为事件会被
// 增量流水线当垃圾消费并污染事件边界。独立表让「谁消费什么」干净分开。
// 去重（halfway 一次播放一条）在插件侧（T03 relay 的 R18 限流 + 同 session 去重）做；
// 本表以 (item_guid, event, occurred_at) 唯一键兜插件重试补发的重放
type EmbyPlayEvent struct {
	ID                 uint      `json:"id" gorm:"primaryKey"`
	Event              string    `json:"event" gorm:"size:40;uniqueIndex:idx_emby_play_dedup,priority:1"`     // playback.start/pause/halfway/stop / item.rate
	ItemGUID           string    `json:"item_guid" gorm:"size:64;uniqueIndex:idx_emby_play_dedup,priority:2"` // Emby 对外 id（Guid N 格式 32 hex）
	OccurredAt         time.Time `json:"occurred_at" gorm:"uniqueIndex:idx_emby_play_dedup,priority:3"`
	ItemID             string    `json:"item_id" gorm:"size:32;index"` // Emby 内部 id（long 的字符串形态），做条目关联键
	ItemType           string    `json:"item_type" gorm:"size:20"`
	ItemName           string    `json:"item_name" gorm:"size:500"`
	ItemPath           string    `json:"item_path" gorm:"size:1024"`
	SeriesID           string    `json:"series_id" gorm:"size:64"`
	SeasonNumber       *int      `json:"season_number"`
	EpisodeNumber      *int      `json:"episode_number"`
	RunTimeTicks       *int64    `json:"run_time_ticks"`
	UserName           string    `json:"user_name" gorm:"size:200"`
	DeviceName         string    `json:"device_name" gorm:"size:200"`
	ClientName         string    `json:"client_name" gorm:"size:200"`
	PlayMethod         string    `json:"play_method" gorm:"size:40"`
	PositionTicks      *int64    `json:"position_ticks"`
	PlayedToCompletion *bool     `json:"played_to_completion"`
	Rating             *float64  `json:"rating"`
	CreatedAt          time.Time `json:"created_at"`
}

// MetaFillMark 媒体信息补全（影视刮削页，api/metafill.go）对片目补刮的记账（按台账片目 key）。
// 补刮过、缺的还是那几样（TMDB 上就是没有背景图、目录名认不出条目 …）的片目，不记账的话每次定时都要白刮一遍。
// Lack 记当时缺什么（「背景图,3 集 NFO」）：缺的东西变了（新加了几集）就不算同一回事，照常补
type MetaFillMark struct {
	Key     string    `json:"key" gorm:"primaryKey;size:512"`
	Lack    string    `json:"lack" gorm:"size:512"`
	TriedAt time.Time `json:"tried_at"`
}

// ScrapeArtGap 刮削时 TMDB 确实没有的片目级图（按台账片目 key，api/scrapecore.go 写、localdetail.go 读）。
// 记下来海报墙就不把它算成「缺失」：TMDB 没有背景图的片目重刮多少遍都补不上，一直挂「部分」还会被补全反复白刮。
// 只记「TMDB 没有」，不记「下载失败」（后者照常算缺、下次再补）；每次刮削按 TMDB 最新结果覆写，补上了图就删行。
// TmdbID 记当时刮的条目：片目后来改指定了别的条目，这条结论就不算数（参考 LitePan strmscrape 的 no_backdrop）
type ScrapeArtGap struct {
	Key        string    `json:"key" gorm:"primaryKey;size:512"`
	TmdbID     int       `json:"tmdb_id"`
	NoBackdrop bool      `json:"no_backdrop"`
	CheckedAt  time.Time `json:"checked_at"`
}

// TmdbTVProgress 剧集在 TMDB 上播到第几集（海报墙卡片的「12/16 集」，api/localtvprog.go）。
// 一部剧一条，重启不丢：海报墙一打开就要显示，几百部剧没法每次都去 TMDB 现查
type TmdbTVProgress struct {
	TmdbID    int       `json:"tmdb_id" gorm:"primaryKey;autoIncrement:false"`
	Status    string    `json:"status"` // TMDB 的 Ended / Returning Series …
	Aired     int       `json:"aired"`  // 已播正片集数（不含第 0 季）
	Total     int       `json:"total"`  // 已排期正片集数（含没播的）
	FetchedAt time.Time `json:"fetched_at"`
}

// Subscription 资源订阅：一部片一条（api/subscribe*.go，设计见 docs SUBSCRIBE-PLAN.md）。
// 以 TMDB 条目为单位，定时回答「缺什么 → 哪条资源能补 → 补上了没有」。
// 同一部只能订阅一次（tmdb_id + media_type 唯一），范围在条目内调整
type Subscription struct {
	ID         uint   `json:"id" gorm:"primaryKey"`
	TmdbID     int    `json:"tmdb_id" gorm:"uniqueIndex:idx_sub_tmdb;not null"`
	MediaType  string `json:"media_type" gorm:"uniqueIndex:idx_sub_tmdb;size:10;not null"` // movie / tv
	Title      string `json:"title" gorm:"size:255"`
	OrigTitle  string `json:"orig_title" gorm:"size:255"`
	Year       string `json:"year" gorm:"size:10"`
	PosterPath string `json:"poster_path" gorm:"size:255"`

	// 剧集范围：all 全剧 / season 某一季 / range 某一季的集段（EpEnd 为 0 = 到这季最后一集）
	Scope    string `json:"scope" gorm:"size:10"`
	Season   int    `json:"season"`
	EpStart  int    `json:"ep_start"`
	EpEnd    int    `json:"ep_end"`
	Specials bool   `json:"specials"` // 全剧范围是否含第 0 季
	// Follow missing = 补缺集（范围内所有已播的都要有，默认）/ new = 只追 FollowFrom 之后播出的
	Follow     string     `json:"follow" gorm:"size:10"`
	FollowFrom *time.Time `json:"follow_from"`

	Sources string `json:"sources" gorm:"type:text"` // JSON 数组，空 = 跟随影视转存页的来源开关
	// RankLimit 画质门槛：只要命中洗版策略前 N 条规则的资源；0 = 不限（只用于排序）。
	// 不用「-1 = 不限」：GORM 对带 default 的字段遇到零值会改填默认值，显式设 0 存不进去
	RankLimit int    `json:"rank_limit"`
	Include   string `json:"include" gorm:"size:255"` // 逗号分隔，资源标题须命中其一
	Exclude   string `json:"exclude" gorm:"size:255"` // 逗号分隔，命中任一即丢
	// OfflineMode 离线策略：pack 只下合集包 / share_only 只转存分享 / any 不限；空 = 跟随订阅设置
	OfflineMode string `json:"offline_mode" gorm:"size:16"`
	// Cond 资源条件（分辨率 / 质量 / 特效 / 编码 / 发布组 / 中字 / 体积）的 JSON；空 = 跟随订阅设置，"{}" = 自定义成不限
	Cond string `json:"cond" gorm:"type:text"`
	// Priority 资源优先级（basic 基础 / follow 跟随洗版策略 / custom 自定义 + 规则）的 JSON；空 = 跟随订阅设置。
	// 2026-10-22 起取代资源条件里的画质几项（Cond 只剩中字与体积），见 internal/api/subpriority.go
	Priority string `json:"-" gorm:"type:text"`
	// Wash 洗版（2026-10-22，internal/api/subwash.go）：库里已有、没达标（没命中洗版策略第 1 条）的集，
	// 出现更好的资源就转进来交给整理替换。WashUntil = 补齐之后洗到哪天（补齐那一轮按订阅设置的天数算），之后停止检查
	Wash      bool       `json:"wash"`
	WashUntil *time.Time `json:"wash_until"`
	// Subdir 转存到哪个绑定了媒体库的转存子目录（cid）；空 = 跟随订阅设置，"root" = 转存目录本身
	Subdir string `json:"subdir" gorm:"size:64"`
	// Delivery 找到分享后怎么交付：transfer 转存进网盘、整理入库 / strm 不转存、建成分享 STRM（internal/api/subsharestrm.go）；空 = 跟随订阅设置
	Delivery string `json:"delivery" gorm:"size:16"`

	// State active 追更中 / paused 已暂停 / done 已完成 / stalled 长期找不到（降频检查）
	State       string     `json:"state" gorm:"index;size:10"`
	NextCheckAt *time.Time `json:"next_check_at" gorm:"index"`
	LastCheckAt *time.Time `json:"last_check_at"`
	LastResult  string     `json:"last_result" gorm:"size:255"`
	// Have / Total / Missing 上一轮算出的数字（范围内已播的集：已有 / 应有 / 缺），列表直接显示
	Have        int `json:"have"`
	Total       int `json:"total"`
	Missing     int `json:"missing"`
	EmptyRounds int `json:"empty_rounds"` // 连续没找到可用资源的轮数，退避用

	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	DoneAt    *time.Time `json:"done_at"`
}

// SubAttempt 订阅试过的资源：一次提交一条。
// 不能只靠 DownloadLink.Hash 判断「试过」：一个合集分享对 A 剧没用，不代表对 B 剧也没用；
// 连载分享更新后也要能再看一次（RetryAt）
type SubAttempt struct {
	ID     uint   `json:"id" gorm:"primaryKey"`
	SubID  uint   `json:"sub_id" gorm:"index;not null"`
	Hash   string `json:"hash" gorm:"index;size:64"` // 与 DownloadLink.Hash 同口径（linkHashOf）
	LinkID uint   `json:"link_id" gorm:"index"`      // 对应的 DownloadLink.ID：按它找整理记录结算
	// LinkIDs 一条资源解锁出一批离线链接、一起提交进同一个包装目录时，LinkID 之外那几条的 DownloadLink.ID（「,12,13,」）；
	// 整理记录认领到其中哪一条都不一定，结算要连它们一起查
	LinkIDs string `json:"link_ids" gorm:"size:500"`
	// Tasks 提交了几个 115 离线任务（0 按 1 算）：每月上限按任务数记账，一批链接是好几个
	Tasks  int    `json:"tasks"`
	Source string `json:"source" gorm:"size:16"`
	Kind   string `json:"kind" gorm:"size:16"`
	Title  string `json:"title" gorm:"size:500"`
	URL    string `json:"url" gorm:"size:1000"`
	// Wrapper 转存目录下的包装目录名：整理记录按它认领来源链接
	Wrapper  string `json:"wrapper" gorm:"size:255"`
	Episodes string `json:"episodes" gorm:"type:text"` // JSON 数组 ["S01E05", …]，电影为空
	// Status inflight 在路上 / ingested 补上了 / partial 补上一部分 / rejected 内容不对 /
	// failed 提交或整理失败 / useless 里面没有缺的集
	Status  string     `json:"status" gorm:"index;size:10"`
	Reason  string     `json:"reason" gorm:"size:500"`
	RetryAt *time.Time `json:"retry_at"`
	Points  int        `json:"points"` // 为它花了多少 RE0 积分（每日预算按它累计）
	// Wash 洗版的尝试（换掉库里没达标的集），不是补缺集：洗版只认洗版试过的，补缺试过没用的资源洗版还能再看
	Wash bool `json:"wash"`
	// ShareSourceID 交付成分享 STRM 的尝试（Kind = sharestrm）：建到哪个分享 STRM 上，结算看它写出了哪些集
	ShareSourceID uint       `json:"share_source_id" gorm:"index"`
	CreatedAt     time.Time  `json:"created_at" gorm:"index"`
	ResolvedAt    *time.Time `json:"resolved_at"`
}

// OrganizeRecord 整理记录：一条 = 一次整理动作处理的一个条目（一个待整理目录或一个散文件）。
// 与 MediaLibrary 的区别：MediaLibrary 是「一部影视一条」的去重快照（仪表盘用），
// 这里是「一次动作一条」的流水，失败与未识别同样留痕——识别错了要能回溯并重做。
type OrganizeRecord struct {
	ID         uint   `json:"id" gorm:"primaryKey"`
	BatchID    string `json:"batch_id" gorm:"index;size:32"` // 一轮整理的批次号
	Source     string `json:"source" gorm:"size:500"`        // 原目录名 / 原文件名
	SourceFid  string `json:"source_fid" gorm:"index;size:64"`
	SourceKind string `json:"source_kind" gorm:"size:8"` // dir / file
	// SourceCid 条目被扫到时所在的扫描根（待整理或转存目录）。
	// 人工确认模式下条目原地等待，确认时要回到同一个根里找散文件的字幕等附件
	SourceCid string `json:"source_cid" gorm:"size:64"`

	// awaiting = 人工确认模式下识别完成、文件原地未动，等用户确认或改指定
	Status  string `json:"status" gorm:"index;size:16"` // success / exists / failed / unrecognized / awaiting
	Stage   string `json:"stage" gorm:"size:16"`        // recognize / move / strm / scrape / confirm：失败发生在哪一步
	Message string `json:"message" gorm:"size:500"`

	TmdbID     int    `json:"tmdb_id" gorm:"index"`
	Title      string `json:"title" gorm:"size:255"`
	Year       string `json:"year" gorm:"size:10"`
	MediaType  string `json:"media_type" gorm:"size:20"`
	PosterPath string `json:"poster_path" gorm:"size:255"` // 列表直接出图，走 /tmdb/img 代理
	Category   string `json:"category" gorm:"size:50"`
	TargetDir  string `json:"target_dir" gorm:"size:500"` // 库内相对路径（不含库名）
	TargetCid  string `json:"target_cid" gorm:"size:64"`
	// LibCid TargetDir 在哪个媒体库：空 = 主媒体库（老记录都是空），附加媒体库记它的 cid
	LibCid string `json:"lib_cid" gorm:"size:64"`
	// LibID 落进哪个媒体库（Library.ID，2026-10-20 V2）。老记录为 0，按 LibCid 认（orgLibOfRecord）
	LibID uint `json:"lib_id" gorm:"index;default:0"`
	// Account 在哪个 115 账号上整理的（0 = 主账号）；重新整理、确认入库都用这个账号的通道
	Account uint `json:"account" gorm:"default:0"`
	// LibBySource 库是按来源定的（条目来自绑定了媒体库的转存子目录，stagingsub.go）。
	// 重新整理时这种记录留在原库，不再按分类规则改库：来源子目录事后可能已经不在、或改绑了
	LibBySource bool `json:"lib_by_source"`

	// Files 是 []{fid,name,kind} 的 JSON。fid 在 115 上移动/改名后不变，
	// 所以这就是「重新整理」原地捞回文件所需的全部定位信息
	Files       string `json:"files" gorm:"type:text"`
	VideoCount  int    `json:"video_count"`
	TotalSize   int64  `json:"total_size"`
	StrmCreated int    `json:"strm_created"`
	ScrapeState string `json:"scrape_state" gorm:"size:16"` // done / failed / skipped
	ScrapeMsg   string `json:"scrape_msg" gorm:"size:255"`

	// RecogKey 识别时用的「归一化片名|年份」。用户在确认/重新整理里手动指定条目时，
	// 按这个键记进 RecognizeMemory，下次同名的内容直接用人工的结论
	RecogKey string `json:"-" gorm:"size:255"`
	// RecogVia 识别出处：ai_title / ai_pick 是 AI 增强识别判定的，其余为空。
	// AIScore / AINote 是 AI 判定的分数与打分依据，记录页据此标注「AI 判定」
	RecogVia string `json:"recog_via" gorm:"size:16"`
	AIScore  int    `json:"ai_score"`
	AINote   string `json:"ai_note" gorm:"size:500"`
	// HoldAI 这条待确认是 AI 判定分数不够（或设置为一律确认）停下来的。
	// 与「人工确认」开关无关：开关关着时普通待确认会被自动整理接手，这种不会 ——
	// 否则每一轮都会重新识别、重新调一次模型、又停回来
	HoldAI bool `json:"hold_ai"`
	// HoldTwin TMDB 上有同名同分的另一部、分不出是哪一部而停下（tmdbmatch.go 的 choose / orgCtx.twinHold）。
	// 和 HoldAI 一样「人工确认」关着也不自动接手；确认或改指定之后也不清，靠它不写识别记忆
	// （名字里没年份，记下「凡人修仙传| → 某一部」会把另一部的内容永远认错）
	HoldTwin bool `json:"hold_twin"`
	// HoldDup 这条待确认是「同一次整理里几份不同的文件改出了同一个名字」停下来的（orgdup.go），
	// 比如同一集的粤语 / 英语两份。同 HoldAI：开关关着也不自动接手，必须由用户选。
	// DupGroups 是撞名的各组（[]dupGroup 的 JSON），DupChoice 是用户的选择（fid → keep / drop / A..Z）
	HoldDup   bool   `json:"hold_dup"`
	DupGroups string `json:"dup_groups" gorm:"type:text"`
	DupChoice string `json:"dup_choice" gorm:"type:text"`
	// HoldWash 这条待确认是「手动提交的内容不优于库里已有的」停下来问要不要强制洗版的
	// （org-basic.wash_ask，api/orgwashask.go）：115 同一个分享转存过一次就不能再转，
	// 直接移进「已存在」的话用户事后想换也换不回来。同 HoldDup：开关关着也不自动接手。
	// WashGroups 是判输的各个视频（[]washAskItem 的 JSON），WashChoice 是用户的回答（force 强制洗版 / skip 按已存在处理）
	HoldWash   bool   `json:"hold_wash"`
	WashGroups string `json:"wash_groups" gorm:"type:text"`
	WashChoice string `json:"wash_choice" gorm:"size:8"`
	// PendingTmdbID / PendingMediaType / PendingLabel 用户暂存的指定（还没提交到任务队列）。
	// 放在记录上而不是前端：改了几十条一刷新全丢是最坏的体验，换台设备也要能接着提交。
	// 提交入队时清空。PendingLabel 是「片名 (年份)」，列表直接显示，不必再查 TMDB
	PendingTmdbID    int    `json:"pending_tmdb_id" gorm:"index"`
	PendingMediaType string `json:"pending_media_type" gorm:"size:20"`
	PendingLabel     string `json:"pending_label" gorm:"size:255"`

	// LinkID 这批内容是从哪条离线/分享链接下来的（DownloadLink.ID，0 = 认不出来源）。
	// 一条链接可以对应多条记录（合集分享、散文件逐集），所以挂在记录这一侧
	LinkID uint `json:"link_id" gorm:"index"`
	// JobID 最近一次处理这条记录的队列任务（TaskJob.ID，0 = 不是队列里跑出来的，或早于这个字段的老记录）。
	// 重新整理 / 确认入库写回原记录时覆盖成新任务：任务中心与记录页据此互相跳转。
	// 老记录没法回填 —— BatchID 是秒级时间戳，同一秒可能有几个任务，对不准
	JobID uint `json:"job_id" gorm:"index"`

	ManualTmdb bool      `json:"manual_tmdb"` // 用户手动指定过 TMDB 条目
	RedoCount  int       `json:"redo_count"`
	CreatedAt  time.Time `json:"created_at" gorm:"index"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// TaskJob 任务队列里的一个任务（重新整理 / 确认入库 …）。
// 手动操作不再在 HTTP 请求里抢锁同步跑完，而是入队立即返回，由常驻 worker 串行执行；
// 这张表同时是任务历史。设计见 docs/115-station-notes/TASK-QUEUE-PLAN.md
type TaskJob struct {
	ID    uint   `json:"id" gorm:"primaryKey"`
	Kind  string `json:"kind" gorm:"index;size:16"` // redo / confirm
	Title string `json:"title" gorm:"size:255"`
	// Params 执行参数 JSON（record_id、tmdb_id …）
	Params string `json:"-" gorm:"type:text"`
	// DedupeKey 同键的排队任务只保留一条（如 record:123：同一条记录改了几次指定，以最后一次为准）
	DedupeKey string `json:"-" gorm:"index;size:64"`
	// Priority 0 = 手动，1 = 后台；排队中按 Priority, ID 取，运行中的任务不抢占
	Priority int    `json:"priority" gorm:"index"`
	Status   string `json:"status" gorm:"index;size:16"` // queued / running / success / partial / failed / canceled / interrupted
	Source   string `json:"source" gorm:"size:16"`       // web / wecom / cron / offline
	// Progress 结束时的进度快照 JSON；运行中以内存为准
	Progress string `json:"-" gorm:"type:text"`
	Message  string `json:"message" gorm:"size:500"`
	Result   string `json:"-" gorm:"type:text"`
	// Probe 探测任务（kind=probe）的逐条结果 JSON（jobProbeReport），探测 worker 边探边写。
	// 单独一列：任务结束时写 Result 的那一下不会把它盖掉
	Probe      string     `json:"-" gorm:"type:text"`
	CreatedAt  time.Time  `json:"created_at" gorm:"index"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// RecognizeMemory 识别记忆：人工指定过的「片名 + 年份 → TMDB 条目」。
// 只在人给出结论时写（待确认里改指定 / 重新整理选了条目），自动识别的结果不写 ——
// 自动结果下次照样能搜出来，写进来只会把一次误识别固化下去
type RecognizeMemory struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	TitleKey  string    `json:"title_key" gorm:"size:255;uniqueIndex:idx_recog_mem"` // titleKey 归一化后的片名
	Year      string    `json:"year" gorm:"size:10;uniqueIndex:idx_recog_mem"`       // 文件名里的年份，没有为空
	TmdbID    int       `json:"tmdb_id"`
	MediaType string    `json:"media_type" gorm:"size:20"`
	Title     string    `json:"title" gorm:"size:255"`  // TMDB 片名，日志与界面展示用
	Sample    string    `json:"sample" gorm:"size:500"` // 当时人工指定的那条记录的原名，让人看得出这条记忆是怎么来的
	Hits      int       `json:"hits"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Library 媒体库：一个库一条（2026-10-20，MULTI-ACCOUNT-V2-PLAN.md §10.1）。
//
//	名称 → 115 网盘目录（连同账号）→ 本地目录（媒体根下）→ 转存/待整理文件夹 → 分类方案
//
// 放进哪个库的转存文件夹，就整理进哪个库、按这个库选的分类方案分目录；不选方案就直接放进网盘目录下。
// 没设转存文件夹的库只同步 STRM（原来的「我自己整理」）。
// 取代 setting full.cid / full.extra_libs / acct_libs / lib_opts / staging_libs 那几份散着的配置
type Library struct {
	ID   uint   `json:"id" gorm:"primaryKey"`
	Name string `json:"name" gorm:"size:100;not null"`
	// Account 网盘目录在哪个 115 账号上：0 = 主账号，其他是 Storage.ID
	Account uint   `json:"account" gorm:"index;default:0"`
	Cid     string `json:"cid" gorm:"size:64;not null"`
	Path    string `json:"path" gorm:"size:1000"` // 网盘绝对路径，选目录时记下的，给人看
	// Local 本地目录：媒体根（MEDIA_ROOT，默认 /media）下的相对路径，可以多级（电影/主号）；各库之间不能重名、不能互相包含
	Local string `json:"local" gorm:"size:500;not null"`
	// Kind VICETK 库类型：strm = 302 直链库（视频在网盘，本地只放 .strm，默认）；
	// local = 本地影视库（视频文件就在本地磁盘/内网存储，不走 302）。
	// 空 = 按 strm 处理（老数据兼容）。刮削/翻译对两种库都生效（vicetklocal.go）
	Kind string `json:"kind" gorm:"size:16;default:strm"`
	// SyncMode 探测/媒体信息获取模式（2026-12-05）：
	//   strm302 = 传统 302（探测走网盘直链，默认；空同 strm302 老数据兼容）
	//   dual    = 网盘+挂载双源（播放走 strm 302 直链；媒体信息由 VICETK 对挂载内
	//             同名真实文件 ffprobe 后经 Link 插件直写，见 vicetkprobe.go）
	SyncMode string `json:"sync_mode" gorm:"size:16;default:strm302"`
	// MountRoot 双库模式用：挂载根（如 /mnt/cloudnas），库内相对路径与网盘树一致；
	// 空 = 未配置挂载（dual 模式下回退 strm302 行为）
	MountRoot string `json:"mount_root" gorm:"size:500"`
	// StagingCid 转存/待整理文件夹（和网盘目录同一个账号）；空 = 只同步不整理
	LocalPaths string `json:"local_paths" gorm:"type:text"`
 LocalPending string `json:"local_pending"`
 LocalUnrecognized string `json:"local_unrecognized"`
 MonitorExtensions string `json:"monitor_extensions"`
 UnrecognizedCid  string `json:"unrecognized_cid" gorm:"size:64"`
	UnrecognizedPath string `json:"unrecognized_path" gorm:"size:500"`
	StagingCid       string `json:"staging_cid" gorm:"size:64"`
	StagingPath      string `json:"staging_path" gorm:"size:1000"`
	// SchemeID 分类方案（CategoryScheme.ID）；0 = 不分类，整理直接放进网盘目录下
	SchemeID uint `json:"scheme_id" gorm:"default:0"`
	// Depth 不分类时片目在库下第几层（1–3，0 按 1）。整理进来的就是 1；只同步的库是用户自己的目录结构，要声明
	Depth int `json:"depth" gorm:"default:0"`
	// Scrape 刮不刮：auto / manual / off
	Scrape string `json:"scrape" gorm:"size:16"`
	// Upload 把本地新产生的 NFO / 图片回传这个库的 115 目录（2026-10-24 起每库一个开关，取代全局的 monitor.enabled）。
	// 上传是 115 风控敏感操作，新建的库默认关
	Upload bool `json:"upload" gorm:"default:false"`
	// Collections 合集目录（2026-10-29）：JSON 数组，库内相对路径。用户在海报墙上标记的「一个文件夹里放着好几部片」，
	// 认片目时往下再认一层：里面的子目录各算一部、直接放着的视频各算一部（ledger.go 的 descendCollections）。
	// 只能标记，不按名字推断（Jellyfin 的 [boxset] 同理：交给用户说）
	Collections string    `json:"collections" gorm:"type:text"`
	Sort        int       `json:"sort" gorm:"default:0"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CategoryScheme 一套二级分类方案（2026-10-20）：自动整理页可以存多套，每个媒体库选一套用。
// Config 就是原来那份 YAML（去掉了 library 键），规则行在 CategoryRule 里按 SchemeID 分开
type CategoryScheme struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	Name      string    `json:"name" gorm:"size:100;not null;uniqueIndex"`
	Config    string    `json:"config" gorm:"type:text"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// EventSuppress 整理自产事件抑制表：整理自己做的每一次 move/rename 都登记 fid，
// 生活事件绕一圈回来时命中就删除该行并跳过（命中即消费，pop 语义）。
// 落库而不是内存 map：进程重启后 pending 事件还会被重新消费，内存标记会丢。
type EventSuppress struct {
	ID       uint      `json:"id" gorm:"primaryKey"`
	FileID   string    `json:"file_id" gorm:"uniqueIndex;size:64"`
	Op       string    `json:"op" gorm:"size:16"` // move / rename
	ExpireAt time.Time `json:"expire_at" gorm:"index"`
}

// PathCache 115 目录 id → 网盘绝对路径。
//
// 生活事件只带 parent_id 不带路径，每条事件都要把 cid 还原成路径；
// move/rename 的【旧】路径更是只能从这里拿（事件里的字段全是新位置）。
// 一次祖先链请求就能把整条链的每一级都写进来，后续同目录的事件零请求。
//
// ⚠️ 只缓存目录。目录被改名/移动/删除后必须失效对应子树，
// 否则「已搬进冗余的目录」会被算成还在媒体库里（见 forgetPathsUnder）
type PathCache struct {
	FileID    string    `json:"file_id" gorm:"primaryKey;size:64"`
	ParentID  string    `json:"parent_id" gorm:"index;size:64"`
	Name      string    `json:"name" gorm:"size:500"`
	Path      string    `json:"path" gorm:"size:1000;index"` // 网盘绝对路径，/ 开头
	UpdatedAt time.Time `json:"updated_at"`
}

var DB *gorm.DB

func InitDB(dbPath string) (*gorm.DB, error) {
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}

	// 自动迁移
	if err := db.AutoMigrate(
		&Admin{},
		&Storage{},
		&StrmFile{},
		&SyncTask{},
		&TmdbConfig{},
		&Setting{},
		&ScrapeRule{},
		&CategoryRule{},
		&MediaLibrary{},
		&SyncEvent{},
		&SyncedFile{},
		&DownloadLink{},
		&UploadMark{},
		&OrganizeRecord{},
		&EventSuppress{},
		&PathCache{},
		&DeepDeleteRecord{},
		&DeepDeleteTombstone{},
		&RecognizeMemory{},
		&TaskJob{},
		&EmbyExtractMark{},
		&MediaProbe{},
		&PersonMeta{},
		&EmbyPersonMark{},
		&VicetkRoleMeta{},
		&VicetkTranslatedMark{},
		&MediaAudit{},
		&VicetkTextMeta{},
		&VicetkDoubanCast{},
		&MetaFillMark{},
		&EmbyMeta{},
		&EmbyPlayEvent{},
		&ScrapeArtGap{},
		&Subscription{},
		&SubAttempt{},
		&ShareOut{},
		&TmdbTVProgress{},
		&Library{},
		&CategoryScheme{},
		&PanSource{},
		&PtSite{},
		&PtSigninLog{},
		&ShareSource{},
		&ShareFile{},
	); err != nil {
		return nil, err
	}
	// 「媒体补全」与刮削「轨道探测」写 NFO 两个功能已删（2026-09-29），它们的表一并清掉
	for _, t := range []string{"media_enriches", "probe_caches"} {
		if db.Migrator().HasTable(t) {
			if err := db.Migrator().DropTable(t); err != nil {
				log.Printf("[数据库] ○ 清理废弃表 %s 失败: %v", t, err)
			}
		}
	}

	DB = db
	return db, nil
}

func IsInitialized(db *gorm.DB) (bool, error) {
	var count int64
	err := db.Model(&Admin{}).Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// ResetAdmin 删除管理员账号（保留所有其他配置），用于忘记密码时重置
func ResetAdmin(db *gorm.DB) error {
	return db.Where("1 = 1").Delete(&Admin{}).Error
}

// InitDefaultCategories 初始化 CMS 风格的默认二级分类（首次使用时调用）
func InitDefaultCategories(db *gorm.DB) error {
	var count int64
	if err := db.Model(&CategoryRule{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil // 已存在，跳过
	}

	// Name 就是库内目录名（相对媒体库根，多级用 / 分隔），写什么就落到哪 ——
	// 整理时不会再额外补一层「电影/」「剧集/」，所以这里必须带全
	defaults := []CategoryRule{
		// 电影分类
		{MediaType: "movie", Name: "电影/动画电影", GenreIds: "16", Priority: 1},
		{MediaType: "movie", Name: "电影/华语电影", OriginalLanguage: "zh,cn,bo,za", Priority: 2},
		{MediaType: "movie", Name: "电影/纪录片", GenreIds: "99", Priority: 3},
		{MediaType: "movie", Name: "电影/外语电影", IsDefault: true, Priority: 99},
		// 电视剧分类
		{MediaType: "tv", Name: "电视剧/国漫", GenreIds: "16", OriginCountry: "CN,TW,HK", Priority: 1},
		{MediaType: "tv", Name: "电视剧/日番", GenreIds: "16", OriginCountry: "JP", Priority: 2},
		{MediaType: "tv", Name: "电视剧/纪录片", GenreIds: "99", Priority: 3},
		{MediaType: "tv", Name: "电视剧/综艺", GenreIds: "10764,10767", Priority: 4},
		{MediaType: "tv", Name: "电视剧/国产剧", OriginCountry: "CN,TW,HK", Priority: 5},
		{MediaType: "tv", Name: "电视剧/欧美剧", OriginCountry: "US,FR,GB,DE,ES,IT,NL,PT,RU,UK", Priority: 6},
		{MediaType: "tv", Name: "电视剧/日韩剧", OriginCountry: "JP,KP,KR,TH,IN,SG", Priority: 7},
		{MediaType: "tv", Name: "电视剧/未分类", IsDefault: true, Priority: 99},
	}
	return db.Create(&defaults).Error
}

// WashYAMLHeader 「简单设置」生成的 YAML 顶上的说明，默认策略同样带着
const WashYAMLHeader = `# 洗版策略：库里已经有这部片（剧集是这一集）时又来了一份，怎么办。
# 这份是「简单设置」生成的；在专家模式里改成简单设置表示不了的写法（按分类分开、priority_level 分档）后，只能在专家模式里改。
# mode：replace 换成更好的 / coexist 两份都留 / skip 不要新的；old_version_target：旧版去向 redundant 冗余 / delete 115 回收站
# prefer：画质偏好，依次比 不要的 → 分辨率 → 杜比视界（优先要时）→ 片源 → HDR → 视频编码 → 偏好发布组 → 体积
#   max_pix: 1080p                    最高 1080p（4K 当作不要）；不写 = 越高越好
#   dv: prefer / any / avoid          杜比视界：优先要 / 无所谓 / 不要
#   size: small / large               画质一样时留体积小 / 大的；不写 = 不看体积
#   avoid: [hdtv, cam, dvdrip, le720] 不要的资源：HDTV / 枪版 / DVDRip / 720p 及以下
#   avoid_words: [...]                文件名里有这些词的也不要
#   teams: [...]                      画质一样时偏好的发布组
`

// DefaultWashYAML 默认洗版策略（首次部署播种进 ScrapeRule.wash_config）。
// 引擎只认库里存的这份 YAML：用户改过就按用户的，清空就是不洗版——
// 代码里不再留任何隐式兜底，否则「我明明清空了还在洗」无从解释。
// 2026-10-23 起是「简单设置」那一套（prefer），原来分档那份留作 LegacyDefaultWashYAML 给迁移认
const DefaultWashYAML = WashYAMLHeader + `洗版策略:
  mode: replace
  old_version_target: redundant
  prefer:
    dv: any
    avoid: [hdtv, cam]
`

// LegacyDefaultWashYAML 2026-10-23 之前播种的默认策略。它会让 4K WEB-DL 输给 1080p 蓝光、
// 带 DV 的 4K 输给 1080p（没命中任何一条 = 最差），没改过它的部署启动时换成新默认（MigrateWashSimple）
const LegacyDefaultWashYAML = `# 洗版模式：coexist共存 / skip跳过 / replace替换 / max_size最大 / min_size最小
# scope：all=全局只留一个最优 / group=按分辨率分组各留一个（如1080p/2160p各一）
# old_version_target：旧版去向 redundant冗余 / existing已存在 / delete移入115回收站（默认冗余）
# replace：新版更好才替换，全部打平不换。不配 priority_level 时按默认画质比（分辨率 → 片源 → HDR → 视频编码）；
# 配了就先比命中第几条（越靠上越好），命中同一条再按默认画质比
# 优先级字段说明：
#   resource_pix: 分辨率（2160p, 1080p, 720p）
#   resource_type: 资源质量（BluRay, WEB-DL, HDTV）
#   video_encode: 视频编码（H265, x264, HEVC, AV1）
#   audio_encode: 音频编码（TrueHD, Atmos, DTS-HD, AAC）
#   resource_effect: 特效（DV.HDR, HDR10+, 排除用!前缀如!DV）
#   resource_team: 发布组（WiKi, TnT, FRDS）
#   resource_size: 体积条件（<30G, >=5G, 5G-30G）
#   size_prefer: small / large，两份都命中这一条时先比体积（4K 留小体积就写在 2160p 那条上）
电影洗版策略:
  mode: replace
  media_type: movie
  priority_level:
  - resource_team: "WiKi"
    resource_effect: "!DV.HDR,!DV"
  - resource_pix: "2160p"
    resource_type: "BluRay"
    resource_effect: "!DV.HDR,!DV"
  - resource_pix: "1080p"
    resource_type: "BluRay"

剧集洗版策略:
  mode: replace
  media_type: tv
  priority_level:
  - resource_pix: "2160p"
    resource_effect: "!DV.HDR,!DV"
  - resource_pix: "1080p"
`

// InitDefaultWashConfig 首次部署播种默认洗版策略。
//
// 播种的是引擎真正读的 ScrapeRule(type=wash_config)——此前播的是 WashRule 表，
// 而那张表没有任何代码再读，于是全新部署的洗版恒等于关闭，界面上却因为
// 前端拿默认 YAML 兜底显示而看着像已经配好了。
//
// 只在「这一行压根不存在」时播种：行一旦存在（哪怕 Config 被清空）就不再碰，
// 用户清空即表示不洗版
func InitDefaultWashConfig(db *gorm.DB) error {
	var count int64
	if err := db.Model(&ScrapeRule{}).Where("type = ?", "wash_config").Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	return db.Create(&ScrapeRule{Type: "wash_config", Enabled: true, Config: DefaultWashYAML}).Error
}
