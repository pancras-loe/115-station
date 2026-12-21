package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"115-station/internal/model"
)

func TestDlLinkBindAndLookup(t *testing.T) {
	prevDB := model.DB
	t.Cleanup(func() { model.DB = prevDB })
	db, err := model.InitDB("file:dllinkbind_test?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	h := &Handler{DB: db}

	// 1. 离线任务提交 → 绑定 TMDB → 离线监视器回填 fid → 按 fid 精确命中
	magnet := "magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	linkID := dlLinkRecord(h, magnet, "", "", "观影", nil)
	if dlLinkNeedsSync(db, linkID) {
		t.Fatal("未绑定 TMDB 时 dlLinkNeedsSync 应为 false")
	}
	dlLinkBindTmdb(db, linkID, 575219, "movie")
	if !dlLinkNeedsSync(db, linkID) {
		t.Fatal("已绑定 TMDB 且未回填 fid 时 dlLinkNeedsSync 应为 true")
	}
	dlLinkSyncTask(h, offlineTaskInfo{
		key:    "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		name:   "Pegasus.2019.2160p",
		fileID: "fid_pegasus",
		status: 2,
	})
	if dlLinkNeedsSync(db, linkID) {
		t.Fatal("回填 fid 后 dlLinkNeedsSync 应为 false")
	}

	gotID, gotType, ok := dlLinkTmdbFor(db, []string{"fid_pegasus"}, nil)
	if !ok || gotID != 575219 || gotType != "movie" {
		t.Fatalf("fid 精确匹配 = (%d, %q, %v)，期望 (575219, movie, true)", gotID, gotType, ok)
	}

	// 2. 分享转存（无 fid，按顶层目录名兜底）
	shareID := dlLinkRecord(h, "https://115cdn.com/s/swbind123", "share", "狂飙", "盘搜", []string{"狂飙.2023.4K"})
	dlLinkBindTmdb(db, shareID, 218022, "tv")
	gotID, gotType, ok = dlLinkTmdbFor(db, []string{"unknown_fid"}, []string{"狂飙.2023.4K/"})
	if !ok || gotID != 218022 || gotType != "tv" {
		t.Fatalf("名字兜底匹配 = (%d, %q, %v)，期望 (218022, tv, true)", gotID, gotType, ok)
	}

	// 3. 409 重复提交：按 URL 指纹给已有记录补绑 TMDB
	magnet2 := "magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	id2 := dlLinkRecord(h, magnet2, "", "", "web", nil)
	dlLinkSyncTask(h, offlineTaskInfo{
		key:    "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
		name:   "Dup.Movie.2024",
		fileID: "fid_dup",
		status: 2,
	})
	dlLinkBindTmdbByURL(db, magnet2, 999001, "movie")
	gotID, gotType, ok = dlLinkTmdbFor(db, []string{"fid_dup"}, nil)
	if !ok || gotID != 999001 || gotType != "movie" {
		t.Fatalf("409 补绑匹配 (id=%d) = (%d, %q, %v)，期望 (999001, movie, true)", id2, gotID, gotType, ok)
	}

	// 4. 时间窗：20 天前的记录，fid 精确仍有效（30 天窗），但名字兜底已过期（14 天窗）
	oldAt := time.Now().Add(-20 * 24 * time.Hour)
	db.Model(&model.DownloadLink{}).Where("id = ?", linkID).Update("created_at", oldAt)
	if _, _, ok := dlLinkTmdbFor(db, []string{"fid_pegasus"}, nil); !ok {
		t.Fatal("20 天前的记录按 fid 精确匹配应在 30 天窗内生效")
	}
	if _, _, ok := dlLinkTmdbFor(db, nil, []string{"Pegasus.2019.2160p"}); ok {
		t.Fatal("20 天前的记录按名字兜底应超出 14 天窗")
	}
}

func TestIsMultiTitleContainer(t *testing.T) {
	// 单层套娃 → 不是合集
	if isMultiTitleContainer([]dirEntry{{Name: "Movie.2024"}}) {
		t.Fatal("单层子目录不应判为多部合集")
	}
	// 多季剧集 → 不是合集
	if isMultiTitleContainer([]dirEntry{{Name: "Season 1"}, {Name: "Season 2"}, {Name: "Specials"}}) {
		t.Fatal("多季 + Specials 不应判为多部合集")
	}
	if isMultiTitleContainer([]dirEntry{{Name: "S01"}, {Name: "S02"}, {Name: "SP"}}) {
		t.Fatal("S01/S02/SP 不应判为多部合集")
	}
	if isMultiTitleContainer([]dirEntry{{Name: "第一季"}, {Name: "第2季"}}) {
		t.Fatal("中文季目录不应判为多部合集")
	}
	// 多部影片 → 判为合集
	if !isMultiTitleContainer([]dirEntry{{Name: "流浪地球 (2019)"}, {Name: "流浪地球2 (2023)"}}) {
		t.Fatal("多部影片子目录应判为多部合集")
	}
}

func TestHasBindTypeConflict(t *testing.T) {
	tvFiles := []remoteFile{
		{Name: "Show.S01E01.1080p.mkv"},
		{Name: "Show.S01E02.1080p.mkv"},
	}
	if !hasBindTypeConflict("movie", tvFiles, nil) {
		t.Fatal("绑定为 movie 但目录含 S01E01 + S01E02 应判为冲突")
	}
	if hasBindTypeConflict("tv", tvFiles, nil) {
		t.Fatal("绑定为 tv 遇到多集不应判为冲突")
	}
	if hasBindTypeConflict("movie", []remoteFile{{Name: "Movie.2024.1080p.mkv"}}, nil) {
		t.Fatal("绑定为 movie 遇到单文件不应判为冲突")
	}
	if hasBindTypeConflict("tv", []remoteFile{{Name: "Show.S01E01.1080p.mkv"}}, nil) {
		t.Fatal("绑定为 tv 遇到单集文件不应判为冲突")
	}
}

func TestInheritBoundMedia(t *testing.T) {
	prevDB := model.DB
	t.Cleanup(func() { model.DB = prevDB })
	db, err := model.InitDB("file:dllinkbind_inherit?mode=memory&cache=shared")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	h := &Handler{DB: db}

	// 假 TMDB 服务：只响应 /movie/575219 与 /tv/218022
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/movie/575219"):
			_, _ = w.Write([]byte(`{"id":575219,"title":"飞驰人生","original_title":"飞驰人生","release_date":"2019-02-05"}`))
		case strings.Contains(r.URL.Path, "/tv/218022"):
			_, _ = w.Write([]byte(`{"id":218022,"name":"狂飙","original_name":"狂飙","first_air_date":"2023-01-14"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tc := &TmdbClient{APIKey: "test-key", APIURL: srv.URL, httpClient: srv.Client()}

	// 绑定一条电影离线（按顶层 fid）
	idMovie := dlLinkRecord(h, "magnet:?xt=urn:btih:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC", "", "", "观影", nil)
	dlLinkBindTmdb(db, idMovie, 575219, "movie")
	dlLinkSyncTask(h, offlineTaskInfo{
		key:    "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC",
		name:   "Pegasus.2019",
		fileID: "fid_movie_top",
		status: 2,
	})

	// 绑定一条多季剧集离线（按顶层 fid）
	idTV := dlLinkRecord(h, "magnet:?xt=urn:btih:DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD", "", "", "观影", nil)
	dlLinkBindTmdb(db, idTV, 218022, "tv")
	dlLinkSyncTask(h, offlineTaskInfo{
		key:    "DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD",
		name:   "The.Knockout",
		fileID: "fid_tv_top",
		status: 2,
	})

	var logs []string
	ctx := &orgCtx{
		tc:     tc,
		onLog:  func(s string) { logs = append(logs, s) },
		top:    "The.Knockout",
		topFid: "fid_tv_top",
	}

	// 1. 多季剧集子目录（!multiContainer）：通过 topFid 继承顶层绑定
	m := ctx.inheritBoundMedia("Season 1", false, []string{"fid_s01"}, []string{"Season 1", "The.Knockout"},
		[]remoteFile{{Name: "E01.mkv"}, {Name: "E02.mkv"}})
	if m == nil || m.TmdbID != 218022 || m.MediaType != "tv" || m.matchHow != "来源绑定" {
		t.Fatalf("多季剧集应继承顶层绑定，实际: %+v", m)
	}

	// 2. 多部合集容器子目录（multiContainer=true）：不继承顶层绑定
	if got := ctx.inheritBoundMedia("另一部片", true, []string{"fid_other"}, []string{"另一部片"},
		[]remoteFile{{Name: "other.mkv"}}); got != nil {
		t.Fatalf("多部合集子目录不应继承顶层绑定，实际: %+v", got)
	}

	// 3. 绑定电影但目录含多集剧集：类型冲突保护，返回 nil
	ctx.top, ctx.topFid = "Pegasus.2019", "fid_movie_top"
	if got := ctx.inheritBoundMedia("Pegasus.2019", false, []string{"fid_movie_top"}, []string{"Pegasus.2019"},
		[]remoteFile{{Name: "S01E01.mkv"}, {Name: "S01E02.mkv"}}); got != nil {
		t.Fatalf("电影绑定遇到多集剧集应放弃继承，实际: %+v", got)
	}

	// 4. 电影单文件正常继承
	m2 := ctx.inheritBoundMedia("Pegasus.2019", false, []string{"fid_movie_top"}, []string{"Pegasus.2019"},
		[]remoteFile{{Name: "Pegasus.2019.mkv"}})
	if m2 == nil || m2.TmdbID != 575219 || m2.MediaType != "movie" {
		t.Fatalf("电影应正常继承绑定，实际: %+v", m2)
	}
}

func TestBotSubmitAtPassesTmdbBinding(t *testing.T) {
	old := botSubmit
	var got ResourceItem
	botSubmit = func(_ *Handler, it ResourceItem, _ func(...string), _ bool) bool {
		got = it
		return true
	}
	t.Cleanup(func() { botSubmit = old })

	h := &Handler{}
	f := &botFlow{
		token: "tok",
		stage: "resource",
		media: wecomTmdbHit{ID: 575219, Type: "movie", Title: "飞驰人生", Year: "2019"},
		items: []ResourceItem{{Source: "gy", Action: "offline", Title: "Pegasus.2019", Relevant: true}},
	}
	h.botSubmitAt(f, 0, botNoIO, false)
	if got.tmdbID != 575219 || got.mediaType != "movie" {
		t.Fatalf("机器人提交应透传选中影片 TMDB 绑定，实际: tmdbID=%d mediaType=%q", got.tmdbID, got.mediaType)
	}
}
