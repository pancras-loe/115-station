package api

import (
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"
)

// ==================== 「目录里什么都没有」的等待 ====================
//
// 2026-12-05 现场：用户在网盘「中文电视剧/大陆TV」下复制了一整部《异人之下》，
// 增量同步只回了一行「回退遍历 1 个目录：[深] …异人之下(2023){tmdb=225941} ←
// copy_folder/异人之下(2023){tmdb=225941}」「扫到视频 0 个｜列目录 1 次，耗时 1s」，
// 随后事件被标成 applied、游标推进 —— 这部 40 集再也补不回来了。
//
// 原因：115 的目录类事件（copy_folder / 整目录转存）**早于内容落地**。
// 事件到达时目标目录刚建出来、复制还在排队，深遍历自然一个视频都扫不到。
// 旧代码把「0 个视频」当成「这个目录处理完了」，于是消费掉事件。
//
// 这里补一条规则：深遍历一个目录、只列了它自己一次（pages==1，说明没有子目录可下钻）、
// 一个视频/附属都没扫到 —— 判为「还没落地」，**本轮不消费事件**（下轮原样重来）。
// 等待有上限（incrEmptyWaitMax）：真是一个空目录也不会把整批事件永久钉死，
// 超时后按空目录处理，并自动补一个「同步这个目录」的任务兜底。

const (
	// incrEmptyWaitMax 一个深遍历目标最多等多久。
	// 复制/转存的落地时间与文件量成正比：实测整部剧（40 个视频）约两分钟，
	// 15 分钟足够覆盖慢速转存，又不至于让一个真的空目录把队列钉太久
	incrEmptyWaitMax = 15 * time.Minute
	// incrEmptySinceKey 等待表：cid → 第一次扫到空目录的时间戳（unix 秒）
	incrEmptySinceKey = "incr-empty-since"
)

// emptyDirSuspicious 这次遍历算不算「目录里什么都没有」。
//
// 只对深目标成立：浅目标（文件级事件）本来就只列一层，父目录完全可能只有字幕，
// 拿它当可疑会把正常轮次拖进等待。
//
// pages == 1 是这条判断的关键：walkDir 每列一次目录 pages+1，
// 所以 1 表示只列了目标目录自己、里面连子目录都没有 —— 这才是「空」。
// 有子目录的话一定会再列一次（pages>=2），那种目录里的内容由子目录负责，
// 不该在这里等。写成 == 而不是 <= 也让测试桩（不计数，pages 恒 0）不会误触发
func emptyDirSuspicious(deep bool, videos, assets, pages int) bool {
	return deep && videos == 0 && assets == 0 && pages == 1
}

// emptyWaitLoad 读等待表。顺手剪掉过期的：等满就认命，留一天毫无意义
func emptyWaitLoad(d incrDeps) map[string]int64 {
	out := map[string]int64{}
	raw := strings.TrimSpace(d.setting(incrEmptySinceKey))
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]int64{}
	}
	cut := time.Now().Add(-24 * time.Hour).Unix()
	for cid, ts := range out {
		if ts < cut {
			delete(out, cid)
		}
	}
	return out
}

func emptyWaitSave(d incrDeps, m map[string]int64) {
	if len(m) == 0 {
		d.saveSetting(incrEmptySinceKey, "")
		return
	}
	if b, err := json.Marshal(m); err == nil {
		d.saveSetting(incrEmptySinceKey, string(b))
	}
}

// waitEmptyDir 记一次「扫到空目录」，返回 (是否继续等, 已等时长)。
//
// 第一次扫到就把起点记下来（本轮继续等）；之后每轮都按起点算，
// 满 incrEmptyWaitMax 才返回 false —— 调用方据此决定「认命」还是「再等一轮」。
// 起点落库而不是放内存：一轮增量可能被让路、可能被重启打断，
// 只记在内存里的话每次重启都重新等 15 分钟，等于永远等不到头
func waitEmptyDir(d incrDeps, cid string) (bool, time.Duration) {
	m := emptyWaitLoad(d)
	now := time.Now()
	since, ok := m[cid]
	if !ok || since <= 0 {
		m[cid] = now.Unix()
		emptyWaitSave(d, m)
		return true, 0
	}
	waited := now.Sub(time.Unix(since, 0))
	if waited < incrEmptyWaitMax {
		return true, waited
	}
	delete(m, cid)
	emptyWaitSave(d, m)
	return false, waited
}

// clearEmptyWait 这个目录这次扫到内容了：把等待状态清掉，
// 否则它下次再空的时候会从旧的起点算，一上来就判超时
func clearEmptyWait(d incrDeps, cid string) {
	m := emptyWaitLoad(d)
	if _, ok := m[cid]; !ok {
		return
	}
	delete(m, cid)
	emptyWaitSave(d, m)
}

// dirSyncEnqueuer 等够了还是空的时候，补一个「同步这个目录」的任务。
//
// 那条 copy_folder 事件一旦消费掉就不会再来第二次；如果内容在我们认命之后才落地，
// 就没有任何人会去捡它。排一个目录同步（与用户手动点「同步 STRM」同一个执行体）
// 是唯一能自愈的兜底。做成接口是因为它只可能由 realIncrDeps 实现 ——
// 测试桩不实现，这条路径就自然跳过
type dirSyncEnqueuer interface {
	enqueueDirSync(cid, name string) error
}

func (d *realIncrDeps) enqueueDirSync(cid, name string) error {
	if d.h == nil || d.h.DB == nil {
		return errors.New("没有可用的任务队列")
	}
	if d.acct != acctMain {
		return errors.New("只有主号能按目录补同步")
	}
	_, err := enqueueJob(d.h.DB, jobSpec{
		Kind: "dirsync", Title: "同步 STRM《" + shortTitle(firstNonEmpty(name, cid)) + "》",
		DedupeKey: "dirsync:" + cid, Source: "sync", Priority: jobPriorityBackground,
		Params: jobParams{DirSync: &dirSyncJobParams{Cid: cid, Name: name}},
	})
	return err
}

// emptyDirName 日志里用的目录名（相对路径的最后一级）
func emptyDirName(base string) string {
	if n := path.Base(base); n != "." && n != "/" && n != "" {
		return n
	}
	return base
}
