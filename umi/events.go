package umi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

const (
	sseUpdateInterval    = 500 * time.Millisecond
	sseMinNotifyInterval = 500 * time.Millisecond
	sseHeartbeatInterval = 15 * time.Second
	sseClientBuffer      = 8
	sseWriteTimeout      = 10 * time.Second
	sseLogLimit          = 250
	sseLogHistoryLimit   = 1500
)

type sseSubscriber struct {
	events      chan []byte
	state       []byte
	jobID       string
	logSequence uint64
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

// buildLiveStateSnapshot 组装实时推送所需的精简状态快照，按需复制日志切片以降低锁内分配。
func buildLiveStateSnapshot(h *sseHub, alwaysCopyLogs bool) (map[string]any, string, uint64, []string) {
	scan := ScanView()

	PL.Lock()
	current := selectCurrentJobLocked()
	var jobID, action string
	var done bool
	var logSequence uint64
	var logs []string
	if current != nil {
		jobID = current.ID
		action = current.Action
		done = current.Done
		logSequence = current.logSequence
		if alwaysCopyLogs || (h != nil && h.needsLogsLocked(jobID, logSequence)) {
			logs = append([]string(nil), current.Log...)
		}
	}
	PL.Unlock()

	var jobValue any
	if current != nil {
		jobValue = map[string]any{
			"id":     jobID,
			"action": action,
			"done":   done,
			"prog":   ProgView(current),
		}
	}
	return map[string]any{
		"scan":            scan,
		"job":             jobValue,
		"dataset_version": datasetRowsVersion(),
	}, jobID, logSequence, logs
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

// subscribe registers a client with its own delta baseline and an initial
// complete live snapshot. A new client cannot inherit another client's log
// cursor and therefore cannot see duplicate or missing log lines.
func (h *sseHub) subscribe() (<-chan []byte, func(), error) {
	h.mu.Lock()
	state, jobID, logSequence, logs := buildLiveStateSnapshot(h, true)
	stateJSON, err := json.Marshal(state)
	if err != nil {
		h.mu.Unlock()
		return nil, nil, err
	}
	frame, err := encodeSSEState(state, tailLog(logs), true)
	if err != nil {
		h.mu.Unlock()
		return nil, nil, err
	}
	sub := &sseSubscriber{
		events:      make(chan []byte, sseClientBuffer),
		state:       stateJSON,
		jobID:       jobID,
		logSequence: logSequence,
	}
	sub.events <- frame
	h.clients[sub] = struct{}{}
	h.mu.Unlock()

	ctx := AppCtx
	if ctx == nil {
		ctx = context.Background()
	}
	h.once.Do(func() { go h.run(ctx) })

	unsubscribe := func() {
		h.mu.Lock()
		if _, exists := h.clients[sub]; exists {
			delete(h.clients, sub)
			close(sub.events)
		}
		h.mu.Unlock()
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

func (h *sseHub) publishCurrent() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) == 0 {
		return
	}
	state, jobID, logSequence, logs := buildLiveStateSnapshot(h, false)
	h.publishLocked(state, jobID, logSequence, logs)
}

// run 运行 SSE 推送主循环，支持定时刷新与 100ms 节流合并的即时变更推送。
func (h *sseHub) run(ctx context.Context) {
	ticker := time.NewTicker(sseUpdateInterval)
	defer ticker.Stop()
	var coalesceTimer *time.Timer
	var coalesceCh <-chan time.Time
	var lastPush time.Time

	flush := func() {
		if coalesceTimer != nil {
			coalesceTimer.Stop()
			coalesceCh = nil
		}
		lastPush = time.Now()
		h.publishCurrent()
	}

	for {
		select {
		case <-ctx.Done():
			if coalesceTimer != nil {
				coalesceTimer.Stop()
			}
			h.mu.Lock()
			for sub := range h.clients {
				delete(h.clients, sub)
				close(sub.events)
			}
			h.mu.Unlock()
			return
		case <-ticker.C:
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
	state, _, _, logs := buildLiveStateSnapshot(nil, true)
	if job, ok := state["job"].(map[string]any); ok {
		job["log"] = tailLog(logs)
	}
	return state
}
