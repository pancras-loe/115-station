package api

import (
	"fmt"
	"log"
 "os"
 "path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ---- Emby 删除通知：一次删除一条消息 ----
//
// 在 Emby 里删一部片，此前会收到三条消息（2026-09-30 现场）：
// 「🗑️ Emby 删除 欢乐好声音」、深删完成的「🗑️ 深度删除 …strm」，
// 以及 Emby 刷新时收掉空片目推回来的「🗑️ Emby 删除 欢乐好声音.2016.{tmdbid=…}」（Folder）。
// 装了神医助手还会多一对 deep.delete / library.deleted。现在：
//   - Folder 一类的目录条目不推（embyDeleteKind），那是 Emby 在收拾空目录，不是用户删了什么；
//   - 同一条目的几条事件按条目 id 聚成一份，等它们的深删都跑完再发**一条**，
//     深删结果（删了几个网盘文件 / 被拦下的原因 / 失败）写进同一条消息里。
//
// 代价是开着深删时通知要等深删跑完才发（深删要排 taskMu，整理占着锁时会晚一些），
// 换来的是消息里直接写清网盘那边动没动。

// embyDelGrace 最后一条事件的深删跑完后再等一会儿才发：
// deep.delete 与 library.deleted 到达只差几毫秒但顺序不保证，
// 深删开关关着时第一条可能在第二条到之前就处理完了
var embyDelGrace = 3 * time.Second
var embySeriesDelGrace = 15 * time.Second
var embyDelCardSend = notifyDeleteCard

// 同一条目的事件在这段时间内都算同一次删除（原 embyDeleteDuplicate 的窗口）
const embyDelWindow = 2 * time.Minute

// embyDelSend 可替换，测试里收消息用。
// VICETK（2026-12-05 用户要求）：删除通知标题后带「删除成功」状态词——
// 纯文本进多渠道（企微/飞书安全）；TG 渠道在发送层转成 <i>斜体</i>（无粗体）
var embyDelSend = func(title, content string) {
	go NotifyMessage(kindDelete, title+"：删除成功", content)
}

type embyDelNotice struct {
	title   string // 空 = 不推这次删除本身（本站自产的回声），只在深删被拦下 / 失败时单报
	content string
	card    *deleteCard // 非空 = TG 走图片卡片（入库卡片同版式），其余渠道仍发 title+content
	pending int
	sent    bool
	out     deepDelOutcome
	timer   *time.Timer
	at      time.Time
}

var (
	embyDelMu      sync.Mutex
	embyDelNotices = map[string]*embyDelNotice{}
)

// embyDeleteKind Emby 条目类型 → 通知里的叫法。ok=false 的是目录条目，不推通知。
// 类型为空（Jellyfin 等载荷不带 Item.Type）照常推，只是不标类型
func embyDeleteKind(itemType string) (label string, ok bool) {
	switch itemType {
	case "Folder", "CollectionFolder", "AggregateFolder", "UserRootFolder":
		return "", false
	case "Movie":
		return "电影", true
	case "Series":
		return "剧集", true
	case "Season":
		return "季", true
	case "Episode":
		return "单集", true
	case "Video":
		return "视频", true
	case "BoxSet":
		return "合集", true
	}
	return itemType, true
}

func embyDeleteTitle(label string) string {
	if label == "" {
		return "🗑️ Emby 删除"
	}
	return "🗑️ Emby 删除 · " + label
}

// panDeleteTitle 网盘上删了、Emby 跟着删掉的条目：标题写「网盘删除」，免得读成有人在 Emby 里删的
func panDeleteTitle(label string) string {
	if label == "" {
		return "🗑️ 网盘删除"
	}
	return "🗑️ 网盘删除 · " + label
}

// panDeleteNoticeMax 网盘删除通知里最多列几项
const panDeleteNoticeMax = 5

// panDeleteNoteText 网盘删除通知 / 卡片里的那句说明
const panDeleteNoteText = "115 网盘上已删除或移出媒体库，增量同步已清理本地 STRM"

// panDeleteNotice 网盘删除的通知标题与正文。paths 是这条事件认领的网盘删除路径（takeEmbyPanDeleted）：
// 就是条目自己时照条目类型写；是剧集 / 季下面的几集时（Emby 只推了一条 Series 事件），
// 标题按「单集」写、正文列出删了哪几集 —— 写成「网盘删除 · 剧集」会被读成整部剧没了
func panDeleteNotice(label, content, itemPath string, paths []string) (string, string) {
	self := embyDelKey(itemPath)
	var names []string
	files := true
	for _, p := range paths {
		if p == self {
			continue
		}
		base := p[strings.LastIndex(p, "/")+1:]
		if !strings.HasSuffix(strings.ToLower(base), ".strm") {
			files = false
		}
		names = append(names, strings.TrimSuffix(base, filepath.Ext(base)))
	}
	if len(names) == 0 {
		return panDeleteTitle(label), content + "\n" + panDeleteNoteText
	}
	if files {
		label = "单集"
	}
	lines := []string{fmt.Sprintf("%s · 删除 %d 项", content, len(names))}
	for i, n := range names {
		if i >= panDeleteNoticeMax {
			lines = append(lines, fmt.Sprintf("…另有 %d 项", len(names)-panDeleteNoticeMax))
			break
		}
		lines = append(lines, "- "+n)
	}
	lines = append(lines, panDeleteNoteText)
	return panDeleteTitle(label), strings.Join(lines, "\n")
}

// embyDeleteContent 删除通知正文：条目名，带上年份（名字里没有时）
func embyDeleteContent(payload map[string]interface{}, itemName, event string) string {
	content := itemName
	if content == "" {
		content = event
	}
	item, _ := payload["Item"].(map[string]interface{})
	if y, ok := item["ProductionYear"].(float64); ok && y > 0 {
		if ys := fmt.Sprintf("%d", int(y)); !strings.Contains(content, ys) {
			content += " (" + ys + ")"
		}
	}
	return content
}

// trackEmbyDelete 登记一条删除事件并跑它的深删（run），同一 key 的事件合成一条通知。
// title 为空表示这次删除本身不推通知。key 为空（拿不到条目 id 与路径）时单独成一份，
// 宁可重复通知，也不要把两次真实删除吃掉一次
// 日志仅显示片库内路径，不影响删除目标、去重键或实际磁盘操作。
func deleteLogRelativePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	for _, category := range []string{"电影", "剧集", "电视剧", "动漫", "纪录片", "综艺"} {
		if i := strings.Index(p, "/"+category+"/"); i >= 0 {
			return p[i+1:]
		}
	}
	return baseNameOfPath(p)
}

func embyDeleteNoticeKey(path, id string) string {
	if key := embyDelKey(path); key != "" {
		return "path:" + key
	}
	return id
}

func trackEmbyDelete(key, title, content string, run func() deepDelOutcome) {
	trackEmbyDeleteCard(key, title, content, nil, run)
}

// trackEmbyDeleteCard 同上，但带卡片素材：TG 收到的是图片 + HTML 排版，
// 其它渠道还是纯文本 title+content（卡片只影响 TG）
func trackEmbyDeleteCard(key, title, content string, card *deleteCard, run func() deepDelOutcome) {
	grace := embyDelGrace
	if card != nil && card.Kind == "剧集" && card.Root != "" {
		key = "tv:" + embyDelKey(card.Root)
		grace = embySeriesDelGrace
	}
	embyDelMu.Lock()
	now := time.Now()
	for k, n := range embyDelNotices {
		if n.sent && now.Sub(n.at) > embyDelWindow {
			delete(embyDelNotices, k)
		}
	}
	n := embyDelNotices[key]
    // 网盘整目录删除与影片文件删除来自同一次操作，Folder与Movie的路径不同。
    // 仅在网盘目录通知与其直属电影之间建立别名，不合并两个不同媒体文件。
    if n==nil&&card!=nil&&strings.HasPrefix(key,"path:") {
        current:=strings.TrimPrefix(key,"path:")
        for otherKey,other:=range embyDelNotices{
            if other.card==nil||!strings.HasPrefix(otherKey,"path:")||now.Sub(other.at)>embyDelWindow{continue}
            otherPath:=strings.TrimPrefix(otherKey,"path:")
            directoryFirst:=other.card.Note==panDeleteNoteText&&other.card.DirectoryEvent&&card.Kind=="电影"&&path.Dir(current)==otherPath
            movieFirst:=card.Note==panDeleteNoteText&&card.DirectoryEvent&&other.card.Kind=="电影"&&path.Dir(otherPath)==current
            if directoryFirst||movieFirst{n=other;embyDelNotices[key]=n;break}
        }
    }
    if n!=nil&&!n.sent&&n.card!=nil&&n.card.DirectoryEvent&&card!=nil&&card.Kind=="电影"&&!card.DirectoryEvent {card.Note=n.card.Note;n.card=card}
    if n!=nil&&!n.sent&&card!=nil&&card.Note==panDeleteNoteText {
        if card.DirectoryEvent {n.title=title}
        if n.card!=nil{n.card.Note=panDeleteNoteText}else{n.card=card}
    }
	newEpisodes := false
	// 已发送的整剧删除覆盖其下所有季集；迟到的子项即使没有登记过集号，
	// 在去重窗口内仍属于整剧回声。部分集删除才按新集号开启下一批。
	if n != nil && n.sent && card != nil && card.Kind == "剧集" && n.card != nil && !n.card.WholeSeries {
		for season, eps := range card.Seasons {
			for _, ep := range eps {
				found := false
				for _, old := range n.card.Seasons[season] {
					if old == ep {
						found = true
						break
					}
				}
				if !found {
					newEpisodes = true
				}
			}
		}
	}
	if n == nil || newEpisodes || (n.sent && now.Sub(n.at) > embyDelWindow) {
		n = &embyDelNotice{title: title, content: content, card: card, at: now}
		if key != "" {
			embyDelNotices[key] = n
		}
	} else if n.title == "" && title != "" {
		n.title, n.content, n.card = title, content, card
	} else if n.card == nil && card != nil {
		// 先到的那条没素材（自产回声），后到的带条目信息就补上
		n.card = card
	}
	if !n.sent && n.card != nil && card != nil && n.card != card && card.Kind == "剧集" {
		if n.card.Seasons == nil {
			n.card.Seasons = seriesEpisodes{}
		}
		n.card.Seasons.merge(0, nil, card.Seasons)
		n.card.WholeSeries = n.card.WholeSeries || card.WholeSeries
		if n.card.Note == "" {
			n.card.Note = card.Note
		}
	}
	late := n.sent
	n.pending++
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	embyDelMu.Unlock()

	go func() {
		out := run()
		embyDelMu.Lock()
		defer embyDelMu.Unlock()
		n.pending--
		if late {
			// 消息已经发出去了：同一次删除的迟到事件，深删结果只留日志与深删记录
			if out.Res.Fids > 0 || out.Rejected != "" || out.Err != "" {
				log.Printf("[Emby Webhook] ○ 删除通知已发出，迟到事件的深删结果未并入通知（见深度删除记录）")
			}
			return
		}
		n.out = mergeDeepDelOutcome(n.out, out)
		if n.pending == 0 {
			n.timer = time.AfterFunc(grace, func() { flushEmbyDelete(n) })
		}
	}()
}

func flushEmbyDelete(n *embyDelNotice) {
	embyDelMu.Lock()
	if n.pending > 0 || n.sent {
		embyDelMu.Unlock()
		return
	}
	n.sent, n.at = true, time.Now()
	title, content, out, card := n.title, n.content, n.out, n.card
	embyDelMu.Unlock()

    if title!=""&&card!=nil&&card.LocalDeletePath!=""{if err:=verifyDeleteNotification(*card);err!=nil{log.Printf("[通知] 删除未完成：%v",err);go NotifyMessage(kindDelete,"本地删除未完成",content+"\n"+err.Error());return}}
	lines := deepDelOutcomeLines(out)
	if title == "" {
		// 自产删除的回声不报，但深删在这上面被拦下 / 失败还是要让用户知道
		if len(lines) == 0 || (out.Rejected == "" && out.Err == "") {
			return
		}
		title = "🗑️ 深度删除"
		card = nil // 没有片名可上卡片，退回纯文本
	}
	if len(lines) > 0 {
		if content != "" {
			content += "\n"
		}
		content += strings.Join(lines, "\n")
	}
	if card != nil {
		c := *card
		c.Extras = append(c.Extras, lines...)
		go embyDelCardSend(c, title, content)
		return
	}
	embyDelSend(title, content)
}

func verifyLocalDeleteGone(root,local string)error{
 root=filepath.Clean(root);local=filepath.Clean(local);rel,e:=filepath.Rel(root,local)
 if e!=nil||rel=="."||rel==".."||strings.HasPrefix(rel,".."+string(filepath.Separator)){return fmt.Errorf("无法确认删除路径位于本地媒体库内: %s",local)}
 if _,e=os.Lstat(local);os.IsNotExist(e){return nil}else if e!=nil{return fmt.Errorf("本地删除状态无法核实: %s: %v",local,e)}
 return fmt.Errorf("本地同步尚未完成，路径仍存在: %s（可能含STRM、NFO或图片）",local)
}

func mergeDeepDelOutcome(a, b deepDelOutcome) deepDelOutcome {
	a.Res.Videos += b.Res.Videos
	a.Res.Assets += b.Res.Assets
	a.Res.Fids += b.Res.Fids
	a.Res.PanDirs += b.Res.PanDirs
	if a.Rejected == "" {
		a.Rejected = b.Rejected
	}
	if a.Err == "" {
		a.Err = b.Err
	}
	return a
}

// deepDelOutcomeLines 深删结果在通知里的几行；深删没动任何东西时为空
func deepDelOutcomeLines(out deepDelOutcome) []string {
	var lines []string
	if out.Res.Fids > 0 {
		s := fmt.Sprintf("已联动删除网盘源文件 %d 个（视频 %d / 附属 %d）", out.Res.Fids, out.Res.Videos, out.Res.Assets)
		if out.Res.PanDirs > 0 {
			s += fmt.Sprintf("，空目录 %d 个", out.Res.PanDirs)
		}
		lines = append(lines, s, "文件在 115 回收站里，可还原")
	}
	if out.Err != "" {
		lines = append(lines, "✗ 联动删除网盘文件失败："+out.Err)
	}
	if out.Rejected != "" {
		lines = append(lines, "⚠️ 网盘文件没有联动删除，已被拦下："+out.Rejected)
	}
	return lines
}
