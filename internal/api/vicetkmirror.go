package api

// ==================== VICETK: 空目录骨架镜像（2026-12-05） ====================
//
// 用户场景：网盘目录树里有一批「只有子目录、还没有文件」的分类目录（如
// /ESrtm/动漫连番/{中文动漫,日韩动漫,欧美动漫}、/ESrtm/外语电视剧/{欧美TV,日韩TV}）。
// 全量同步按「含视频的子树」建目录——空目录不建，用户看到本地少目录。
//
// mirrorEmptyDirs：全量同步收尾时把网盘目录树（含空目录）镜像 mkdirAll 到本地，
// 保证本地目录结构与网盘一致（strm 文件仍只对视频生成）。递归有限深（walkCtl 同款），
// 只建不删（本地多余目录由失效清理/孤儿管理处理，不在这里反向破坏）。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func prepareSyncLibraryRoot(root, rel string) error {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(rel) == "" || filepath.IsAbs(rel) {
		return fmt.Errorf("无效的媒体库本地目录")
	}
	for _, s := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if s == ".." {
			return fmt.Errorf("媒体库目录不能包含上级路径")
		}
	}
	local := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(local, 0755); err != nil {
		return fmt.Errorf("准备媒体库目录失败: %w", err)
	}
	f, err := os.Open(local)
	if err != nil {
		return fmt.Errorf("媒体库目录不可读: %w", err)
	}
	return f.Close()
}

const mirrorMaxDepth = 6

// mirrorEmptyDirs 递归列网盘目录树（cid 起），把所有目录 mkdirAll 到 localRoot/<相对路径>。
// 返回新建目录数。失败不致命（记日志继续——骨架是尽力而为的补充动作）。
func mirrorEmptyDirs(ops *pan115Ops, cid, localRoot, relPath string, depth int) int {
	if ops == nil || cid == "" || depth > mirrorMaxDepth {
		return 0
	}
	created := 0
	offset := 0
	for {
		entries, total, err := ops.listEntries(cid, offset)
		if err != nil {
			if depth == 1 {
				log.Printf("[同步] ○ 目录骨架镜像：列目录失败 %s: %v", firstNonEmpty(relPath, "/"), err)
			}
			return created
		}
		for _, e := range entries {
			// f == "0" 是目录（catmove.go 同款判定）
			if fmt.Sprint(e["f"]) != "0" {
				continue
			}
			name := fmt.Sprint(e["n"])
			subCid := fmt.Sprint(e["cid"])
			if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
				continue
			}
			child := name
			if relPath != "" {
				child = relPath + "/" + name
			}
			// 建本地目录（含中间层）
			local := filepath.Join(localRoot, filepath.FromSlash(child))
			if err := mkdirIfMissing(local); err == nil {
				created++
			}
			// 递归子目录（空目录树也要穿透，直到叶子）
			created += mirrorEmptyDirs(ops, subCid, localRoot, child, depth+1)
		}
		offset += len(entries)
		if len(entries) == 0 || offset >= total {
			return created
		}
	}
}

// mkdirIfMissing 建目录（已存在不报错）
func mkdirIfMissing(dir string) error {
	return os.MkdirAll(dir, 0o755)
}
