package api

import (
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ==================== 移动 / 改名 = 删除旧位置 > 新增新位置 ====================
//
// 网盘上的一次「影片目录移动」「影片目录改名」「影片文件改名」，落到本地应该等价于
// 两条事件：旧位置删除、新位置新增。115 只给一条事件，而且只带**新位置**
// （parent_id + 新名字），旧位置得自己想办法认。
//
// 认旧位置有四条线索，从准到糙：
//  1. 路径缓存里这个 fid 上次的绝对路径（incr115.go 的 movedFrom）——最准，本地目录能整体搬过去
//  2. 台账里这批 fid 的 rel_path——115 移动/改名不改 file_id，同一批 fid 出现在新位置，
//     台账里记的旧路径就是要删的地方（本文件）
//  3. 新位置在库外（搬进冗余/已存在/普通目录）→ 旧位置整棵当删除处理
//  4. 都没有 → 不动，只打日志（多留一部幽灵片，好过删错）
//
// 第 2 条是本轮补上的：原来只有「同步一个目录」有这段，增量同步没有。后果是
// 目录改名 / 跨分类搬片时路径缓存一旦对不上（缓存过期、重启、升级前就在库里的老目录），
// 新位置重建了 STRM，旧位置的 STRM 与空目录留在原地，海报墙继续显示一部已经搬走的剧。

// cleanStaleAfterMove 「删除旧位置」那一步：同一个 file_id 换了路径，旧路径上的本地文件就是幽灵。
//
// before / after 是落盘前后的台账 rel_path 快照（h.ledgerRelsOf）。判据只看 fid：
// 115 移动、改名、跨目录搬动都不改 file_id，所以 fid 相同而 rel_path 不同，
// 只可能是这份内容换了地方 —— 与「按名字猜旧目录」相比，这条不需要知道旧名字，
// 也不依赖路径缓存，是「删除 > 新增」里最可靠的那一半。
//
// 三道保险，任何一道不过就不删：
//   - 旧路径还被台账里别的行占着（同基名换了写法、两个文件互换路径）→ 不删
//   - 旧路径不在 libLocal 里（跨库搬动，属于另一个库的地盘）→ 不删
//   - 删不掉（权限 / 已被手动删）→ 记日志继续，不影响别的文件
//
// 返回删掉的绝对路径（给 Emby 推移除）、删掉的文件数，以及 echo ——
// 落盘后 still 挂在台账里的新路径集合：这些 fid 在库里本来就有，只是换了名字/位置，
// 重建出来的 STRM 不是新片，调用方据此不再交给自动刮削。
func (h *Handler) cleanStaleAfterMove(localRoot, libLocal string, before, after map[string]string) (deleted []string, moved int, echo map[string]bool) {
	echo = map[string]bool{}
	if len(before) == 0 || len(after) == 0 {
		return nil, 0, echo
	}
	// echo 只认「路径真的变了」的：同一部片换了名字/位置，元数据已经在本地、
	// 会跟着目录一起搬，重建出来的 STRM 不是新片，不该再交给自动刮削。
	//
	// 必须带 old != now 这个条件。此前只判「before 里有这个 fid」，于是本地 STRM
	// 被删掉后重新同步（路径原样重建）也被当成移动，刮削被跳过 ——
	// 而恰恰是这种重建最需要刮：文件丢了往往意味着整个片目目录也没了
	for fid, now := range after {
		if old, had := before[fid]; had && now != "" && old != now {
			echo[now] = true
		}
	}
	// 旧目录按「收哪儿为止」归并：同一批里重复的目录只收一次
	type staleDir struct{ dir, stop string }
	var staleDirs []staleDir
	seenDir := map[string]bool{}
	for fid, old := range before {
		now, ok := after[fid]
		if !ok || old == "" || now == "" || old == now {
			continue
		}
		// 跨库搬动不归这里管：另一个库有自己的遍历，按自己的边界处理
		if libLocal != "" && !strings.HasPrefix(old, libLocal+"/") && old != libLocal {
			continue
		}
		if h.ledgerRelTaken(old) {
			continue
		}
		abs := filepath.Join(localRoot, filepath.FromSlash(old))
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			log.Printf("[同步] ○ 清理旧位置失败 %s: %v", old, err)
			continue
		}
		dropStrmCompanions(localRoot, old)
		moved++
		deleted = append(deleted, abs)
		markEmbyRenamed(filepath.Join(localRoot, filepath.FromSlash(now)))
		// 旧壳往上收到「新旧路径的分叉点」为止（不含分叉点本身）：
		// 剧/A/Season 1 → 剧/B 收掉 A 与 A/Season 1，剧/ 这一级（分类目录）绝不碰。
		// 不用 renameRootOf —— 它靠「共同的结尾几级」找改名那一级，
		// 而移动常常改掉结构（带 Season 子目录的剧搬成不带），结尾对不上就一级都剥不掉
		oldDir := path.Dir(old)
		key := oldDir + "\x00" + path.Dir(now)
		if !seenDir[key] {
			seenDir[key] = true
			staleDirs = append(staleDirs, staleDir{dir: oldDir, stop: commonDirPrefix(oldDir, path.Dir(now))})
		}
	}
	if len(staleDirs) == 0 {
		return deleted, moved, echo
	}
	done := map[string]bool{}
	for _, sd := range staleDirs {
		// 只收这次搬空的旧目录：purgeStaleTitleDir 只在没有 STRM、台账里也没有行时才删元数据
		if done[sd.dir] || sd.stop == "" || sd.dir == sd.stop {
			continue
		}
		done[sd.dir] = true
		for d := sd.dir; ; d = path.Dir(d) {
			purgeStaleTitleDir(localRoot, d)
			if d == sd.stop || !strings.HasPrefix(d, sd.stop+"/") {
				break
			}
		}
		// 空目录一路收到分叉点为止（再往上就是分类目录，留给库的遍历）
		removeEmptyParents(filepath.Join(localRoot, filepath.FromSlash(sd.dir)),
			filepath.Join(localRoot, filepath.FromSlash(sd.stop)))
	}
	return deleted, moved, echo
}

// commonDirPrefix 两个目录路径的公共前缀（按整段比较），用来定「旧壳往上收到哪儿停」。
// 两者没有公共段时返回空串，调用方据此不动手
func commonDirPrefix(a, b string) string {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return strings.Join(as[:n], "/")
}

// fidsOf 一批网盘文件的台账 fid（主号用文件 id，附加账号带账号前缀，见 remoteFile.ledgerFid）
func fidsOf(videos, assets []remoteFile) []string {
	out := make([]string, 0, len(videos)+len(assets))
	for _, f := range videos {
		if f.Fid != "" {
			out = append(out, f.ledgerFid())
		}
	}
	for _, f := range assets {
		if f.Fid != "" {
			out = append(out, f.ledgerFid())
		}
	}
	return out
}

// underAnyDir rel 是不是落在 dirs 里某个目录下面（含目录本身）。
//
// 用来挡住「整个目录搬过来之后重建的 STRM」：那种情况下台账 rel_path 已经被
// relocateLocalDir 换成新路径了，before 与 after 一致，cleanStaleAfterMove 的 echo
// 认不出来（它只认 fid 换了路径），要由调用方按「这次搬过哪些目录」补一刀，
// 否则同名同 fid 的一整部剧会被当成新片重新刮一遍
func underAnyDir(rel string, dirs []string) bool {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}
