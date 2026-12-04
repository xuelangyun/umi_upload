package umi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sseUpdateInterval    = 250 * time.Millisecond
	sseMinNotifyInterval = 250 * time.Millisecond
	sseHeartbeatInterval = 15 * time.Second
	sseClientBuffer      = 8
	sseWriteTimeout      = 10 * time.Second
	sseLogLimit          = 250
	sseLogHistoryLimit   = 5000
)

type sseSubscriber struct {
	events          chan []byte
	state           []byte
	jobID           string
	logSequence     uint64
	scanID          int
	scanLogSequence uint64
}

// liveStateSnapshot 封装单次 SSE/HTTP 实时状态快照及其扫描/任务日志增量元数据。
type liveStateSnapshot struct {
	Scan           map[string]any
	Job            map[string]any
	DatasetVersion uint64
	JobID          string
	JobLogSeq      uint64
	JobLogs        []string
	ScanID         int
	ScanLogSeq     uint64
	ScanLogs       []string
}

// sseLogUpdate 描述单个订阅者在本次推送中的任务与扫描日志增量。
type sseLogUpdate struct {
	JobDelta  []string
	JobReset  bool
	ScanDelta []string
	ScanReset bool
}

type sseHub struct {
	mu      sync.Mutex
	once    sync.Once
	notify  chan struct{}
	clients map[*sseSubscriber]struct{}
}

var dashboardSSE = newSSEHub()

func newSSEHub() *sseHub {
	return &sseHub{
		notify:  make(chan struct{}, 1),
		clients: make(map[*sseSubscriber]struct{}),
	}
}

// NotifySSE 通知监控通道尽快向已连接的前端客户端推送状态变更。
func NotifySSE() {
	dashboardSSE.notifyChange()
}

// notifyChange 以非阻塞方式触发一次增量推送请求。
func (h *sseHub) notifyChange() {
	if h == nil || h.notify == nil {
		return
	}
	select {
	case h.notify <- struct{}{}:
	default:
	}
}

// selectCurrentJobLocked 在已持有 PL 锁时确定性选出当前展示任务：优先未完成任务，其次按开始时间/RunID/ID 取最新。
func selectCurrentJobLocked() *Job {
	var best *Job
	for _, job := range Jobs {
		if job == nil {
			continue
		}
		if best == nil {
			best = job
			continue
		}
		if !job.Done && best.Done {
			best = job
			continue
		}
		if job.Done != best.Done {
			continue
		}
		if job.T0 > best.T0 || (job.T0 == best.T0 && (job.RunID > best.RunID || (job.RunID == best.RunID && job.ID > best.ID))) {
			best = job
		}
	}
	return best
}

// needsLogsLocked 判断在当前已加锁的订阅者集合中是否有人需要同步日志增量。
func (h *sseHub) needsLogsLocked(jobID string, logSequence uint64) bool {
	for sub := range h.clients {
		if sub.jobID != jobID || sub.logSequence != logSequence {
			return true
		}
	}
	return false
}

// needsScanLogsLocked 判断在当前已加锁的订阅者集合中是否有人需要同步扫描日志增量。
func (h *sseHub) needsScanLogsLocked(scanID int, scanLogSequence uint64) bool {
	for sub := range h.clients {
		if sub.scanID != scanID || sub.scanLogSequence != scanLogSequence {
			return true
		}
	}
	return false
}

// captureLiveStateSnapshot 组装实时推送所需的精简状态快照，按需复制任务与扫描日志切片以降低锁内分配。
func captureLiveStateSnapshot(h *sseHub, alwaysCopyLogs bool) liveStateSnapshot {
	scan := ScanView()
	// 实时界面不使用扫描结果详情和结束时间，只保留实时展示所需字段。
	delete(scan, "t1")
	delete(scan, "result")

	PL.Lock()
	current := selectCurrentJobLocked()
	var jobID, action string
	var jobT0 float64
	var done bool
	var logSequence uint64
	var logs []string
	if current != nil {
		jobID = current.ID
		action = current.Action
		jobT0 = current.T0
		done = current.Done
		logSequence = current.logSequence
		if alwaysCopyLogs || (h != nil && h.needsLogsLocked(jobID, logSequence)) {
			logs = append([]string(nil), current.Log...)
		}
	}
	scanID := Scan.ID
	scanLogSeq := Scan.logSequence
	var scanLogs []string
	if alwaysCopyLogs || (h != nil && h.needsScanLogsLocked(scanID, scanLogSeq)) {
		scanLogs = append([]string(nil), Scan.Log...)
	}
	PL.Unlock()

	// ProgView 会自行获取 PL 锁，因此必须在上面的状态锁释放后调用。
	// 不能在持有 PL 时调用：sync.Mutex 不可重入，会导致活跃任务的 SSE 快照死锁。
	var jobMap map[string]any
	if current != nil {
		prog := ProgView(current)
		// URL 不参与实时面板展示，避免每 250ms 重复传输可能较长的目标地址。
		delete(prog, "url")
		jobMap = map[string]any{
			"id":     jobID,
			"action": action,
			"t0":     jobT0,
			"done":   done,
			"prog":   prog,
		}
	}
	return liveStateSnapshot{
		Scan:           scan,
		Job:            jobMap,
		DatasetVersion: datasetRowsVersion(),
		JobID:          jobID,
		JobLogSeq:      logSequence,
		JobLogs:        logs,
		ScanID:         scanID,
		ScanLogSeq:     scanLogSeq,
		ScanLogs:       scanLogs,
	}
}

// buildLiveStateSnapshot 组装实时推送所需的精简状态快照，保留旧返回形式以兼容既有调用方。
func buildLiveStateSnapshot(h *sseHub, alwaysCopyLogs bool) (map[string]any, string, uint64, []string) {
	snap := captureLiveStateSnapshot(h, alwaysCopyLogs)
	var jobValue any
	if snap.Job != nil {
		jobValue = snap.Job
	}
	return map[string]any{
		"scan":            snap.Scan,
		"job":             jobValue,
		"dataset_version": snap.DatasetVersion,
	}, snap.JobID, snap.JobLogSeq, snap.JobLogs
}

// sseLogDelta uses each job's monotonic log sequence to find unseen lines.
// The retained log window starts at currentSequence-len(current). If the
// subscriber cursor is older than that window, a bounded reset is required.
func sseLogDelta(previousJobID string, previousSequence uint64, currentJobID string, currentSequence uint64, current []string) ([]string, bool) {
	if previousJobID != currentJobID {
		return tailLog(current), true
	}

	retained := uint64(len(current))
	if currentSequence < retained || previousSequence > currentSequence {
		return tailLog(current), true
	}
	firstSequence := currentSequence - retained
	if previousSequence < firstSequence {
		return tailLog(current), true
	}

	start := previousSequence - firstSequence
	return append([]string(nil), current[int(start):]...), false
}

func tailLog(lines []string) []string {
	if len(lines) > sseLogLimit {
		lines = lines[len(lines)-sseLogLimit:]
	}
	return append([]string(nil), lines...)
}

func encodeSSEState(state map[string]any, delta []string, reset bool) ([]byte, error) {
	payload := map[string]any{
		"scan":            state["scan"],
		"job":             state["job"],
		"dataset_version": state["dataset_version"],
	}
	if job, ok := state["job"].(map[string]any); ok {
		jobWithLog := make(map[string]any, len(job)+2)
		for key, value := range job {
			jobWithLog[key] = value
		}
		jobWithLog["log"] = delta
		jobWithLog["log_reset"] = reset
		payload["job"] = jobWithLog
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	frame := make([]byte, 0, len(raw)+24)
	frame = append(frame, "event: state\ndata: "...)
	frame = append(frame, raw...)
	frame = append(frame, '\n', '\n')
	return frame, nil
}

// encodeLiveSSEFrame 将状态快照以及任务/扫描日志增量编码为单帧 SSE 事件数据。
func encodeLiveSSEFrame(snap liveStateSnapshot, update sseLogUpdate) ([]byte, error) {
	scanWithLog := make(map[string]any, len(snap.Scan)+2)
	for key, value := range snap.Scan {
		scanWithLog[key] = value
	}
	if update.ScanReset || len(update.ScanDelta) > 0 {
		delta := update.ScanDelta
		if delta == nil {
			delta = []string{}
		}
		scanWithLog["log"] = delta
		scanWithLog["log_reset"] = update.ScanReset
	}

	var jobValue any
	if snap.Job != nil {
		jobWithLog := make(map[string]any, len(snap.Job)+2)
		for key, value := range snap.Job {
			jobWithLog[key] = value
		}
		if update.JobReset || len(update.JobDelta) > 0 {
			delta := update.JobDelta
			if delta == nil {
				delta = []string{}
			}
			jobWithLog["log"] = delta
			jobWithLog["log_reset"] = update.JobReset
		}
		jobValue = jobWithLog
	}

	raw, err := json.Marshal(map[string]any{
		"scan":            scanWithLog,
		"job":             jobValue,
		"dataset_version": snap.DatasetVersion,
	})
	if err != nil {
		return nil, err
	}
	frame := make([]byte, 0, len(raw)+24)
	frame = append(frame, "event: state\ndata: "...)
	frame = append(frame, raw...)
	frame = append(frame, '\n', '\n')
	return frame, nil
}

// snapshotBaseJSON 序列化用于变更对比的精简状态基线 JSON（不含各订阅者独立的日志增量）。
func snapshotBaseJSON(snap liveStateSnapshot) ([]byte, error) {
	var jobValue any
	if snap.Job != nil {
		jobValue = snap.Job
	}
	return json.Marshal(map[string]any{
		"scan":            snap.Scan,
		"job":             jobValue,
		"dataset_version": snap.DatasetVersion,
	})
}

// subscribe registers a client with its own delta baseline and an initial
// complete live snapshot. A new client cannot inherit another client's log
// cursor and therefore cannot see duplicate or missing log lines.
func (h *sseHub) subscribe() (<-chan []byte, func(), error) {
	h.mu.Lock()
	snap := captureLiveStateSnapshot(h, true)
	stateJSON, err := snapshotBaseJSON(snap)
	if err != nil {
		h.mu.Unlock()
		return nil, nil, err
	}
	frame, err := encodeLiveSSEFrame(snap, sseLogUpdate{
		JobDelta:  tailLog(snap.JobLogs),
		JobReset:  true,
		ScanDelta: tailLog(snap.ScanLogs),
		ScanReset: true,
	})
	if err != nil {
		h.mu.Unlock()
		return nil, nil, err
	}
	sub := &sseSubscriber{
		events:          make(chan []byte, sseClientBuffer),
		state:           stateJSON,
		jobID:           snap.JobID,
		logSequence:     snap.JobLogSeq,
		scanID:          snap.ScanID,
		scanLogSequence: snap.ScanLogSeq,
	}
	sub.events <- frame
	h.clients[sub] = struct{}{}
	h.mu.Unlock()

	ctx := AppCtx
	if ctx == nil {
		ctx = context.Background()
	}
	h.once.Do(func() { go h.run(ctx) })
	// 若已有扫描或任务在运行，唤醒主循环以按需开启 250ms 定时器。
	h.notifyChange()

	unsubscribe := func() {
		h.mu.Lock()
		emptyAfter := false
		if _, exists := h.clients[sub]; exists {
			delete(h.clients, sub)
			close(sub.events)
			emptyAfter = len(h.clients) == 0
		}
		h.mu.Unlock()
		if emptyAfter {
			h.notifyChange()
		}
	}
	return sub.events, unsubscribe, nil
}

// publishLocked fans one status snapshot out to all clients. Slow consumers
// are disconnected instead of back-pressuring the upload workers or other
// browser sessions; EventSource reconnects and the next subscription starts
// from a fresh snapshot.
func (h *sseHub) publishLocked(state map[string]any, jobID string, logSequence uint64, logs []string) {
	stateJSON, err := json.Marshal(state)
	if err != nil {
		return
	}
	for sub := range h.clients {
		delta, reset := sseLogDelta(sub.jobID, sub.logSequence, jobID, logSequence, logs)
		if bytes.Equal(sub.state, stateJSON) && !reset && len(delta) == 0 {
			continue
		}
		frame, err := encodeSSEState(state, delta, reset)
		if err != nil {
			continue
		}
		select {
		case sub.events <- frame:
			sub.state = append(sub.state[:0], stateJSON...)
			sub.jobID = jobID
			sub.logSequence = logSequence
		default:
			delete(h.clients, sub)
			close(sub.events)
		}
	}
}

// publishSnapshotLocked 向所有订阅者分发包含任务与扫描日志增量的状态快照，慢消费者将被断开回收。
func (h *sseHub) publishSnapshotLocked(snap liveStateSnapshot) {
	stateJSON, err := snapshotBaseJSON(snap)
	if err != nil {
		return
	}
	scanKey := strconv.Itoa(snap.ScanID)
	for sub := range h.clients {
		jobDelta, jobReset := sseLogDelta(sub.jobID, sub.logSequence, snap.JobID, snap.JobLogSeq, snap.JobLogs)
		scanDelta, scanReset := sseLogDelta(strconv.Itoa(sub.scanID), sub.scanLogSequence, scanKey, snap.ScanLogSeq, snap.ScanLogs)
		if bytes.Equal(sub.state, stateJSON) && !jobReset && len(jobDelta) == 0 && !scanReset && len(scanDelta) == 0 {
			continue
		}
		frame, err := encodeLiveSSEFrame(snap, sseLogUpdate{
			JobDelta:  jobDelta,
			JobReset:  jobReset,
			ScanDelta: scanDelta,
			ScanReset: scanReset,
		})
		if err != nil {
			continue
		}
		select {
		case sub.events <- frame:
			sub.state = append(sub.state[:0], stateJSON...)
			sub.jobID = snap.JobID
			sub.logSequence = snap.JobLogSeq
			sub.scanID = snap.ScanID
			sub.scanLogSequence = snap.ScanLogSeq
		default:
			delete(h.clients, sub)
			close(sub.events)
		}
	}
}

func (h *sseHub) publishCurrent() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) == 0 {
		return
	}
	snap := captureLiveStateSnapshot(h, false)
	h.publishSnapshotLocked(snap)
}

// hasClients 返回当前是否仍有已连接的 SSE 订阅客户端。
func (h *sseHub) hasClients() bool {
	h.mu.Lock()
	n := len(h.clients)
	h.mu.Unlock()
	return n > 0
}

// hasActiveSSEWork 判断后台是否存在正在进行的扫描或上传/校验任务。
func hasActiveSSEWork() bool {
	PL.Lock()
	active := Scan.Running || AnyJobRunningLocked()
	PL.Unlock()
	return active
}

// run 运行 SSE 推送主循环：仅在存在活跃扫描/任务且有订阅者时开启 250ms 定时器，空闲期彻底停表纯事件等待。
func (h *sseHub) run(ctx context.Context) {
	var activeTicker *time.Ticker
	var tickCh <-chan time.Time
	var coalesceTimer *time.Timer
	var coalesceCh <-chan time.Time
	var lastPush time.Time

	stopTicker := func() {
		if activeTicker != nil {
			activeTicker.Stop()
			activeTicker = nil
			tickCh = nil
		}
	}
	defer stopTicker()

	syncTicker := func() {
		if h.hasClients() && hasActiveSSEWork() {
			if activeTicker == nil {
				activeTicker = time.NewTicker(sseUpdateInterval)
				tickCh = activeTicker.C
			}
			return
		}
		stopTicker()
	}

	flush := func() {
		if coalesceTimer != nil {
			coalesceTimer.Stop()
			coalesceCh = nil
		}
		lastPush = time.Now()
		h.publishCurrent()
		syncTicker()
	}

	syncTicker()

	for {
		select {
		case <-ctx.Done():
			if coalesceTimer != nil {
				coalesceTimer.Stop()
			}
			stopTicker()
			h.mu.Lock()
			for sub := range h.clients {
				delete(h.clients, sub)
				close(sub.events)
			}
			h.mu.Unlock()
			return
		case <-tickCh:
			flush()
		case <-coalesceCh:
			flush()
		case <-h.notify:
			elapsed := time.Since(lastPush)
			if elapsed >= sseMinNotifyInterval {
				flush()
				continue
			}
			if coalesceCh == nil {
				wait := sseMinNotifyInterval - elapsed
				if coalesceTimer == nil {
					coalesceTimer = time.NewTimer(wait)
				} else {
					coalesceTimer.Reset(wait)
				}
				coalesceCh = coalesceTimer.C
			}
		}
	}
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, data []byte) error {
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	_, err := w.Write(data)
	if err == nil {
		flusher.Flush()
	}
	_ = controller.SetWriteDeadline(time.Time{})
	return err
}

// serveEvents streams a shared status snapshot. Each response only writes its
// own buffered events; a slow browser is evicted after its queue fills.
func serveEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method Not Allowed"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming is not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if writeSSEFrame(w, flusher, []byte("retry: 2000\n\n")) != nil {
		return
	}

	events, unsubscribe, err := dashboardSSE.subscribe()
	if err != nil {
		return
	}
	defer unsubscribe()

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()

	// Deliver the initial full live snapshot even when the request context is
	// already closing; this also makes initialization deterministic in tests.
	initial, open := <-events
	if !open || writeSSEFrame(w, flusher, initial) != nil {
		return
	}
	heartbeat.Reset(sseHeartbeatInterval)

	for {
		select {
		case <-r.Context().Done():
			return
		case frame, open := <-events:
			if !open || writeSSEFrame(w, flusher, frame) != nil {
				return
			}
			heartbeat.Reset(sseHeartbeatInterval)
		case <-heartbeat.C:
			if writeSSEFrame(w, flusher, []byte(": keep-alive\n\n")) != nil {
				return
			}
		}
	}
}

// liveHTTPStateSnapshot adds the bounded log tail needed by HTTP fallback.
// It excludes metadata and the potentially large dataset list.
func liveHTTPStateSnapshot() map[string]any {
	snap := captureLiveStateSnapshot(nil, true)
	snap.Scan["log"] = tailLog(snap.ScanLogs)
	var jobValue any
	if snap.Job != nil {
		snap.Job["log"] = tailLog(snap.JobLogs)
		jobValue = snap.Job
	}
	return map[string]any{
		"scan":            snap.Scan,
		"job":             jobValue,
		"dataset_version": snap.DatasetVersion,
	}
}

// serveLogs 按需返回内存中保留的完整任务或扫描日志，供前端完整日志弹窗查看。
func serveLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method Not Allowed"})
		return
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))

	PL.Lock()
	curJ := selectCurrentJobLocked()
	jobID := ""
	jobCount := 0
	jobDone := true
	jobT0 := 0.0
	if curJ != nil {
		jobID = curJ.ID
		jobCount = len(curJ.Log)
		jobDone = curJ.Done
		jobT0 = curJ.T0
	}
	scanID := Scan.ID
	scanCount := len(Scan.Log)
	scanRunning := Scan.Running
	scanT0 := Scan.T0

	if source != "job" && source != "scan" {
		switch {
		case curJ != nil && !jobDone:
			source = "job"
		case scanRunning:
			source = "scan"
		case scanCount > 0 && jobCount == 0:
			source = "scan"
		case jobCount > 0 && scanCount == 0:
			source = "job"
		case scanT0 >= jobT0 && scanCount > 0:
			source = "scan"
		default:
			source = "job"
		}
	}

	lines := []string{}
	if source == "scan" {
		if scanCount > 0 {
			lines = append([]string(nil), Scan.Log...)
		}
	} else if curJ != nil && jobCount > 0 {
		lines = append([]string(nil), curJ.Log...)
	}
	PL.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"source":     source,
		"job_id":     jobID,
		"scan_id":    scanID,
		"job_count":  jobCount,
		"scan_count": scanCount,
		"limit":      sseLogHistoryLimit,
		"lines":      lines,
	})
}
