package api

import (
	"115-station/internal/config"
	"encoding/json"
	"os"
	"testing"
)

func TestDualProbePendingSurvivesUntilAck(t *testing.T) {
	old := cfgGlobal
	cfgGlobal = &config.Config{DataDir: t.TempDir()}
	defer func() { cfgGlobal = old }()
	it := dualProbeItem{EmbyPath: "/片目/视频.strm", Label: "第2集"}
	if err := persistDualProbe(it, false); err != nil {
		t.Fatal(err)
	}
	var rows map[string]dualProbeItem
	raw, _ := os.ReadFile(dualProbeStatePath())
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
		t.Fatal("pending lost", err)
	}
	if err := persistDualProbe(it, true); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(dualProbeStatePath())
	json.Unmarshal(raw, &rows)
	var after map[string]dualProbeItem
	json.Unmarshal(raw, &after)
	if len(after) != 0 {
		t.Fatal("ack not saved")
	}
}
