package api

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

var dualPersistMu sync.Mutex

func dualProbeStatePath() string {
	if cfgGlobal == nil || cfgGlobal.DataDir == "" {
		return ""
	}
	return filepath.Join(cfgGlobal.DataDir, "pending-mount-probes.json")
}

func persistDualProbe(it dualProbeItem, remove bool) error {
	p := dualProbeStatePath()
	if p == "" {
		return nil
	}
	dualPersistMu.Lock()
	defer dualPersistMu.Unlock()
	entries := map[string]dualProbeItem{}
	raw, err := os.ReadFile(p)
	if err == nil {
		if err = json.Unmarshal(raw, &entries); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if remove {
		delete(entries, it.EmbyPath)
	} else {
		entries[it.EmbyPath] = it
	}
	raw, err = json.Marshal(entries)
	if err != nil {
		return err
	}
	return writeFileAtomic(p, raw)
}

func restoreDualProbes() {
	p := dualProbeStatePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("[挂载库探测] 恢复队列失败: %v", err)
		return
	}
	var entries map[string]dualProbeItem
	if err = json.Unmarshal(raw, &entries); err != nil {
		log.Printf("[挂载库探测] 恢复队列解析失败: %v", err)
		return
	}
	for _, it := range entries {
		QueueDualProbe(it.EmbyPath, it.Label)
	}
	if len(entries) > 0 {
		log.Printf("[挂载库探测] 已恢复 %d 条重启前未结束的探测", len(entries))
	}
}
