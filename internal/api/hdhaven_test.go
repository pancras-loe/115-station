package api

import (
	"testing"

	"115-station/internal/model"
)

func TestHdhavenEpisodeMark(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"第1季 · 第1-16集", "S01E01-E16"},
		{"第2季 · 第6集", "S02E06"},
		{"S01-S02 · 共 22 集", "S01-S02"},
		{"第1季 · 全16集", "S01E01-E16"},
		{"第3季", "S03"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := hdhavenEpisodeMark(tc.in); got != tc.want {
			t.Errorf("hdhavenEpisodeMark(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseHdhavenListAndItemOf(t *testing.T) {
	raw := []byte(`{
		"success": true,
		"data": [
			{
				"slug": "754b87fa-35c9-48a3-b956-91dc4ce99792",
				"tmdb_id": "64840",
				"media_type": "tv",
				"title": "信号 (2016)",
				"pan_type": "115",
				"share_size": "120.29 GB",
				"episode_range": "第1季 · 第1-16集",
				"video_resolution": ["4K"],
				"source": ["WEB-DL"],
				"video_codec": ["HEVC"],
				"audio": ["AAC"],
				"subtitle_language": ["简中"],
				"unlock_points": 6,
				"hide_link": true,
				"is_unlocked": false,
				"validate_status": "valid",
				"created_at": "2026-10-01T08:00:00Z"
			},
			{
				"slug": "bad-slug",
				"pan_type": "115",
				"validate_status": "invalid"
			},
			{
				"slug": "ed2k-slug",
				"media_type": "tv",
				"title": "信号",
				"pan_type": "ed2k",
				"share_size": "18.82 GB",
				"unlock_points": 0,
				"hide_link": false,
				"validate_status": "valid"
			}
		]
	}`)
	list, err := parseHdhavenList(raw)
	if err != nil {
		t.Fatalf("parseHdhavenList: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d items, want 2", len(list))
	}
	it := hdhavenItemOf(list[0])
	if it.Source != "hdhaven" || it.Kind != "share115" || it.Action != "unlock" || !it.Tags.Zh || it.Owned {
		t.Fatalf("unexpected item[0]: %+v", it)
	}
	if it.Points == nil || *it.Points != 6 {
		t.Fatalf("unexpected points: %v", it.Points)
	}
	if it.Title != "[S01E01-E16] 信号 (2016) 4K WEB-DL HEVC AAC" {
		t.Fatalf("unexpected title: %q", it.Title)
	}
	it2 := hdhavenItemOf(list[1])
	if it2.Kind != "ed2k" || !it2.Owned {
		t.Fatalf("unexpected item[1]: %+v", it2)
	}
}

func TestParseHdhavenPreview(t *testing.T) {
	raw := []byte(`{"success":true,"data":{"files":[{"name":"Season 1/信号.2016.S01E01.2160p.mkv","size":9000000000},"信号.2016.S01E02.2160p.mkv"],"file_count":2}}`)
	entries, err := parseHdhavenPreview(raw)
	if err != nil {
		t.Fatalf("parseHdhavenPreview: %v", err)
	}
	if len(entries) != 2 || entries[0].Dir != "Season 1" || entries[0].Name != "信号.2016.S01E01.2160p.mkv" || entries[1].Name != "信号.2016.S01E02.2160p.mkv" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestParseHdhavenUnlock(t *testing.T) {
	u, err := parseHdhavenUnlock([]byte(`{"success":true,"data":{"url":"https://115cdn.com/s/sw3abc12345","access_code":"abcd","already_owned":false,"points_left":94}}`))
	if err != nil {
		t.Fatalf("parseHdhavenUnlock 115: %v", err)
	}
	if u.Share != "https://115cdn.com/s/sw3abc12345" || u.Code != "abcd" || u.Balance == nil || *u.Balance != 94 {
		t.Fatalf("unexpected 115 unlock: %+v", u)
	}

	u2, err := parseHdhavenUnlock([]byte(`{"success":true,"data":{"url":"ed2k://|file|a.mkv|1|h|/\ned2k://|file|b.mkv|2|h|/","already_owned":true}}`))
	if err != nil {
		t.Fatalf("parseHdhavenUnlock ed2k: %v", err)
	}
	if len(u2.Links) != 2 || !u2.Again {
		t.Fatalf("unexpected ed2k unlock: %+v", u2)
	}
}

func TestHdhavenCheckinText(t *testing.T) {
	got := hdhavenCheckinText([]byte(`{"success":true,"data":{"earned":5,"points":120,"checkin_streak":3}}`), -1)
	if got != "签到成功，获得 5 积分（连签 3 天），当前积分 120" {
		t.Fatalf("unexpected checkin text: %q", got)
	}
}

func TestHdhavenShareBodyAndURL(t *testing.T) {
	// 磁力跳过
	_, err := hdhavenShareBody(shareOutPayload{Offline: "magnet", URL: "magnet:?xt=urn:btih:abc"}, shareOutSiteCfg{})
	if err == nil {
		t.Fatalf("expected magnet skip error")
	}

	// 115 分享构造
	body, err := hdhavenShareBody(shareOutPayload{
		MediaType: "tv",
		TmdbID:    64840,
		Title:     "信号",
		ShareCode: "sw3abc",
		Code:      "1234",
		URL:       "https://115cdn.com/s/sw3abc?password=1234",
		SizeBytes: 10 << 30,
		Info:      ResourceInfo{Pix: "2160p", Type: "WEB-DL", VideoEncode: "H265", AudioEncode: "DDP5.1.Atmos"},
		HasSubs:   true,
		SubLangs:  []string{"简中"},
		Seasons:   []int{1},
		Episodes:  map[int][]int{1: {1, 2, 3}},
		Files:     []string{"S01E01.mkv", "S01E02.mkv", "S01E03.mkv"},
	}, shareOutSiteCfg{UnlockPoints: 2})
	if err != nil {
		t.Fatalf("hdhavenShareBody: %v", err)
	}
	if body["pan_type"] != "115" || body["episode_range"] != "第1季 · 第1-3集" || body["unlock_points"] != 2 {
		t.Fatalf("unexpected share body: %+v", body)
	}

	url := shareOutSiteURL(model.ShareOut{Site: shareOutSiteHdhaven, Status: shareOutStatusDone, Ref: "754b87fa-35c9-48a3-b956-91dc4ce99792"}, re0DefaultBase)
	if url != "https://hdhaven.com/resource/115/754b87fa35c948a3b95691dc4ce99792" {
		t.Fatalf("unexpected site url: %q", url)
	}
}
