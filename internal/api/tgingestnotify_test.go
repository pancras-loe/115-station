package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"115-station/internal/model"
	"testing"
)

// 验证路径编号确实能补出剧情和背景图，上传首图为约定横幅规格；
// Telegram 在此完全拦截，不向真实聊天发送测试消息。
func TestNotificationArtworkAndOverview(t *testing.T) {
	newTestDB(t, "notification_artwork.db")
	resetTmdbCaches()
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 780, 439)), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/movie/184125":
			io.WriteString(w, `{"id":184125,"title":"影片","overview":"完整剧情信息","backdrop_path":"/backdrop.jpg","release_date":"2013-01-01"}`)
		case "/t/p/w780/backdrop.jpg":
			w.Write(picture.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if err := model.DB.Create(&model.TmdbConfig{ApiKey: "test", ApiUrl: srv.URL, ImageApiUrl: srv.URL}).Error; err != nil {
		t.Fatal(err)
	}
	card := deleteCardOf("影片", "Movie", "/电影/影片 {tmdb=184125}/影片.mkv", nil)
	card.enrich()
	if card.Overview != "完整剧情信息" || card.Photo != srv.URL+"/t/p/w780/backdrop.jpg" {
		t.Fatalf("删除卡片素材未补齐: %+v", card)
	}
	media := tmdbMediaOf(card.Tmdb, false)
	if media == nil || media.Overview != card.Overview || media.BackdropPath != "/backdrop.jpg" {
		t.Fatalf("入库详情未补齐: %+v", media)
	}
	// 图片客户端克隆标准 Transport；在 Telegram 拦截前初始化，并隔离客户端缓存。
	imgClientMu.Lock()
	previousClients := imgClients
	imgClients = map[string]*http.Client{}
	imgClientMu.Unlock()
	imageClient := imgHTTPClient("")
	previous := http.DefaultTransport
	defer func() {
		http.DefaultTransport = previous
		imageClient.CloseIdleConnections()
		imgClientMu.Lock()
		imgClients = previousClients
		imgClientMu.Unlock()
	}()
	for _, rejected := range []bool{false, true} {
		t.Run(map[bool]string{false: "横图上传", true: "图片失败保留剧情和格式"}[rejected], func(t *testing.T) {
			photos, texts := 0, 0
			http.DefaultTransport = washTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.telegram.org" {
					return previous.RoundTrip(r)
				}
				status := http.StatusOK
				if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
					photos++
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Fatal(err)
					}
					defer r.MultipartForm.RemoveAll()
					f, _, err := r.FormFile("photo")
					if err != nil {
						t.Fatal(err)
					}
					defer f.Close()
					img, err := jpeg.DecodeConfig(f)
					if err != nil || img.Width != 431 || img.Height != 242 {
						t.Fatalf("横图规格错误: %+v %v", img, err)
					}
					if rejected {
						status = http.StatusBadRequest
					}
				} else {
					texts++
					if err := r.ParseForm(); err != nil {
						t.Fatal(err)
					}
					if r.Form.Get("parse_mode") != "HTML" || !strings.Contains(r.Form.Get("text"), "<b>剧情</b>: 完整剧情信息") {
						t.Fatal("文字回退丢失剧情或 HTML 格式")
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
			})
			if err := sendTelegramPhotoHTML(TGConfig{Token: "test", ChatID: "test"}, tgDeleteCaptionHTML(*card), card.Photo); err != nil {
				t.Fatal(err)
			}
			if photos != 1 || (rejected && texts != 1) || (!rejected && texts != 0) {
				t.Fatalf("发送次数错误: photo=%d text=%d", photos, texts)
			}
		})
	}
}

// TestTgIngestCaptionHTML VICETK 入库卡片（ETK 排版）渲染
func TestEmbyMissingTypeUsesSeriesEndpoint(t *testing.T) {
	newTestDB(t, "notification_missing_type.db")
	resetMediaNotifQueue(t)
	resetTmdbCaches()
	var imageData bytes.Buffer
	_ = jpeg.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 780, 439)), nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items":
			io.WriteString(w, `{"Items":[{"Id":"6127","Type":"Series","Name":"大时代","ProductionYear":1992,"ProviderIds":{"Tmdb":"20382"},"Genres":["剧情"]}]}`)
		case "/3/tv/20382":
			io.WriteString(w, `{"id":20382,"name":"大时代","origin_country":["HK"],"backdrop_path":"/backdrop.jpg"}`)
		case "/Items/6127/Images/Primary", "/Items/6127/Images/Backdrop/0":
			w.Write(imageData.Bytes())
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if err := model.DB.Create(&model.Setting{Key: "emby", Value: `{"server_url":"` + srv.URL + `","api_key":"test"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := model.DB.Create(&model.TmdbConfig{ApiKey: "test", ApiUrl: srv.URL, ImageApiUrl: srv.URL}).Error; err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: model.DB}
	h.queueEmbyAddedNotif(map[string]interface{}{"Item": map[string]interface{}{"Id": "6127", "Name": "大时代"}})
	got := mediaNotifSnapshot()
	if len(got) != 1 {
		t.Fatalf("cards: %v", got)
	}
	if got[0].Kind != "剧集" || len(got[0].Countries) != 1 || got[0].BackdropURL == "" {
		t.Fatalf("missing fields: %+v", got[0])
	}
	if s := tgIngestCaptionHTML(got[0]); !strings.Contains(s, "中国香港，剧集，剧情") {
		t.Fatal(s)
	}
}

func TestRealSeriesNotificationFixture(t *testing.T) {
	dir := os.Getenv("NOTIF_FIXTURE_DIR")
	if dir == "" {
		t.Skip("optional real fixture")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "dashidai-fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Item map[string]any
		TMDB map[string]any
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	newTestDB(t, "real_notification.db")
	resetMediaNotifQueue(t)
	resetTmdbCaches()
	photo, err := os.ReadFile(filepath.Join(dir, "dashidai-backdrop.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	// 强制走真实 Emby Backdrop 回退，不向 Telegram 发请求。
	fixture.TMDB["backdrop_path"] = ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items":
			json.NewEncoder(w).Encode(map[string]any{"Items": []any{fixture.Item}})
		case "/3/tv/20382":
			json.NewEncoder(w).Encode(fixture.TMDB)
		case "/Items/6127/Images/Backdrop/0", "/Items/6127/Images/Primary":
			w.Write(photo)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	model.DB.Create(&model.Setting{Key: "emby", Value: `{"server_url":"` + srv.URL + `","api_key":"test"}`})
	model.DB.Create(&model.TmdbConfig{ApiKey: "test", ApiUrl: srv.URL, ImageApiUrl: srv.URL})
	h := &Handler{DB: model.DB}
	h.queueEmbyAddedNotif(map[string]interface{}{"Item": map[string]interface{}{"Id": "6127", "Name": "大时代"}})
	cards := mediaNotifSnapshot()
	if len(cards) != 1 {
		t.Fatalf("cards=%d", len(cards))
	}
	caption := tgIngestCaptionHTML(cards[0])
	if !strings.Contains(caption, "中国香港，剧集，剧情") {
		t.Fatal(caption)
	}
	card := scaleToTelegramCard(photo)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(card))
	if err != nil || cfg.Width != 431 || cfg.Height != 242 {
		t.Fatalf("%+v %v", cfg, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dashidai-card.jpg"), card, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dashidai-caption.txt"), []byte(caption), 0644); err != nil {
		t.Fatal(err)
	}
	t.Log("Real fixture verified: 431x242; 中国香港，剧集，剧情; Telegram requests=0")
}

func TestTelegramCardContainsEntireImage(t *testing.T) {
	for _, size := range []image.Point{{300, 450}, {900, 200}} {
		src := image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
		draw.Draw(src, src.Bounds(), image.NewUniform(color.RGBA{R: 240, A: 255}), image.Point{}, draw.Src)
		// Wide edge bands must survive; a cover crop loses these markers.
		green := image.NewUniform(color.RGBA{G: 240, A: 255})
		for _, edge := range []image.Rectangle{
			image.Rect(0, 0, size.X, size.Y/8), image.Rect(0, size.Y*7/8, size.X, size.Y),
			image.Rect(0, 0, size.X/8, size.Y), image.Rect(size.X*7/8, 0, size.X, size.Y),
		} {
			draw.Draw(src, edge, green, image.Point{}, draw.Src)
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, src); err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(bytes.NewReader(scaleToTelegramCard(buf.Bytes())))
		if err != nil {
			t.Fatal(err)
		}
		var points []image.Point
		if size.Y > size.X {
			points = []image.Point{{215, 8}, {215, 233}, {141, 121}, {289, 121}}
		} else {
			points = []image.Point{{8, 121}, {422, 121}, {215, 78}, {215, 164}}
		}
		for _, p := range points {
			r, g, _, _ := img.At(p.X, p.Y).RGBA()
			if g < 40000 || g < r*2 {
				t.Fatalf("%v edge lost at %v: r=%d g=%d", size, p, r, g)
			}
		}
		r, g, b, _ := img.At(0, 0).RGBA()
		if r+g+b > 3000 {
			t.Fatalf("%v missing letterbox", size)
		}
	}
}

func TestOrganizeNotificationIncludesMediaTypes(t *testing.T) {
	newTestDB(t, "organize_notification_types.db")
	resetMediaNotifQueue(t)
	m := &TmdbMedia{Title: "测试剧", MediaType: "tv", OrigCountry: []string{"HK"}, GenreIDs: []int{18, 35}}
	notifyMediaStoredFull(m, "电视剧", nil, "", 1, 0)
	cards := mediaNotifSnapshot()
	if len(cards) != 1 {
		t.Fatalf("cards=%d", len(cards))
	}
	if caption := tgIngestCaptionHTML(cards[0]); !strings.Contains(caption, "中国香港，剧集，剧情、喜剧") {
		t.Fatal(caption)
	}
	movie := mediaNotifEntry{Title: "测试电影", Kind: "电影", orgMedia: &TmdbMedia{ProdCountry: []string{"US"}, GenreIDs: []int{28}}}
	if caption := tgIngestCaptionHTML(movie); !strings.Contains(caption, "美国，电影，动作") {
		t.Fatal(caption)
	}
}

func TestSeriesInfoPreservesCountriesAndLandscape(t *testing.T) {
	e := mediaNotifEntry{Title: "大时代", Kind: "剧集"}
	e.mergeSeriesInfo(mediaNotifEntry{Countries: []string{"中国香港"}, Genres: []string{"剧情"}})
	if caption := tgIngestCaptionHTML(e); !strings.Contains(caption, "中国香港，剧集，剧情") {
		t.Fatal(caption)
	}
	var portrait bytes.Buffer
	if err := jpeg.Encode(&portrait, image.NewRGBA(image.Rect(0, 0, 300, 450)), nil); err != nil {
		t.Fatal(err)
	}
	card := scaleToTelegramCard(portrait.Bytes())
	cfg, _, err := image.DecodeConfig(bytes.NewReader(card))
	if err != nil || cfg.Width != 431 || cfg.Height != 242 {
		t.Fatalf("card size: %+v %v", cfg, err)
	}
}

func TestTgIngestCaptionHTML(t *testing.T) {
	e := mediaNotifEntry{
		Title: "测试影片", Year: "2025", Kind: "剧集",
		Episodes: "E01-E12（全）",
		Overview: strings.Repeat("剧情内容", 60),
	}
	s := tgIngestCaptionHTML(e)
	// 第 1 行：📺 图标 + 粗体标题 + 入库成功
	if !strings.Contains(s, "📺 <b>测试影片（2025） ✨ 入库成功</b>") {
		t.Fatalf("标题行: %q", s)
	}
	// 集数行（🎞️ + code 等宽，ETK 形态 S01E01-E12）
	if !strings.Contains(s, "🎞️ <b>集数</b>: <code>S01E01-E12</code>") {
		t.Fatalf("集数行: %q", s)
	}
	// 时间行（⏰ + code）
	if !strings.Contains(s, "⏰ <b>时间</b>: <code>2026/") {
		t.Fatalf("时间行: %q", s)
	}
	// 剧情行（📝，200 rune 截断）
	if !strings.Contains(s, "📝 <b>剧情</b>: ") {
		t.Fatalf("剧情行: %q", s)
	}
	idx := strings.Index(s, "📝 <b>剧情</b>: ")
	if n := len([]rune(s[idx+len("📝 <b>剧情</b>: "):])); n > 200 {
		t.Fatalf("剧情未截断: %d", n)
	}
	// 电影：无集数行、🎬 图标
	e2 := mediaNotifEntry{Title: "电影X", Year: "1999", Kind: "电影", Overview: "剧情"}
	s2 := tgIngestCaptionHTML(e2)
	if strings.Contains(s2, "集数") || !strings.Contains(s2, "🎬") {
		t.Fatalf("电影形态: %q", s2)
	}
	// 多季形态 S01-S05
	e3 := mediaNotifEntry{Title: "多季剧", Year: "2020", Kind: "剧集"}
	s3 := tgIngestCaptionHTML(e3)
	if !strings.Contains(s3, "S01") {
		t.Fatalf("多季默认行: %q", s3)
	}
}

// TestTgIngestCaptionActorsGenres 用户 2026-12-05 要求：片名 / 入库状态 / 时间 / 主演 / 类型 / 剧情
func TestTgIngestCaptionActorsGenres(t *testing.T) {
	e := mediaNotifEntry{
		Title: "国际机场", Year: "1970", Kind: "电影",
		Actors:   []string{"伯顿·兰开斯特", "达娜·温特", "迪恩·马丁", "第四位不该出现"},
		Genres:   []string{"剧情", "惊悚", "动作"},
		Overview: "机场危机",
	}
	s := tgIngestCaptionHTML(e)
	if !strings.Contains(s, "🌟 <b>主演</b>: 伯顿·兰开斯特 / 达娜·温特 / 迪恩·马丁") {
		t.Fatalf("主演行: %q", s)
	}
	if strings.Contains(s, "第四位不该出现") {
		t.Fatalf("主演应只取前 3 位: %q", s)
	}
	if !strings.Contains(s, "🏷 <b>类型</b>: 电影，剧情 / 惊悚 / 动作") {
		t.Fatalf("类型行: %q", s)
	}
	// 顺序：时间 → 主演 → 类型 → 剧情
	iTime := strings.Index(s, "⏰ <b>时间</b>")
	iAct := strings.Index(s, "🌟 <b>主演</b>")
	iGen := strings.Index(s, "🏷 <b>类型</b>")
	iOv := strings.Index(s, "📝 <b>剧情</b>")
	if !(iTime < iAct && iAct < iGen && iGen < iOv) {
		t.Fatalf("行序不对（时间→主演→类型→剧情）: %q", s)
	}
	// 类型与剧情之间空一行（用户 2026-12-05 要求）
	if !strings.Contains(s, "\n\n📝 <b>剧情</b>") {
		t.Fatalf("剧情前应有一个空行: %q", s)
	}
	// 类型缺失时退回二级分类
	e2 := mediaNotifEntry{Title: "X", Kind: "电影", Category: "动作-惊险"}
	if s2 := tgIngestCaptionHTML(e2); !strings.Contains(s2, "🏷 <b>类型</b>: 电影，动作-惊险") {
		t.Fatalf("分类兜底: %q", s2)
	}
}
