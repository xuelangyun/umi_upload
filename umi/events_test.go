package umi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSSELogDelta(t *testing.T) {
	tests := []struct {
		name            string
		previousJobID   string
		previousSeq     uint64
		currentJobID    string
		currentSeq      uint64
		current         []string
		want            []string
		wantReset       bool
	}{
		{name: "first snapshot", currentJobID: "job-1", currentSeq: 2, current: []string{"one", "two"}, want: []string{"one", "two"}, wantReset: true},
		{name: "append", previousJobID: "job-1", previousSeq: 2, currentJobID: "job-1", currentSeq: 3, current: []string{"one", "two", "three"}, want: []string{"three"}},
		{name: "unchanged", previousJobID: "job-1", previousSeq: 1, currentJobID: "job-1", currentSeq: 1, current: []string{"one"}},
		{name: "new job", previousJobID: "job-1", previousSeq: 8, currentJobID: "job-2", currentSeq: 1, current: []string{"fresh"}, want: []string{"fresh"}, wantReset: true},
		{name: "subscriber fell behind retained history", previousJobID: "job-1", previousSeq: 0, currentJobID: "job-1", currentSeq: 3, current: []string{"two", "three"}, want: []string{"two", "three"}, wantReset: true},
		{name: "sequence moved backwards", previousJobID: "job-1", previousSeq: 5, currentJobID: "job-1", currentSeq: 4, current: []string{"four"}, want: []string{"four"}, wantReset: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reset := sseLogDelta(tt.previousJobID, tt.previousSeq, tt.currentJobID, tt.currentSeq, tt.current)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("delta = %#v, want %#v", got, tt.want)
			}
			if reset != tt.wantReset {
				t.Fatalf("reset = %v, want %v", reset, tt.wantReset)
			}
		})
	}
}

func TestSSELogDeltaBeyondDisplayTailRemainsIncremental(t *testing.T) {
	current := make([]string, sseLogLimit+20)
	for i := range current {
		current[i] = fmt.Sprintf("line-%d", i)
	}
	currentSeq := uint64(len(current))
	current = append(current, "new-line")
	currentSeq++

	got, reset := sseLogDelta("job-1", currentSeq-1, "job-1", currentSeq, current)
	if reset {
		t.Fatal("appending beyond the UI tail limit must remain incremental")
	}
	if !reflect.DeepEqual(got, []string{"new-line"}) {
		t.Fatalf("delta = %#v, want only the appended line", got)
	}
}

func TestSSELogDeltaAtServerHistoryRolloverRemainsIncremental(t *testing.T) {
	previous := make([]string, sseLogHistoryLimit)
	for i := range previous {
		previous[i] = fmt.Sprintf("line-%04d", i)
	}
	current := append(append([]string(nil), previous[1:]...), "new-line")

	got, reset := sseLogDelta("job-1", sseLogHistoryLimit, "job-1", sseLogHistoryLimit+1, current)
	if reset {
		t.Fatal("server history rollover must not reset the client log tail")
	}
	if !reflect.DeepEqual(got, []string{"new-line"}) {
		t.Fatalf("delta = %#v, want only the newly appended line", got)
	}
}

func TestJobLogSequenceTracksBoundedHistory(t *testing.T) {
	job := &Job{}
	for i := 0; i < sseLogHistoryLimit+2; i++ {
		JobLog(job, "", fmt.Sprintf("line-%d", i))
	}
	if job.logSequence != uint64(sseLogHistoryLimit+2) {
		t.Fatalf("log sequence = %d, want %d", job.logSequence, sseLogHistoryLimit+2)
	}
	if len(job.Log) != sseLogHistoryLimit {
		t.Fatalf("retained log length = %d, want %d", len(job.Log), sseLogHistoryLimit)
	}
	if !strings.HasSuffix(job.Log[0], "line-2") || !strings.HasSuffix(job.Log[len(job.Log)-1], fmt.Sprintf("line-%d", sseLogHistoryLimit+1)) {
		t.Fatal("bounded history does not contain the expected most recent lines")
	}
}

func TestTailLogIsBounded(t *testing.T) {
	lines := make([]string, sseLogLimit+10)
	for i := range lines {
		lines[i] = string(rune('a' + (i % 26)))
	}
	got := tailLog(lines)
	if len(got) != sseLogLimit {
		t.Fatalf("tail length = %d, want %d", len(got), sseLogLimit)
	}
	if got[0] != lines[10] || got[len(got)-1] != lines[len(lines)-1] {
		t.Fatal("tail did not preserve the most recent log lines")
	}
}

func TestSSEHubKeepsIndependentClientLogCursors(t *testing.T) {
	h := newSSEHub()
	snap := liveStateSnapshot{
		Scan: map[string]any{"running": false},
		Job: map[string]any{"id": "job-1", "done": false, "prog": map[string]any{"sent": 10}},
		JobID: "job-1", JobLogSeq: 3, JobLogs: []string{"one", "two", "three"},
	}
	base, err := encodeLiveStateSnapshot(snap)
	if err != nil { t.Fatal(err) }
	first := &sseSubscriber{events: make(chan []byte, 2)}
	second := &sseSubscriber{events: make(chan []byte, 2)}
	cursors := map[*sseSubscriber]sseSubscriberCursor{
		first: {state: base.state, jobID: "job-1", logSequence: 1},
		second: {state: base.state, jobID: "job-1", logSequence: 2},
	}
	h.mu.Lock()
	h.clients[first] = struct{}{}
	h.clients[second] = struct{}{}
	h.mu.Unlock()
	h.broadcastSnapshot(snap, cursors)

	firstJob := parseSSEStateFrame(t, <-first.events)["job"].(map[string]any)
	secondJob := parseSSEStateFrame(t, <-second.events)["job"].(map[string]any)
	if got := firstJob["log"].([]any); len(got) != 2 || got[0] != "two" || got[1] != "three" {
		t.Fatalf("first client delta = %#v", got)
	}
	if got := secondJob["log"].([]any); len(got) != 1 || got[0] != "three" {
		t.Fatalf("second client delta = %#v", got)
	}
}

func TestSSEHubDisconnectsSlowSubscriber(t *testing.T) {
	h := newSSEHub()
	sub := &sseSubscriber{events: make(chan []byte, 1)}
	sub.events <- []byte("queued")
	h.mu.Lock()
	h.clients[sub] = struct{}{}
	h.mu.Unlock()
	snap := liveStateSnapshot{Scan: map[string]any{"running": false}, DatasetVersion: 1}
	cursor := sseSubscriberCursor{state: []byte("old-state")}
	h.broadcastSnapshot(snap, map[*sseSubscriber]sseSubscriberCursor{sub: cursor})

	h.mu.Lock()
	_, exists := h.clients[sub]
	h.mu.Unlock()
	if exists { t.Fatal("slow subscriber was not removed") }
	if queued, open := <-sub.events; !open || string(queued) != "queued" {
		t.Fatalf("queued event = %q, open = %v", queued, open)
	}
	if _, open := <-sub.events; open { t.Fatal("slow subscriber channel was not closed after draining its queue") }
}

func TestSSEStateIncludesDatasetVersionAndBandwidthProgress(t *testing.T) {
	repSpeed := 12.5
	snap := liveStateSnapshot{
		Scan: map[string]any{"running": false},
		Job: map[string]any{"id": "job-bandwidth", "done": false, "prog": map[string]any{
			"speed": 10.0, "rep_speed": repSpeed, "active_uploads": 2,
			"part_streams": 8, "part_size": int64(8 << 20), "part_count": 12, "part_parallel": 4,
		}},
		DatasetVersion: 42,
	}
	frame, err := encodeLiveSSEFrame(snap, sseLogUpdate{})
	if err != nil { t.Fatalf("encode SSE state: %v", err) }
	payload := parseSSEStateFrame(t, frame)
	if got := payload["dataset_version"]; got != float64(42) { t.Fatalf("dataset_version = %#v, want 42", got) }
	prog := payload["job"].(map[string]any)["prog"].(map[string]any)
	for key, want := range map[string]float64{"speed": 10, "rep_speed": repSpeed, "active_uploads": 2, "part_streams": 8, "part_size": 8 << 20, "part_count": 12, "part_parallel": 4} {
		if got, ok := prog[key].(float64); !ok || got != want { t.Fatalf("%s = %#v, want %v", key, prog[key], want) }
	}
}

func TestServeEventsSendsInitialSnapshot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	serveEvents(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q, want text/event-stream", got)
	}
	if !strings.Contains(rec.Body.String(), "retry: 2000\n\n") {
		t.Fatalf("SSE retry directive is not newline-delimited: %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "event: state\ndata: ") {
		t.Fatalf("initial SSE state event missing: %q", rec.Body.String())
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatal("SSE proxy buffering was not disabled")
	}
	if !rec.Flushed {
		t.Fatal("initial SSE snapshot was not flushed")
	}
}

func TestServeEventsRejectsNonGet(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/events", nil)
	rec := httptest.NewRecorder()
	serveEvents(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestSelectCurrentJobLockedPrefersActiveAndLatest(t *testing.T) {
	PL.Lock()
	oldJobs := Jobs
	Jobs = map[string]*Job{
		"done-new":   {ID: "done-new", Done: true, T0: 200, RunID: 2},
		"active-old": {ID: "active-old", Done: false, T0: 50, RunID: 1},
		"active-new": {ID: "active-new", Done: false, T0: 150, RunID: 3},
	}
	gotActive := selectCurrentJobLocked()
	Jobs = map[string]*Job{
		"done-1": {ID: "done-1", Done: true, T0: 10, RunID: 1},
		"done-2": {ID: "done-2", Done: true, T0: 99, RunID: 2},
	}
	gotDone := selectCurrentJobLocked()
	Jobs = oldJobs
	PL.Unlock()

	if gotActive == nil || gotActive.ID != "active-new" {
		t.Fatalf("got active job = %#v, want active-new", gotActive)
	}
	if gotDone == nil || gotDone.ID != "done-2" {
		t.Fatalf("got done job = %#v, want done-2", gotDone)
	}
}

func TestSSEHubNotifyPushesImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	PL.Lock()
	oldJobs := Jobs
	Jobs = map[string]*Job{}
	PL.Unlock()
	defer func() {
		PL.Lock()
		Jobs = oldJobs
		PL.Unlock()
	}()

	h := newSSEHub()
	sub := &sseSubscriber{events: make(chan []byte, 4)}
	h.mu.Lock()
	h.clients[sub] = struct{}{}
	h.mu.Unlock()
	go h.run(ctx)

	PL.Lock()
	Jobs["j-now"] = &Job{ID: "j-now", Action: "upload", T0: 100, M: NewMeter()}
	PL.Unlock()
	h.notifyChange()

	select {
	case frame := <-sub.events:
		if !strings.Contains(string(frame), "j-now") {
			t.Fatalf("unexpected notified SSE payload: %q", frame)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected notifyChange() to push frame before periodic ticker interval")
	}
}

// parseSSEStateFrame 解析单条 SSE event: state 帧中的 JSON 负载。
func parseSSEStateFrame(t *testing.T, frame []byte) map[string]any {
	t.Helper()
	for _, line := range strings.Split(string(frame), "\n") {
		if strings.HasPrefix(line, "data: ") {
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				t.Fatalf("decode SSE frame failed: %v", err)
			}
			return payload
		}
	}
	t.Fatalf("SSE frame missing data line: %q", frame)
	return nil
}

func TestSSEHubStopsTickerWhenIdleAndWakesOnActiveWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	PL.Lock()
	oldJobs := Jobs
	oldScan := Scan
	Jobs = map[string]*Job{}
	Scan = ScanState{ID: 1, Stage: "空闲"}
	PL.Unlock()
	defer func() {
		PL.Lock()
		Jobs = oldJobs
		Scan = oldScan
		PL.Unlock()
	}()

	h := newSSEHub()
	sub := &sseSubscriber{events: make(chan []byte, 8), scanID: 1}
	h.mu.Lock()
	h.clients[sub] = struct{}{}
	h.mu.Unlock()
	go h.run(ctx)

	// 空闲期即使状态字段变化，未触发 notifyChange 时定时器也应保持关闭（超过 250ms 不应轮询推送）。
	PL.Lock()
	Scan.Stage = "空闲变化-不应自动轮询"
	PL.Unlock()
	select {
	case frame := <-sub.events:
		t.Fatalf("expected no periodic SSE push while idle, got %q", frame)
	case <-time.After(350 * time.Millisecond):
	}

	// 启动任务并触发事件通知，应立即推送并开启 250ms 定时器。
	job := &Job{ID: "j-tick", Action: "upload", T0: 100, TotalUnits: 100, Units: []int64{100}, M: NewMeter()}
	PL.Lock()
	Jobs["j-tick"] = job
	PL.Unlock()
	h.notifyChange()

	select {
	case frame := <-sub.events:
		if !strings.Contains(string(frame), "j-tick") {
			t.Fatalf("unexpected initial active SSE payload: %q", frame)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected immediate push when job started")
	}

	// 活跃期未调用 notifyChange，修改进度后应在 250ms 周期内自动推送。
	PL.Lock()
	job.Base = 40
	PL.Unlock()
	select {
	case frame := <-sub.events:
		if !strings.Contains(string(frame), `"pct":40`) {
			t.Fatalf("expected 250ms ticker update with pct 40, got %q", frame)
		}
	case <-time.After(450 * time.Millisecond):
		t.Fatal("expected 250ms periodic SSE push during active job")
	}

	// 任务完成后通过 notifyChange 推送终态，并重新停掉定时器。
	PL.Lock()
	job.Done = true
	PL.Unlock()
	h.notifyChange()

	select {
	case frame := <-sub.events:
		if !strings.Contains(string(frame), `"done":true`) {
			t.Fatalf("expected final done:true SSE payload, got %q", frame)
		}
	case <-time.After(400 * time.Millisecond):
		t.Fatal("expected notified done state")
	}

	// 任务完成后回到空闲期，未调用 notifyChange 时即使修改状态也不应再定时轮询。
	PL.Lock()
	Scan.Stage = "任务完成后再次空闲变化"
	PL.Unlock()
	select {
	case frame := <-sub.events:
		t.Fatalf("expected periodic SSE ticker to stop after completion, got %q", frame)
	case <-time.After(350 * time.Millisecond):
	}
}

func TestSSEHubStreamsScanTimingLogs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	PL.Lock()
	oldJobs := Jobs
	oldScan := Scan
	Jobs = map[string]*Job{}
	Scan = ScanState{ID: 10, Running: true, Stage: "查找目录", T0: 50}
	PL.Unlock()
	defer func() {
		PL.Lock()
		Jobs = oldJobs
		Scan = oldScan
		PL.Unlock()
	}()

	ScanLog("▶ [开始] 根目录 1 个（增量缓存）")

	h := newSSEHub()
	sub := &sseSubscriber{events: make(chan []byte, 8)}
	snap := captureLiveStateSnapshot(nil, true)
	base, err := encodeLiveStateSnapshot(snap)
	if err != nil { t.Fatal(err) }
	sub.scanID = snap.ScanID
	sub.scanLogSequence = snap.ScanLogSeq
	sub.state = base.state
	h.mu.Lock()
	h.clients[sub] = struct{}{}
	h.mu.Unlock()
	go h.run(ctx)

	ScanLog("查找目录：12ms（根目录 1，命中 2 个类型目录）")
	h.notifyChange()

	var deltaFrame []byte
	select {
	case deltaFrame = <-sub.events:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("expected scan log delta frame")
	}
	payload := parseSSEStateFrame(t, deltaFrame)
	scanMap := payload["scan"].(map[string]any)
	if reset, _ := scanMap["log_reset"].(bool); reset {
		t.Fatalf("expected incremental scan log update, got log_reset=true")
	}
	logs := scanMap["log"].([]any)
	if len(logs) != 1 || !strings.Contains(logs[0].(string), "查找目录：12ms") {
		t.Fatalf("unexpected scan delta logs: %#v", logs)
	}

	// 切换到下一次扫描 ID 后，log_reset 应置为 true。
	PL.Lock()
	Scan = ScanState{ID: 11, Running: true, Stage: "准备", T0: 60}
	PL.Unlock()
	ScanLog("▶ [开始] 根目录 1 个（完整重算）")
	h.notifyChange()

	var resetFrame []byte
	select {
	case resetFrame = <-sub.events:
	case <-time.After(400 * time.Millisecond):
		t.Fatal("expected scan reset frame")
	}
	resetPayload := parseSSEStateFrame(t, resetFrame)
	resetScan := resetPayload["scan"].(map[string]any)
	if reset, _ := resetScan["log_reset"].(bool); !reset {
		t.Fatalf("expected log_reset=true when scan ID advances, got %v", resetScan["log_reset"])
	}
}

func TestEncodeLiveSSEFrameOmitsUnchangedLogFields(t *testing.T) {
	snap := liveStateSnapshot{
		Scan: map[string]any{"id": 1, "running": true},
		Job: map[string]any{"id": "job-1", "done": false, "prog": map[string]any{"pct": 10}},
	}
	frame, err := encodeLiveSSEFrame(snap, sseLogUpdate{})
	if err != nil {
		t.Fatal(err)
	}
	payload := parseSSEStateFrame(t, frame)
	scan := payload["scan"].(map[string]any)
	job := payload["job"].(map[string]any)
	if _, ok := scan["log"]; ok {
		t.Fatal("unchanged scan log should be omitted")
	}
	if _, ok := scan["log_reset"]; ok {
		t.Fatal("unchanged scan reset flag should be omitted")
	}
	if _, ok := job["log"]; ok {
		t.Fatal("unchanged job log should be omitted")
	}
	if _, ok := job["log_reset"]; ok {
		t.Fatal("unchanged job reset flag should be omitted")
	}
}

func TestEncodeLiveSSEFrameIncludesLogReset(t *testing.T) {
	snap := liveStateSnapshot{
		Scan: map[string]any{"id": 2, "running": true},
		Job: map[string]any{"id": "job-2", "done": false, "prog": map[string]any{"pct": 0}},
	}
	frame, err := encodeLiveSSEFrame(snap, sseLogUpdate{JobReset: true, ScanReset: true})
	if err != nil {
		t.Fatal(err)
	}
	payload := parseSSEStateFrame(t, frame)
	scan := payload["scan"].(map[string]any)
	job := payload["job"].(map[string]any)
	if reset, ok := scan["log_reset"].(bool); !ok || !reset {
		t.Fatalf("scan log reset missing: %#v", scan)
	}
	if reset, ok := job["log_reset"].(bool); !ok || !reset {
		t.Fatalf("job log reset missing: %#v", job)
	}
	if logs, ok := scan["log"].([]any); !ok || len(logs) != 0 {
		t.Fatalf("scan reset log must be an empty array: %#v", scan["log"])
	}
	if logs, ok := job["log"].([]any); !ok || len(logs) != 0 {
		t.Fatalf("job reset log must be an empty array: %#v", job["log"])
	}
}

func TestCaptureLiveStateSnapshotWithActiveJobDoesNotDeadlock(t *testing.T) {
	PL.Lock()
	oldJobs, oldScan := Jobs, Scan
	job := &Job{
		ID:         "sse-snapshot-job",
		Action:     "upload",
		T0:         nowSec(),
		TotalUnits: 100,
		Units:      []int64{100},
		M:          NewMeter(),
	}
	Jobs = map[string]*Job{job.ID: job}
	Scan = ScanState{ID: 1, Stage: "测试"}
	PL.Unlock()

	finished := false
	defer func() {
		// 若快照回归为死锁，避免清理代码再次等待同一把被卡住的锁。
		if finished {
			PL.Lock()
			Jobs, Scan = oldJobs, oldScan
			PL.Unlock()
		}
	}()

	done := make(chan liveStateSnapshot, 1)
	go func() {
		done <- captureLiveStateSnapshot(nil, true)
	}()

	select {
	case snap := <-done:
		finished = true
		if snap.Job == nil {
			t.Fatal("expected active job in live snapshot")
		}
		if _, ok := snap.Job["prog"].(map[string]any); !ok {
			t.Fatalf("job progress missing or invalid: %#v", snap.Job["prog"])
		}
	case <-time.After(time.Second):
		t.Fatal("capturing an active-job SSE snapshot deadlocked")
	}
}

func TestServeLogsReturnsFullHistoryBySource(t *testing.T) {
	PL.Lock()
	oldJobs := Jobs
	oldScan := Scan
	job := &Job{ID: "job-full", Done: false, T0: 200, M: NewMeter()}
	Jobs = map[string]*Job{"job-full": job}
	Scan = ScanState{ID: 7, Running: false, T0: 100}
	PL.Unlock()
	defer func() {
		PL.Lock()
		Jobs = oldJobs
		Scan = oldScan
		PL.Unlock()
	}()

	for i := 0; i < 300; i++ {
		JobLog(job, "", fmt.Sprintf("job-line-%03d", i))
	}
	ScanLog("▶ [开始] 根目录 1 个（增量缓存）")
	ScanLog("✔ 扫描完成：总耗时 20ms｜阶段占比：查找目录 5ms(25%)")

	reqMethod := httptest.NewRequest(http.MethodPost, "/api/logs", nil)
	recMethod := httptest.NewRecorder()
	serveLogs(recMethod, reqMethod)
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/logs status = %d, want 405", recMethod.Code)
	}

	reqAuto := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	recAuto := httptest.NewRecorder()
	serveLogs(recAuto, reqAuto)
	if recAuto.Code != http.StatusOK {
		t.Fatalf("GET /api/logs status = %d, want 200", recAuto.Code)
	}
	var autoPayload struct {
		Source    string   `json:"source"`
		JobCount  int      `json:"job_count"`
		ScanCount int      `json:"scan_count"`
		Limit     int      `json:"limit"`
		Lines     []string `json:"lines"`
	}
	if err := json.Unmarshal(recAuto.Body.Bytes(), &autoPayload); err != nil {
		t.Fatal(err)
	}
	if autoPayload.Source != "job" || autoPayload.JobCount != 300 || autoPayload.ScanCount != 2 || autoPayload.Limit != 5000 {
		t.Fatalf("unexpected auto /api/logs metadata: %+v", autoPayload)
	}
	if len(autoPayload.Lines) != 300 || !strings.HasSuffix(autoPayload.Lines[0], "job-line-000") || !strings.HasSuffix(autoPayload.Lines[299], "job-line-299") {
		t.Fatalf("expected all 300 job lines (exceeding 250 tail limit), got len=%d", len(autoPayload.Lines))
	}

	reqScan := httptest.NewRequest(http.MethodGet, "/api/logs?source=scan", nil)
	recScan := httptest.NewRecorder()
	serveLogs(recScan, reqScan)
	var scanPayload struct {
		Source string   `json:"source"`
		Lines  []string `json:"lines"`
	}
	if err := json.Unmarshal(recScan.Body.Bytes(), &scanPayload); err != nil {
		t.Fatal(err)
	}
	if scanPayload.Source != "scan" || len(scanPayload.Lines) != 2 || !strings.Contains(scanPayload.Lines[1], "扫描完成") {
		t.Fatalf("unexpected scan /api/logs payload: %+v", scanPayload)
	}
}
