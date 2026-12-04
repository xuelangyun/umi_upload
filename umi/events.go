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

type sseSubscriberCursor struct {
	state []byte
	jobID string
	logSequence uint64
	scanID int
	scanLogSequence uint64
}

type liveStateEncoding struct {
	state []byte
	scan []byte
	job []byte
	version uint64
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

// captureLiveStateSnapshot copies live state without holding the SSE client lock.
func captureLiveStateSnapshot(cursors map[*sseSubscriber]sseSubscriberCursor, alwaysCopyLogs bool) liveStateSnapshot {
	PL.Lock()
	scan := scanViewLocked()
	delete(scan, "t1")
	delete(scan, "result")
	current := selectCurrentJobLocked()
	var progress *progViewSnapshot
	if current != nil {
		progress = snapshotProgViewLocked(current)
	}
	var jobID, action string
	var jobT0 float64
	var done bool
	var logSequence uint64
	var logs []string
	if current != nil {
		jobID, action, jobT0, done, logSequence = current.ID, current.Action, current.T0, current.Done, current.logSequence
		needLogs := alwaysCopyLogs
		if !needLogs {
			for _, cursor := range cursors {
				if cursor.jobID != jobID || cursor.logSequence != logSequence { needLogs = true; break }
			}
		}
		if needLogs { logs = append([]string(nil), current.Log...) }
	}
	scanID, scanLogSeq := Scan.ID, Scan.logSequence
	needScanLogs := alwaysCopyLogs
	if !needScanLogs {
		for _, cursor := range cursors {
			if cursor.scanID != scanID || cursor.scanLogSequence != scanLogSeq { needScanLogs = true; break }
		}
	}
	var scanLogs []string
	if needScanLogs { scanLogs = append([]string(nil), Scan.Log...) }
	PL.Unlock()

	var jobMap map[string]any
	if current != nil {
		prog := buildProgView(progress)
		delete(prog, "url")
		jobMap = map[string]any{"id": jobID, "action": action, "t0": jobT0, "done": done, "prog": prog}
	}
	return liveStateSnapshot{
		Scan: scan, Job: jobMap, DatasetVersion: datasetRowsVersion(),
		JobID: jobID, JobLogSeq: logSequence, JobLogs: logs,
		ScanID: scanID, ScanLogSeq: scanLogSeq, ScanLogs: scanLogs,
	}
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

// encodeLiveStateSnapshot serializes the unchanged state body once for all subscribers.
func encodeLiveStateSnapshot(snap liveStateSnapshot) (liveStateEncoding, error) {
	scanJSON, err := json.Marshal(snap.Scan)
	if err != nil { return liveStateEncoding{}, err }
	jobJSON, err := json.Marshal(snap.Job)
	if err != nil { return liveStateEncoding{}, err }
	stateJSON, err := json.Marshal(struct {
		Scan json.RawMessage `json:"scan"`
		Job json.RawMessage `json:"job"`
		DatasetVersion uint64 `json:"dataset_version"`
	}{scanJSON, jobJSON, snap.DatasetVersion})
	if err != nil { return liveStateEncoding{}, err }
	return liveStateEncoding{state: stateJSON, scan: scanJSON, job: jobJSON, version: snap.DatasetVersion}, nil
}

func appendSSELogFields(raw, delta []byte, reset bool) []byte {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return raw
	}
	if delta == nil {
		delta = []byte("[]")
	}
	out := make([]byte, 0, len(raw)+len(delta)+32)
	out = append(out, raw[:len(raw)-1]...)
	out = append(out, `, "log":`...)
	out = append(out, delta...)
	out = append(out, `, "log_reset":`...)
	if reset {
		out = append(out, "true"...)
	} else {
		out = append(out, "false"...)
	}
	return append(out, '}')
}

func (base liveStateEncoding) frame(update sseLogUpdate) ([]byte, error) {
	scanJSON := base.scan
	jobJSON := base.job

	if include := update.ScanReset || len(update.ScanDelta) > 0; include {
		delta := update.ScanDelta
		if delta == nil {
			delta = []string{}
		}
		encoded, err := json.Marshal(delta)
		if err != nil {
			return nil, err
		}
		scanJSON = appendSSELogFields(scanJSON, encoded, update.ScanReset)
	}
	if include := update.JobReset || len(update.JobDelta) > 0; include {
		delta := update.JobDelta
		if delta == nil {
			delta = []string{}
		}
		encoded, err := json.Marshal(delta)
		if err != nil {
			return nil, err
		}
		jobJSON = appendSSELogFields(jobJSON, encoded, update.JobReset)
	}

	frame := make([]byte, 0, len(scanJSON)+len(jobJSON)+64)
	frame = append(frame, "event: state\ndata: {\"scan\":"...)
	frame = append(frame, scanJSON...)
	frame = append(frame, ",\"job\":"...)
	frame = append(frame, jobJSON...)
	frame = append(frame, ",\"dataset_version\":"...)
	frame = strconv.AppendUint(frame, base.version, 10)
	frame = append(frame, '}', '\n', '\n')
	return frame, nil
}

func encodeLiveSSEFrame(snap liveStateSnapshot, update sseLogUpdate) ([]byte, error) {
	base, err := encodeLiveStateSnapshot(snap)
	if err != nil { return nil, err }
	return base.frame(update)
}

// subscribe registers a client with its own delta baseline and an initial
// complete live snapshot. A new client cannot inherit another client's log
// cursor and therefore cannot see duplicate or missing log lines.
func (h *sseHub) subscribe() (<-chan []byte, func(), error) {
	snap := captureLiveStateSnapshot(nil, true)
	base, err := encodeLiveStateSnapshot(snap)
	if err != nil { return nil, nil, err }
	frame, err := base.frame(sseLogUpdate{JobDelta: tailLog(snap.JobLogs), JobReset: true, ScanDelta: tailLog(snap.ScanLogs), ScanReset: true})
	if err != nil { return nil, nil, err }
	sub := &sseSubscriber{
		events: make(chan []byte, sseClientBuffer), state: base.state,
		jobID: snap.JobID, logSequence: snap.JobLogSeq, scanID: snap.ScanID, scanLogSequence: snap.ScanLogSeq,
	}
	sub.events <- frame
	h.mu.Lock()
	h.clients[sub] = struct{}{}
	h.mu.Unlock()
	ctx := AppCtx
	if ctx == nil { ctx = context.Background() }
	h.once.Do(func() { go h.run(ctx) })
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
		if emptyAfter { h.notifyChange() }
	}
	return sub.events, unsubscribe, nil
}

func (h *sseHub) snapshotSubscribers() map[*sseSubscriber]sseSubscriberCursor {
	h.mu.Lock()
	cursors := make(map[*sseSubscriber]sseSubscriberCursor, len(h.clients))
	for sub := range h.clients {
		cursors[sub] = sseSubscriberCursor{state: sub.state, jobID: sub.jobID, logSequence: sub.logSequence, scanID: sub.scanID, scanLogSequence: sub.scanLogSequence}
	}
	h.mu.Unlock()
	return cursors
}

func (h *sseHub) broadcastSnapshot(snap liveStateSnapshot, cursors map[*sseSubscriber]sseSubscriberCursor) {
	if len(cursors) == 0 { return }
	base, err := encodeLiveStateSnapshot(snap)
	if err != nil { return }
	pending := make(map[*sseSubscriber][]byte, len(cursors))
	scanKey := strconv.Itoa(snap.ScanID)
	var sharedFrame []byte
	for sub, cursor := range cursors {
		jobDelta, jobReset := sseLogDelta(cursor.jobID, cursor.logSequence, snap.JobID, snap.JobLogSeq, snap.JobLogs)
		scanDelta, scanReset := sseLogDelta(strconv.Itoa(cursor.scanID), cursor.scanLogSequence, scanKey, snap.ScanLogSeq, snap.ScanLogs)
		if bytes.Equal(cursor.state, base.state) && !jobReset && len(jobDelta) == 0 && !scanReset && len(scanDelta) == 0 {
			continue
		}

		hasLogUpdate := jobReset || len(jobDelta) > 0 || scanReset || len(scanDelta) > 0
		var frame []byte
		if !hasLogUpdate {
			if sharedFrame == nil {
				sharedFrame, err = base.frame(sseLogUpdate{})
				if err != nil {
					continue
				}
			}
			frame = sharedFrame
		} else {
			frame, err = base.frame(sseLogUpdate{
				JobDelta: jobDelta, JobReset: jobReset,
				ScanDelta: scanDelta, ScanReset: scanReset,
			})
			if err != nil {
				continue
			}
		}
		pending[sub] = frame
	}
	h.mu.Lock()
	for sub, frame := range pending {
		if _, exists := h.clients[sub]; !exists { continue }
		select {
		case sub.events <- frame:
			sub.state = base.state
			sub.jobID, sub.logSequence = snap.JobID, snap.JobLogSeq
			sub.scanID, sub.scanLogSequence = snap.ScanID, snap.ScanLogSeq
		default:
			delete(h.clients, sub)
			close(sub.events)
		}
	}
	h.mu.Unlock()
}

func (h *sseHub) publishCurrent() {
	cursors := h.snapshotSubscribers()
	if len(cursors) == 0 { return }
	snap := captureLiveStateSnapshot(cursors, false)
	h.broadcastSnapshot(snap, cursors)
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

func writeSSEFrame(w http.ResponseWriter, controller *http.ResponseController, data []byte) error {
	_ = controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	_, err := w.Write(data)
	if err == nil {
		err = controller.Flush()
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
	controller := http.NewResponseController(w)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if writeSSEFrame(w, controller, []byte("retry: 2000\n\n")) != nil {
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
	if !open || writeSSEFrame(w, controller, initial) != nil {
		return
	}
	heartbeat.Reset(sseHeartbeatInterval)

	for {
		select {
		case <-r.Context().Done():
			return
		case frame, open := <-events:
			if !open || writeSSEFrame(w, controller, frame) != nil {
				return
			}
			heartbeat.Reset(sseHeartbeatInterval)
		case <-heartbeat.C:
			if writeSSEFrame(w, controller, []byte(": keep-alive\n\n")) != nil {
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
