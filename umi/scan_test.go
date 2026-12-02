package umi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanStatisticsRespectCanceledAppContext(t *testing.T) {
	oldCtx, oldCancel := AppCtx, AppCancel
	ctx, cancel := context.WithCancel(context.Background())
	AppCtx, AppCancel = ctx, cancel
	t.Cleanup(func() {
		cancel()
		AppCtx, AppCancel = oldCtx, oldCancel
	})
	cancel()

	if got := Stats(t.TempDir(), "session", true); got != (SessionStats{}) {
		t.Fatalf("Stats returned partial work after cancellation: %#v", got)
	}
	if start, end := UMIFrameTimes(t.TempDir()); start != nil || end != nil {
		t.Fatalf("UMIFrameTimes returned timestamps after cancellation: %v, %v", start, end)
	}
	if got := Inspect(nil, nil, false); got != nil {
		t.Fatalf("Inspect returned a dataset after cancellation: %#v", got)
	}
}


func TestInventoryAndSnapshotRespectCanceledAppContext(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "payload.bin"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldCtx, oldCancel := AppCtx, AppCancel
	ctx, cancel := context.WithCancel(context.Background())
	AppCtx, AppCancel = ctx, cancel
	t.Cleanup(func() {
		cancel()
		AppCtx, AppCancel = oldCtx, oldCancel
	})
	cancel()

	if _, err := Inventory(root); !errors.Is(err, context.Canceled) {
		t.Fatalf("Inventory error = %v, want context.Canceled", err)
	}
	if _, err := Snapshot(root, 2, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot error = %v, want context.Canceled", err)
	}
}

func TestRunScanRecordsTimingLogs(t *testing.T) {
	oldDBPath := DBPath
	DBPath = filepath.Join(t.TempDir(), "scan_timing_test.db")
	CloseDB()
	if err := InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		CloseDB()
		DBPath = oldDBPath
	})

	PL.Lock()
	oldDatasets := Datasets
	oldProblems := Problems
	oldMisplaced := MisplacedMKDirs
	oldScan := Scan
	oldOpts := LastScanOpts
	Datasets = map[string]*DatasetRecord{}
	Problems = nil
	MisplacedMKDirs = nil
	Scan = ScanState{ID: 1, Running: true, Stage: "准备", T0: nowSec()}
	PL.Unlock()
	t.Cleanup(func() {
		PL.Lock()
		Datasets = oldDatasets
		Problems = oldProblems
		MisplacedMKDirs = oldMisplaced
		Scan = oldScan
		LastScanOpts = oldOpts
		PL.Unlock()
	})

	root := t.TempDir()
	makeUMISession(t, root, "umi_normal", "20260401", "PRT_WX_room001", "UMI_v3_20260401_100000", umiMakeOpts{
		Frames: &[2]float64{1, 12},
	})

	RunScan(ScanOpts{Full: true}, []string{root})

	joined := strings.Join(ScanLogTail(), "\n")
	for _, want := range []string{
		"▶ [开始]",
		"查找目录：",
		"识别数据集：",
		"统计会话：",
		"重算 1 · 缓存 0",
		"累计细分：签名",
		"目录遍历",
		"分片YAML",
		"保存结果：",
		"写入 1 条",
		"✔ 扫描完成：总耗时",
		"阶段占比：",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ScanLogTail missing %q in logs:\n%s", want, joined)
		}
	}
}

func TestParseShardTimesFastAndFallback(t *testing.T) {
	dir := t.TempDir()
	pad := strings.Repeat("# padding comment line\n", 260) // > 4096 bytes

	tests := []struct {
		name         string
		content      string
		wantOK       bool
		wantHead     float64
		wantTail     float64
		wantFallback bool
	}{
		{
			name:         "small file fast path",
			content:      "head_time: 10.25\ntail_time: 22.75\n",
			wantOK:       true,
			wantHead:     10.25,
			wantTail:     22.75,
			wantFallback: false,
		},
		{
			name:         "large file tail window hit without fallback",
			content:      pad + "meta: ok\nhead_time: 100.5\ntail_time: 130.75\n",
			wantOK:       true,
			wantHead:     100.5,
			wantTail:     130.75,
			wantFallback: false,
		},
		{
			name:         "large file head only triggers fallback",
			content:      "head_time: 50.0\n" + pad + "tail_time: 85.25\n",
			wantOK:       true,
			wantHead:     50.0,
			wantTail:     85.25,
			wantFallback: true,
		},
		{
			name:         "small file missing fields skips fallback",
			content:      "camera: head\nother_head_time: 1.0\n",
			wantOK:       false,
			wantFallback: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fp := filepath.Join(dir, strings.ReplaceAll(tt.name, " ", "_")+".yaml")
			if err := os.WriteFile(fp, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := openScanFile(fp)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			gotH, gotT, gotOK, gotFB := parseShardTimesFromFile(f, st.Size())
			if gotOK != tt.wantOK || gotFB != tt.wantFallback || gotH != tt.wantHead || gotT != tt.wantTail {
				t.Fatalf("got (%.2f, %.2f, ok=%v, fb=%v), want (%.2f, %.2f, ok=%v, fb=%v)",
					gotH, gotT, gotOK, gotFB, tt.wantHead, tt.wantTail, tt.wantOK, tt.wantFallback)
			}
		})
	}
}
