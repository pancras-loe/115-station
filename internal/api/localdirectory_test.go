package api

import (
	"115-station/internal/model"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalDirectoryExternalSTRMScan(t *testing.T) {
	newTestDB(t, "external-local.db")
	root := t.TempDir()
	dir := filepath.Join(root, "黑寡妇(2021){tmdb=497698}")
	if e := os.Mkdir(dir, 0755); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(dir, "黑寡妇.strm")
	if e := os.WriteFile(p, []byte("http://localhost:9527/d/example.mkv"), 0644); e != nil {
		t.Fatal(e)
	}
	lib := model.Library{Name: "外部", Local: "external", Kind: "local", SyncMode: "local", LocalPaths: root}
	model.DB.Create(&lib)
	forgetLibraries()
	a, o, e := vicetkScanLocalLib(lib)
	if e != nil || a != 1 || o != 0 {
		t.Fatal(a, o, e)
	}
	var row model.SyncedFile
	model.DB.First(&row)
	if resolveLocalMediaPath(mediaRoot(), row.RelPath) != p {
		t.Fatal("多根路径映射错误", row.RelPath)
	}
	layout := loadLibCategoryLayout()
	keys, outside := syncScrapeKeys(layout, []string{row.RelPath})
	if outside != 0 || len(keys) != 1 {
		t.Fatal("第三方片目聚合失败", keys, outside)
	}
	titles := aggregateLedgerTitles(layout, []model.SyncedFile{row})
	eTitle := titles[keys[0]]
	if eTitle == nil || eTitle.TmdbID != 497698 {
		t.Fatal("目录TMDB编号未解析", eTitle)
	}
	target, e := ledgerScrapeTitle(nil, eTitle, mediaRoot(), "", nil, true)
	if e != nil || target.Dir.Local != dir || len(target.Videos) != 1 {
		t.Fatal("刮削落点错误", target, e)
	}
	writer := newFileScrapeWriter(nil, false, false)
	writer.localRoot = mediaRoot()
	_, e = writer.put(target.Videos[0].Dir, "黑寡妇.nfo", []byte("<movie><title>黑寡妇</title></movie>"))
	if e != nil {
		t.Fatal(e)
	}
    if key:=localEmbyTitleKey(p,mediaRoot(),titles);key!=keys[0]{t.Fatal("海报墙外部路径回查错误",key)}
	if _, e = os.Stat(filepath.Join(dir, "黑寡妇.nfo")); e != nil {
		t.Fatal("NFO未写到外部目录", e)
	}
	if e := os.Remove(p); e != nil {
		t.Fatal(e)
	}
	_, o, e = vicetkScanLocalLib(lib)
	if e != nil || o != 1 {
		t.Fatal("删除未同步", o, e)
	}
	if e := os.WriteFile(p, []byte("http://localhost:9527/d/example.mkv"), 0644); e != nil {
		t.Fatal(e)
	}
	_, _, e = vicetkScanLocalLib(lib)
	model.DB.First(&row)
	if e != nil || row.OrphanAt != nil {
		t.Fatal("恢复未清除失效标记")
	}
}
func TestLocalDirectoryMixedMedia(t *testing.T){
 newTestDB(t,"mixed-local.db");root:=t.TempDir();dir:=filepath.Join(root,"影片(2021){tmdb=497698}");os.Mkdir(dir,0755)
 for _,name:=range []string{"影片.strm","影片-4K.mkv","影片-1080P.mp4"}{data:=[]byte("local-video");if filepath.Ext(name)==".strm"{data=[]byte("https://example.invalid/video.mkv")};os.WriteFile(filepath.Join(dir,name),data,0644)}
 lib:=model.Library{Name:"混合库",Local:"mixed",Kind:"local",SyncMode:"local",LocalPaths:root};model.DB.Create(&lib);forgetLibraries();a,_,e:=vicetkScanLocalLib(lib);if e!=nil||a!=3{t.Fatal("混合媒体未全部入账",a,e)}
 var rows []model.SyncedFile;model.DB.Find(&rows);titles:=aggregateLedgerTitles(loadLibCategoryLayout(),rows);for _,title:=range titles{target,e:=ledgerScrapeTitle(nil,title,mediaRoot(),"",nil,true);if e!=nil||len(target.Videos)!=3{t.Fatal("混合版本刮削未覆盖",len(target.Videos),e)}}
}
func TestLocalDirectoryManualOnlyQueue(t *testing.T){
 newTestDB(t,"local-manual-queue.db");root:=t.TempDir();dir:=filepath.Join(root,"影片(2021){tmdb=497698}");os.Mkdir(dir,0755);os.WriteFile(filepath.Join(dir,"影片.strm"),[]byte("http://127.0.0.1:9527/d/test.mkv"),0644)
 lib:=model.Library{Name:"手动本地",Local:"local-manual",Kind:"local",SyncMode:"local",LocalPaths:root,Scrape:"manual"};model.DB.Create(&lib);forgetLibraries();h:=&Handler{DB:model.DB};h.syncLocalDirectoryLibrariesMode(true);var n int64;model.DB.Model(&model.SyncedFile{}).Count(&n);if n!=0{t.Fatal("手动库不得被实时扫描")};h.syncLocalDirectoryLibraries();var jobs []model.TaskJob;model.DB.Where("source = ?","local").Find(&jobs);if len(jobs)!=1{t.Fatal("手动增量必须提交本地刮削任务",len(jobs))};p:=decodeJobParams(&jobs[0]);if p.Local==nil||len(p.Local.Keys)!=1||!p.Local.Scrape.Probe||p.Local.Scrape.Upload{t.Fatal("第三方STRM必须本地刮削并启用探测")}
}
func TestLocalDirectoryModeAndValidation(t *testing.T) {
 newTestDB(t,"local-validation.db")
	root := t.TempDir()
	mode := "local"
	req := mediaLibReq{Name: "本地电影", SyncMode: &mode, LocalPaths: filepath.Join(root, "电影") + "\n" + filepath.Join(root, "剧集"), Scrape: "auto"}
	var lib model.Library
	req.applyTo(&lib)
	if !vicetkIsLocalLib(lib) || lib.SyncMode != "local" {
		t.Fatal("本地模式必须同步设置库类型")
	}
	if e := validateLocalDirectoryLibrary(lib); e != nil {
		t.Fatal(e)
	}
	next := lib
	next.Kind = "strm"
	next.SyncMode = "dual"
	if checkMediaLibChange(&lib, next, nil) == nil {
		t.Fatal("不允许跨模式")
	}
	lib.LocalPaths = filepath.Join(root, "电影") + "\n" + filepath.Join(root, "电影", "子目录")
	if validateLocalDirectoryLibrary(lib) == nil {
		t.Fatal("不允许重叠根目录")
	}
	if !localDirectoryExtension(model.Library{}, "外部STRM.STRM") {
		t.Fatal("预设包括STRM并忽略大小写")
	}
}
