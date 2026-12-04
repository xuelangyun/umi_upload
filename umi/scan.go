package umi

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	CalMaxSec            = 180.0
	misplacedMKUMIPrefix = "MK_UMI 数据放在 umi_normal："
	misplacedCalibPrefix = "标定数据放在 umi_normal："
)

var (
	reHeadTime  = regexp.MustCompile(`(?m)(?:^|\s)head_time:\s*([\d.]+)`)
	reTailTime  = regexp.MustCompile(`(?m)(?:^|\s)tail_time:\s*([\d.]+)`)
	reLogTS     = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})(\.\d+)? ([+-]\d{4})\b`)
	reLogDur    = regexp.MustCompile(`操作录制时长秒=([0-9.]+)`)
	reDirDate8  = regexp.MustCompile(`^\d{8}$`)
	localDirMap = func() map[string]string {
		m := map[string]string{}
		for typ, names := range LocalDirs {
			for _, n := range names {
				m[strings.ToLower(n)] = typ
			}
		}
		return m
	}()
)

func parseShardTimes(fp string) (float64, float64, bool) {
	f, err := openScanFile(fp)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, 0, false
	}
	h, t, ok, _ := parseShardTimesFromFile(f, st.Size())
	return h, t, ok
}

// extractYAMLFloatField 在字节缓冲区中按行首或空白边界查找数值型 YAML 字段，避免构造正则与字符串分配。
func extractYAMLFloatField(buf []byte, key []byte) (float64, bool) {
	pos := 0
	for pos < len(buf) {
		idx := bytes.Index(buf[pos:], key)
		if idx < 0 {
			return 0, false
		}
		abs := pos + idx
		if abs > 0 {
			prev := buf[abs-1]
			if prev != ' ' && prev != '\t' && prev != '\n' && prev != '\r' && prev != '\f' && prev != '\v' {
				pos = abs + len(key)
				continue
			}
		}
		cur := abs + len(key)
		for cur < len(buf) && (buf[cur] == ' ' || buf[cur] == '\t' || buf[cur] == '\r' || buf[cur] == '\n') {
			cur++
		}
		numStart := cur
		for cur < len(buf) && ((buf[cur] >= '0' && buf[cur] <= '9') || buf[cur] == '.') {
			cur++
		}
		if cur > numStart {
			if val, err := strconv.ParseFloat(string(buf[numStart:cur]), 64); err == nil {
				return val, true
			}
		}
		pos = abs + len(key)
	}
	return 0, false
}

var (
	keyHeadTime = []byte("head_time:")
	keyTailTime = []byte("tail_time:")
)

// parseShardTimesFromFile 使用 4KB 栈上缓冲和零正则查找读取分片起止时间，必要时再回退整文件解析。
func parseShardTimesFromFile(f *os.File, size int64) (float64, float64, bool, bool) {
	var buf [4096]byte
	offset := size - int64(len(buf))
	if offset < 0 {
		offset = 0
	}
	n := int(size - offset)
	if n > 0 {
		if readN, err := f.ReadAt(buf[:n], offset); err == nil || (err == io.EOF && readN > 0) {
			window := buf[:readN]
			if h, ok1 := extractYAMLFloatField(window, keyHeadTime); ok1 {
				if e, ok2 := extractYAMLFloatField(window, keyTailTime); ok2 {
					return h, e, true, false
				}
			}
			// 若整文件已在 4KB 窗口内且未包含 UTF-16 空字节，无需再做二次全量读取。
			if offset == 0 && bytes.IndexByte(window, 0) < 0 {
				return 0, 0, false, false
			}
		}
	} else {
		return 0, 0, false, false
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0, false, false
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return 0, 0, false, false
	}
	full := DecodeTextBytes(raw)
	hm := reHeadTime.FindStringSubmatch(full)
	tm := reTailTime.FindStringSubmatch(full)
	if hm != nil && tm != nil {
		h, err1 := strconv.ParseFloat(hm[1], 64)
		e, err2 := strconv.ParseFloat(tm[1], 64)
		if err1 == nil && err2 == nil {
			return h, e, true, true
		}
	}
	return 0, 0, false, true
}

// SessionSig computes a lightweight directory signature: root_mtime_ns:subdir_count:newest_subdir_mtime_ns.
func SessionSig(src string) string {
	return sessionSignature(src, nil)
}

// sessionSignature reuses entries already read by discovery when available.
func sessionSignature(src string, rootEntries []os.DirEntry) string {
	dir, err := openScanDirectory(src, rootEntries)
	if err != nil {
		return ""
	}
	defer dir.close()

	rootMtime, err := dir.modTime()
	if err != nil {
		return ""
	}

	n := 0
	var newest int64
	for _, e := range dir.entries() {
		if !e.IsDir() {
			continue
		}
		n++
		if mtime, ierr := dir.entryModTime(e); ierr == nil && mtime > newest {
			newest = mtime
		}
	}
	return fmt.Sprintf("%d:%d:%d", rootMtime, n, newest)
}

type SessionStats struct {
	Size     int64
	Slices   int
	Duration float64
	Start    string
	End      string
}

// statsTiming 记录单个会话统计期间的目录遍历与分片 YAML 解析耗时和数量。
type statsTiming struct {
	DirWalk       time.Duration
	ShardYAML     time.Duration
	DirCount      int
	FileCount     int
	ShardFiles    int
	ShardFallback int
}

func Stats(src, name string, shards bool) SessionStats {
	st, _ := statsWithTiming(src, name, shards, nil)
	return st
}

// statsWithEntries accepts the root listing discovered by FindSessions.
// Nested directories are read once as they are traversed.
func statsWithEntries(src, name string, shards bool, rootEntries []os.DirEntry) SessionStats {
	st, _ := statsWithTiming(src, name, shards, rootEntries)
	return st
}

// statsWithTiming 按文件系统正序遍历会话目录并拆分统计目录遍历与分片 YAML 解析开销。
func statsWithTiming(src, name string, shards bool, rootEntries []os.DirEntry) (SessionStats, statsTiming) {
	started := time.Now()
	var detail statsTiming
	var totalSize int64
	slices := 0
	var minHead, maxTail float64
	hasHead := false
	dur := 0.0

	type stackItem struct {
		dir     string
		depth   int
		entries []os.DirEntry
	}
	stack := []stackItem{{dir: src, depth: 0, entries: rootEntries}}
	shardPre := name + "_"
	var subDirs []string

	for len(stack) > 0 {
		if AppCtx.Err() != nil {
			return SessionStats{}, statsTiming{}
		}
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		dir, err := openScanDirectory(cur.dir, cur.entries)
		if err != nil {
			continue
		}
		detail.DirCount++
		subDirs = subDirs[:0]

		cancelled := false
		for _, e := range dir.entries() {
			if AppCtx.Err() != nil {
				cancelled = true
				break
			}
			en := e.Name()
			if e.IsDir() {
				if en != "_pipeline" {
					subDirs = append(subDirs, filepath.Join(cur.dir, en))
				}
				continue
			}
			// Keep the original DirEntry type check: on filesystems that report
			// DT_UNKNOWN this preserves the old Info() behavior for symlinks.
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if Markers[en] {
				continue
			}
			size, err := dir.entrySize(e)
			if err != nil {
				continue
			}
			detail.FileCount++
			totalSize += size
			if shards && cur.depth == 1 && strings.HasSuffix(en, ".yaml") && strings.HasPrefix(en, shardPre) {
				slices++
				detail.ShardFiles++
				yamlStarted := time.Now()
				if file, openErr := dir.openEntry(e); openErr == nil {
					h, t, ok, fb := parseShardTimesFromFile(file, size)
					_ = file.Close()
					if fb {
						detail.ShardFallback++
					}
					if ok {
						if !hasHead || h < minHead {
							minHead = h
						}
						if !hasHead || t > maxTail {
							maxTail = t
						}
						hasHead = true
						if t > h {
							dur += t - h
						}
					}
				}
				detail.ShardYAML += time.Since(yamlStarted)
			}
		}
		dir.close()
		if cancelled {
			return SessionStats{}, statsTiming{}
		}
		// 逆序压栈，使下一轮按枚举正序弹出，贴合 SSD 顺序扫描局部性。
		for i := len(subDirs) - 1; i >= 0; i-- {
			stack = append(stack, stackItem{dir: subDirs[i], depth: cur.depth + 1})
		}
	}

	totalElapsed := time.Since(started)
	if totalElapsed > detail.ShardYAML {
		detail.DirWalk = totalElapsed - detail.ShardYAML
	}
	var startStr, endStr string
	if hasHead {
		startStr = FmtTS(minHead)
		endStr = FmtTS(maxTail)
	}
	return SessionStats{
		Size:     totalSize,
		Slices:   slices,
		Duration: math.Round(dur*100) / 100,
		Start:    startStr,
		End:      endStr,
	}, detail
}

// readScanText 使用扫描期顺序预读标志读取文本配置文件并解码编码。
func readScanText(path string) (string, error) {
	f, err := openScanFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	return DecodeTextBytes(raw), nil
}

func ReadConf(src, fmtName string) map[string]any {
	spec, ok := Formats[fmtName]
	if !ok {
		return map[string]any{}
	}
	p := filepath.Join(src, filepath.FromSlash(spec.Conf))
	txt, err := readScanText(p)
	if err != nil {
		return map[string]any{}
	}
	m := ParseSimpleYAML(txt)
	if m == nil {
		return map[string]any{}
	}
	return m
}

// Txt converts a YAML config value into string: nil -> "", list -> joined by "、", scalar -> string.
func Txt(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var parts []string
		for _, item := range x {
			if item == nil {
				continue
			}
			parts = append(parts, fmt.Sprint(item))
		}
		return strings.Join(parts, "、")
	case []string:
		return strings.Join(x, "、")
	default:
		return fmt.Sprint(x)
	}
}

func parseLogEpoch(line string) (float64, bool) {
	m := reLogTS.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	frac := m[2]
	if frac == "" {
		frac = ".0"
	}
	t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700", m[1]+frac+" "+m[3])
	if err != nil {
		return 0, false
	}
	return float64(t.UnixNano()) / 1e9, true
}

func UMILogTimes(src string) (start *float64, end *float64, dur *float64) {
	if AppCtx.Err() != nil {
		return nil, nil, nil
	}
	p := filepath.Join(src, "metadata", "recording.log")
	text, err := ReadText(p)
	if err != nil {
		return nil, nil, nil
	}
	for _, line := range strings.Split(text, "\n") {
		if AppCtx.Err() != nil {
			return nil, nil, nil
		}
		line = strings.TrimRight(line, "\r")
		if start == nil && strings.Contains(line, " INFO 录制开始") {
			if ep, ok := parseLogEpoch(line); ok {
				v := ep
				start = &v
			}
		} else if strings.Contains(line, " INFO 停止录制") {
			if ep, ok := parseLogEpoch(line); ok {
				v := ep
				end = &v
			}
		}
		if dm := reLogDur.FindStringSubmatch(line); dm != nil {
			if d, err := strconv.ParseFloat(dm[1], 64); err == nil && d > 0 {
				v := d
				dur = &v
			}
		}
	}
	if (dur == nil || *dur <= 0) && start != nil && end != nil && *end > *start {
		d := *end - *start
		dur = &d
	}
	if dur != nil && *dur <= 0 {
		dur = nil
	}
	return start, end, dur
}

func csvFirstLast(fp string) (head, first, last string, ok bool) {
	f, err := os.Open(fp)
	if err != nil {
		return "", "", "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return "", "", "", false
	}
	headBuf := make([]byte, minInt64(st.Size(), 4096))
	n, _ := f.Read(headBuf)
	lines := bytes.Split(headBuf[:n], []byte{'\n'})
	if len(lines) < 2 {
		return "", "", "", false
	}
	head = strings.TrimSpace(string(lines[0]))
	first = strings.TrimSpace(string(lines[1]))

	tailOff := st.Size() - 4096
	if tailOff < 0 {
		tailOff = 0
	}
	tailBuf := make([]byte, st.Size()-tailOff)
	if _, err := f.ReadAt(tailBuf, tailOff); err != nil && err != io.EOF {
		return "", "", "", false
	}
	tailLines := bytes.Split(tailBuf, []byte{'\n'})
	for i := len(tailLines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(string(tailLines[i]))
		if s != "" {
			last = s
			break
		}
	}
	return head, first, last, true
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func UMIFrameTimes(src string) (*float64, *float64) {
	return umiFrameTimes(src, nil)
}

// umiFrameTimes reuses the session root listing collected during discovery.
func umiFrameTimes(src string, rootEntries []os.DirEntry) (*float64, *float64) {
	entries := rootEntries
	if entries == nil {
		var err error
		entries, err = os.ReadDir(src)
		if err != nil {
			return nil, nil
		}
	}
	var loMin, hiMax float64
	found := false
	for _, d := range entries {
		if AppCtx.Err() != nil {
			return nil, nil
		}
		if !d.IsDir() || d.Name() == "metadata" {
			continue
		}
		subPath := filepath.Join(src, d.Name())
		files, serr := os.ReadDir(subPath)
		if serr != nil {
			continue
		}
		for _, f := range files {
			if AppCtx.Err() != nil {
				return nil, nil
			}
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".frames.csv") {
				continue
			}
			head, first, last, ok := csvFirstLast(filepath.Join(subPath, f.Name()))
			if !ok || first == "" || last == "" || last == head {
				continue
			}
			cols := strings.Split(head, ",")
			expIdx := -1
			for idx, c := range cols {
				if strings.TrimSpace(c) == "exposure_ns" {
					expIdx = idx
					break
				}
			}
			if expIdx < 0 {
				continue
			}
			fCols := strings.Split(first, ",")
			lCols := strings.Split(last, ",")
			if expIdx >= len(fCols) || expIdx >= len(lCols) {
				continue
			}
			ns1, err1 := strconv.ParseInt(strings.TrimSpace(fCols[expIdx]), 10, 64)
			ns2, err2 := strconv.ParseInt(strings.TrimSpace(lCols[expIdx]), 10, 64)
			if err1 != nil || err2 != nil {
				continue
			}
			s1 := float64(ns1) / 1e9
			s2 := float64(ns2) / 1e9
			if !found || s1 < loMin {
				loMin = s1
			}
			if !found || s2 > hiMax {
				hiMax = s2
			}
			found = true
		}
	}
	if !found {
		return nil, nil
	}
	return &loMin, &hiMax
}

func UMITimes(src, name string) (duration float64, startStr string, endStr string) {
	return umiTimes(src, name, nil)
}

func umiTimes(src, name string, rootEntries []os.DirEntry) (duration float64, startStr string, endStr string) {
	ls, le, ld := UMILogTimes(src)
	var startSec, endSec float64
	var dur float64
	if ld != nil && *ld > 0 {
		dur = *ld
		if ls != nil {
			startSec = *ls
		}
		if le != nil {
			endSec = *le
		} else if ls != nil {
			endSec = *ls + dur
		}
	} else {
		fs, fe := umiFrameTimes(src, rootEntries)
		if fs != nil && fe != nil && *fe >= *fs {
			startSec = *fs
			endSec = *fe
			dur = *fe - *fs
		}
	}
	if startSec <= 0 {
		if m := UmiV3Re.FindStringSubmatch(name); m != nil {
			if t, err := time.ParseInLocation("20060102150405", m[1]+m[2], TZ); err == nil {
				startSec = float64(t.Unix())
			}
		}
	}
	return math.Round(dur*100) / 100, FmtTS(startSec), FmtTS(endSec)
}

func LocalPRT(src string) (string, string) {
	prefix, parts := splitPathComponents(src)
	return localPRTFromParts(prefix, parts, src)
}

func localPRTFromParts(prefix string, parts []string, src string) (string, string) {
	for i := len(parts) - 2; i >= 0; i-- {
		if PRTRe.MatchString(parts[i]) {
			return parts[i], joinPathComponents(prefix, parts[:i+1], src)
		}
	}
	for i := len(parts) - 2; i >= 0; i-- {
		if m := PRTContainRe.FindStringSubmatch(parts[i]); m != nil {
			norm := fmt.Sprintf("PRT_%s_room%s", strings.ToUpper(m[1]), m[2])
			return norm, joinPathComponents(prefix, parts[:i+1], src)
		}
	}
	if len(parts) >= 1 {
		return "", joinPathComponents(prefix, parts[:len(parts)-1], src)
	}
	return "", filepath.Dir(src)
}

// DeviceDir extracts the folder immediately under umi_normal / umi_calibration unless it is an 8-digit date or PRT_* room folder.
func DeviceDir(src string) string {
	_, parts := splitPathComponents(src)
	return deviceDirFromParts(parts)
}

func deviceDirFromParts(parts []string) string {
	for i := len(parts) - 2; i >= 0; i-- {
		if _, isTypeDir := localDirMap[strings.ToLower(parts[i])]; isTypeDir {
			if i+1 < len(parts)-1 {
				cand := parts[i+1]
				if _, isDate := isDateDirName(cand); isDate || PRTRe.MatchString(cand) || PRTContainRe.MatchString(cand) {
					return ""
				}
				return cand
			}
			return ""
		}
	}
	return ""
}

func mmss(sec float64) string {
	s := int(math.Round(sec))
	if s < 0 {
		s = 0
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

func CalibReasons(duration float64, slices int, task string, declared string) []string {
	out := []string{}
	if duration > 0 && duration < CalMaxSec {
		out = append(out, fmt.Sprintf("时长 %s < 3 分钟", mmss(duration)))
	}
	if strings.Contains(task, "标定") {
		out = append(out, "任务名含「标定」")
	}
	if declared != "" {
		out = append(out, declared)
	}
	return out
}

func relID(rel string) string {
	sum := sha1.Sum([]byte(rel))
	return hex.EncodeToString(sum[:])[:12]
}

// inspectTiming 记录单个会话统计阶段的子项耗时与扫描量明细。
type inspectTiming struct {
	Name          string
	Total         time.Duration
	Sig           time.Duration
	Conf          time.Duration
	Stats         time.Duration
	DirWalk       time.Duration
	ShardYAML     time.Duration
	UMI           time.Duration
	DirCount      int
	FileCount     int
	ShardFiles    int
	ShardFallback int
	Cached        bool
}

// Inspect builds a DatasetRecord from a discovered DatasetMeta, reusing cached stats when SessionSig matches.
func Inspect(ds *DatasetMeta, prev *DatasetRecord, pad bool) *DatasetRecord {
	rec, _ := inspectWithTiming(ds, prev, pad)
	return rec
}

// inspectWithTiming 统计单个会话信息并返回各子步骤耗时，供扫描耗时分析汇总。
func inspectWithTiming(ds *DatasetMeta, prev *DatasetRecord, pad bool) (*DatasetRecord, inspectTiming) {
	if ds == nil || AppCtx.Err() != nil {
		return nil, inspectTiming{}
	}
	inspectStarted := time.Now()
	src := ds.Source
	rootEntries := ds.entries
	ds.entries = nil // release the discovery listing after this dataset is inspected
	sigStarted := time.Now()
	sig := sessionSignature(src, rootEntries)
	sigElapsed := time.Since(sigStarted)
	if AppCtx.Err() != nil {
		return nil, inspectTiming{}
	}
	fmtName := ds.Fmt
	if fmtName == "" {
		fmtName = FmtOfName(ds.Name)
		if fmtName == "" {
			fmtName = "isuit"
		}
	}

	var rec DatasetRecord
	confElapsed := time.Duration(0)
	statsElapsed := time.Duration(0)
	var stDetail statsTiming
	umiElapsed := time.Duration(0)
	if prev != nil && sig != "" && prev.Sig == sig {
		rec = *prev
		rec.Cached = true
	} else if ds.Type == "MK_MK" {
		statsStarted := time.Now()
		var st SessionStats
		st, stDetail = statsWithTiming(src, ds.Name, false, rootEntries)
		statsElapsed = time.Since(statsStarted)
		if AppCtx.Err() != nil {
			return nil, inspectTiming{}
		}
		task := ""
		startStr := ""
		if m := MKSessionRe.FindStringSubmatch(ds.Name); m != nil {
			if t, terr := time.ParseInLocation("20060102150405", m[1]+m[2], TZ); terr == nil {
				startStr = t.Format("2006-01-02 15:04:05")
			}
			if len(ds.Name) > 16 && ds.Name[15] == '_' {
				task = ds.Name[16:]
			}
		}
		rec = DatasetRecord{
			Task:   task,
			Slices: 0,
			Size:   st.Size,
			Start:  startStr,
			Cached: false,
		}
	} else {
		confStarted := time.Now()
		conf := ReadConf(src, fmtName)
		confElapsed = time.Since(confStarted)
		if AppCtx.Err() != nil {
			return nil, inspectTiming{}
		}
		statsStarted := time.Now()
		var st SessionStats
		st, stDetail = statsWithTiming(src, ds.Name, fmtName == "isuit", rootEntries)
		statsElapsed = time.Since(statsStarted)
		if AppCtx.Err() != nil {
			return nil, inspectTiming{}
		}
		if fmtName == "umi_v3" {
			umiStarted := time.Now()
			st.Duration, st.Start, st.End = umiTimes(src, ds.Name, rootEntries)
			umiElapsed = time.Since(umiStarted)
		}

		purpose := Txt(conf["record_purpose"])
		ltype := Txt(conf["location_type"])
		declared := ""
		if purpose == "Start" || purpose == "End" || purpose == "Calibration" {
			declared = "record_purpose=" + purpose
		} else if ltype == "标定" {
			declared = "位置类型=标定"
		}

		task := Txt(conf["task_name"])
		if task == "" {
			task = Txt(conf["sub_task"])
		}
		if fmtName == "umi_v3" {
			tn := strings.TrimSpace(Txt(conf["task_name"]))
			tt := strings.TrimSpace(Txt(conf["task_title"]))
			var both []string
			if tn != "" {
				both = append(both, tn)
			}
			if tt != "" {
				both = append(both, tt)
			}
			if len(both) > 0 {
				task = strings.Join(both, " / ")
			} else {
				task = Txt(conf["sub_task"])
			}
		}

		reasons := CalibReasons(st.Duration, st.Slices, task, declared)
		misplaced := ""
		if fmtName != "umi_v3" {
			if ds.Type == "normal" {
				// 显式标定优先，其次判定任务名含 UMI 移入 MK_UMI，最后再按时长等条件判定为标定。
				if strings.Contains(task, "标定") || declared != "" {
					misplaced = misplacedCalibPrefix + strings.Join(reasons, "；")
				} else if strings.Contains(strings.ToUpper(task), "UMI") {
					misplaced = misplacedMKUMIPrefix + "任务名含「UMI」"
				} else if len(reasons) > 0 {
					misplaced = misplacedCalibPrefix + strings.Join(reasons, "；")
				}
			} else if ds.Type == "calibration" && len(reasons) == 0 {
				misplaced = "常规数据放在 umi_calibration"
			}
		}

		devSN := Txt(conf["device_SN"])
		rec = DatasetRecord{
			DeviceSN:  devSN,
			Task:      task,
			SubTask:   Txt(conf["sub_task"]),
			Purpose:   purpose,
			Operator:  Txt(conf["record_operator"]),
			Location:  Txt(conf["record_location"]),
			Slices:    st.Slices,
			Size:      st.Size,
			Duration:  st.Duration,
			Start:     st.Start,
			End:       st.End,
			Misplaced: misplaced,
			Cached:    false,
		}
	}

	rel := RelOf(ds.RawURI)
	if pad {
		rel = PadRoom(rel)
	}
	// Parse the source path once and reuse its components for all derived fields.
	pathPrefix, parts := splitPathComponents(src)
	prtLocal, prtDir := localPRTFromParts(pathPrefix, parts, src)
	dev := deviceDirFromParts(parts)
	if dev == "" && fmtName != "umi_v3" && ds.Type != "MK_MK" {
		if len(rec.DeviceSN) >= 4 {
			dev = rec.DeviceSN[len(rec.DeviceSN)-4:]
		} else {
			dev = rec.DeviceSN
		}
	}

	dirDate := ""
	for _, p := range parts {
		if reDirDate8.MatchString(p) {
			dirDate = p
			break
		}
		if d, ok := isDateDirName(p); ok {
			dirDate = strings.ReplaceAll(d, "-", "")
			break
		}
	}

	room := ""
	relParts := strings.Split(rel, "/")
	if len(relParts) >= 2 {
		room = relParts[1]
	}

	rec.ID = relID(rel)
	rec.Rel = rel
	rec.Name = ds.Name
	rec.Type = ds.Type
	rec.Source = src
	rec.CapDate = ds.CaptureDate
	rec.DirDate = dirDate
	rec.Device = dev
	rec.Room = room
	rec.PRTLocal = prtLocal
	rec.PRTDir = prtDir
	rec.Sig = sig

	elapsed := time.Since(inspectStarted)
	return &rec, inspectTiming{
		Name:          ds.Name,
		Total:         elapsed,
		Sig:           sigElapsed,
		Conf:          confElapsed,
		Stats:         statsElapsed,
		DirWalk:       stDetail.DirWalk,
		ShardYAML:     stDetail.ShardYAML,
		UMI:           umiElapsed,
		DirCount:      stDetail.DirCount,
		FileCount:     stDetail.FileCount,
		ShardFiles:    stDetail.ShardFiles,
		ShardFallback: stDetail.ShardFallback,
		Cached:        rec.Cached,
	}
}

type FoundTypeDir struct {
	Type string
	Path string
}

func FindDirs(root string, maxDepth int) []FoundTypeDir {
	base := strings.ToLower(filepath.Base(root))
	if typ, ok := localDirMap[base]; ok {
		return []FoundTypeDir{{Type: typ, Path: root}}
	}
	var out []FoundTypeDir
	var walk func(p string, d int)
	walk = func(p string, d int) {
		if AppCtx.Err() != nil {
			return
		}
		entries, _, err := readDirDirectories(p, false)
		if err != nil {
			return
		}
		for _, e := range entries {
			if AppCtx.Err() != nil {
				return
			}
			en := e.Name()
			low := strings.ToLower(en)
			if typ, ok := localDirMap[low]; ok {
				out = append(out, FoundTypeDir{Type: typ, Path: filepath.Join(p, en)})
			} else if d < maxDepth && !strings.HasPrefix(en, ".") && !strings.HasPrefix(en, "$") && !SkipDirs[low] {
				walk(filepath.Join(p, en), d+1)
			}
		}
	}
	walk(root, 0)
	return out
}

type RowWarnings struct {
	DateWarn string `json:"date_warn"`
	RoomBad  string `json:"room_bad"`
	RoomDiff string `json:"room_diff"`
	PRTWarn  string `json:"prt_warn"`
	DevDiff  string `json:"dev_diff"`
}

func RowInfo(r *DatasetRecord) RowWarnings {
	capDate := r.CapDate
	dw := ""
	if r.DirDate != "" && r.DirDate != strings.ReplaceAll(capDate, "-", "") {
		yymmdd, _ := ToYYMMDD(capDate)
		dw = fmt.Sprintf("目录日期 %s 与 session 目录名日期 %s 不一致（上传路径按 session 日期 raw_data_%s）", r.DirDate, capDate, yymmdd)
	}
	bad := ""
	if !RoomOKRe.MatchString(r.Room) {
		bad = fmt.Sprintf("房间 %s 不是 3 位房间号格式，应为 %s（可点击打开文件夹改名后重新扫描，或扫描时勾选「补零」）", r.Room, PadRoom(r.Room))
	}
	diff := ""
	if r.PRTLocal != "" && r.PRTLocal != r.Room {
		diff = fmt.Sprintf("OSS 路径使用 %s，本地目录是 %s", r.Room, r.PRTLocal)
	}
	dd := ""
	sn4 := r.DeviceSN
	if len(sn4) > 4 {
		sn4 = sn4[len(sn4)-4:]
	}
	if sn4 != "" && !strings.EqualFold(r.Device, sn4) && FmtOfName(r.Name) != "umi_v3" {
		dd = fmt.Sprintf("设备文件夹 %s 与设备SN %s 的后 4 位 %s 不一致（文件夹名可能写错，设备列取的是文件夹名）", r.Device, r.DeviceSN, sn4)
	}
	return RowWarnings{
		DateWarn: dw,
		RoomBad:  bad,
		RoomDiff: diff,
		PRTWarn:  diff,
		DevDiff:  dd,
	}
}

func scanViewLocked() map[string]any {
	sc := Scan
	elapsed := 0.0
	if sc.T0 > 0 {
		endT := sc.T1
		if sc.Running {
			endT = nowSec()
		}
		if endT > sc.T0 {
			elapsed = math.Round((endT-sc.T0)*10) / 10
		}
	}
	return map[string]any{
		"id": sc.ID, "running": sc.Running, "stage": sc.Stage,
		"done": sc.Done, "total": sc.Total, "t0": sc.T0,
		"t1": sc.T1, "result": sc.Result, "elapsed": elapsed,
	}
}

func ScanView() map[string]any {
	PL.Lock()
	view := scanViewLocked()
	PL.Unlock()
	return view
}

type ScanOpts struct {
	City string
	Room string
	Full bool
	Pad  bool
}

func uniqueScanRecords(recs []*DatasetRecord) (map[string]*DatasetRecord, []*DatasetRecord, []string) {
	seen := make(map[string]*DatasetRecord, len(recs))
	ordered := make([]*DatasetRecord, 0, len(recs))
	var problems []string
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		if previous, exists := seen[rec.ID]; exists {
			problems = append(problems, fmt.Sprintf("重复数据集(同一 OSS 路径): %s 与 %s", previous.Source, rec.Source))
			continue
		}
		seen[rec.ID] = rec
		ordered = append(ordered, rec)
	}
	return seen, ordered, problems
}

// ScanLog 向当前扫描状态追加一条带时间戳的网页运行日志。
func ScanLog(text string) {
	ts := time.Now().In(TZ).Format("15:04:05")
	line := fmt.Sprintf("[%s] [扫描] %s", ts, text)
	PL.Lock()
	Scan.Log = append(Scan.Log, line)
	Scan.logSequence++
	if len(Scan.Log) > sseLogHistoryLimit {
		Scan.Log = append([]string(nil), Scan.Log[len(Scan.Log)-sseLogHistoryLimit:]...)
	}
	PL.Unlock()
}

// ScanLogTail 复制并返回当前扫描日志末尾（受 sseLogLimit 限制）。
func ScanLogTail() []string {
	PL.Lock()
	lines := tailLog(Scan.Log)
	PL.Unlock()
	return lines
}

// formatScanDuration 将扫描阶段耗时格式化为紧凑可读的毫秒或秒文本。
func formatScanDuration(d time.Duration) string {
	if d <= 0 {
		return "0ms"
	}
	if d < time.Millisecond {
		return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Round(time.Millisecond)/time.Millisecond)
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}

// scanPercent 计算部分耗时占总耗时的百分比（0-100）。
func scanPercent(part time.Duration, total time.Duration) float64 {
	if total <= 0 || part <= 0 {
		return 0
	}
	return float64(part) * 100 / float64(total)
}

func RunScan(opts ScanOpts, roots []string) {
	var res *ScanResult
	defer func() {
		PL.Lock()
		Scan.Running = false
		Scan.Stage = "完成"
		Scan.T1 = nowSec()
		Scan.Result = res
		PL.Unlock()
		NotifySSE()
	}()

	scanStarted := time.Now()
	modeLabel := "增量缓存"
	if opts.Full {
		modeLabel = "完整重算"
	}
	cfg := ApplyCfg()
	city := strings.TrimSpace(opts.City)
	room := strings.TrimSpace(opts.Room)
	hasOv := city != "" && room != ""
	var optFlags []string
	if opts.Pad {
		optFlags = append(optFlags, "补零")
	}
	if hasOv {
		optFlags = append(optFlags, fmt.Sprintf("覆盖PRT=%s/%s", city, room))
	}
	extraOpt := ""
	if len(optFlags) > 0 {
		extraOpt = " · " + strings.Join(optFlags, " · ")
	}
	ScanLog(fmt.Sprintf("▶ [开始] 根目录 %d 个（%s%s）", len(roots), modeLabel, extraOpt))

	var problems []string
	if (city != "" || room != "") && !hasOv {
		problems = append(problems, "城市和房间号需同时填写才会覆盖本地路径里的 PRT 目录，已忽略")
	}

	var routes []RouteSpec
	var normalDirs []string
	findStarted := time.Now()
	for i, r := range roots {
		if AppCtx.Err() != nil {
			return
		}
		PL.Lock()
		Scan.Stage = fmt.Sprintf("查找目录 %d/%d", i+1, len(roots))
		PL.Unlock()

		var found []FoundTypeDir
		if st, err := os.Stat(r); err == nil && st.IsDir() {
			found = FindDirs(r, 3)
		}
		if len(found) == 0 {
			problems = append(problems, fmt.Sprintf("%s 下（3 层内）没有 umi_normal / umi_calibration / MK_UMI / MK_MK", r))
			continue
		}
		for _, fd := range found {
			if fd.Type == "normal" {
				normalDirs = append(normalDirs, fd.Path)
			}
			rs := RouteSpec{Type: fd.Type, Path: fd.Path}
			if hasOv {
				rs.City = city
				rs.Room = room
			}
			routes = append(routes, rs)
		}
	}

	findElapsed := time.Since(findStarted)
	ScanLog(fmt.Sprintf("查找目录：%s（根目录 %d，命中 %d 个类型目录）", formatScanDuration(findElapsed), len(roots), len(routes)))

	PL.Lock()
	Scan.Stage = "识别数据集"
	PL.Unlock()

	if AppCtx.Err() != nil {
		return
	}
	var metas []*DatasetMeta
	var discProbs []string
	discoverStarted := time.Now()
	if len(routes) > 0 {
		metas, discProbs = Discover(routes, cfg)
	}
	discoverElapsed := time.Since(discoverStarted)
	ScanLog(fmt.Sprintf("识别数据集：%s（发现 %d 个会话，问题 %d 个）", formatScanDuration(discoverElapsed), len(metas), len(discProbs)))
	if AppCtx.Err() != nil {
		return
	}

	PL.Lock()
	Scan.Stage = "统计会话"
	Scan.Total = len(metas)
	Scan.Done = 0
	prevBySrc := map[string]*DatasetRecord{}
	if !opts.Full {
		for _, d := range Datasets {
			prevBySrc[d.Source] = d
		}
	}
	PL.Unlock()

	sort.Slice(metas, func(i, j int) bool {
		return metas[i].Source < metas[j].Source
	})
	workers := scanWorkerCount(roots)
	recs := make([]*DatasetRecord, len(metas))
	timings := make([]inspectTiming, len(metas))
	inspectStarted := time.Now()
	poolSize := workers
	if len(metas) < poolSize {
		poolSize = len(metas)
	}
	var nextIdx atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < poolSize; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if AppCtx.Err() != nil {
					return
				}
				i := int(nextIdx.Add(1) - 1)
				if i >= len(metas) {
					return
				}
				meta := metas[i]
				r, timing := inspectWithTiming(meta, prevBySrc[meta.Source], opts.Pad)
				recs[i] = r
				timings[i] = timing
				PL.Lock()
				Scan.Done++
				PL.Unlock()
			}
		}()
	}
	wg.Wait()
	inspectElapsed := time.Since(inspectStarted)
	if AppCtx.Err() != nil {
		return
	}

	cached := 0
	var sigTotal, confTotal, dirWalkTotal, shardYAMLTotal, umiTotal time.Duration
	var dirCountTotal, fileCountTotal, shardFilesTotal, shardFallbackTotal int
	var slowTimings []inspectTiming
	for idx, r := range recs {
		timing := timings[idx]
		sigTotal += timing.Sig
		confTotal += timing.Conf
		dirWalkTotal += timing.DirWalk
		shardYAMLTotal += timing.ShardYAML
		dirCountTotal += timing.DirCount
		fileCountTotal += timing.FileCount
		shardFilesTotal += timing.ShardFiles
		shardFallbackTotal += timing.ShardFallback
		umiTotal += timing.UMI
		if timing.Total >= 100*time.Millisecond {
			slowTimings = append(slowTimings, timing)
		}
		if r != nil && r.Cached {
			cached++
			r.Cached = false
		}
	}
	freshScanned := len(recs) - cached
	ScanLog(fmt.Sprintf("统计会话：%s（共 %d 个：重算 %d · 缓存 %d，并发 %d；累计细分：签名 %s / 配置 %s / 目录遍历 %s（%d目录·%d文件） / 分片YAML %s（%d个·回退%d） / UMI时长 %s）",
		formatScanDuration(inspectElapsed), len(metas), freshScanned, cached, workers,
		formatScanDuration(sigTotal), formatScanDuration(confTotal),
		formatScanDuration(dirWalkTotal), dirCountTotal, fileCountTotal,
		formatScanDuration(shardYAMLTotal), shardFilesTotal, shardFallbackTotal,
		formatScanDuration(umiTotal)))
	if len(slowTimings) > 0 {
		sort.Slice(slowTimings, func(i, j int) bool {
			return slowTimings[i].Total > slowTimings[j].Total
		})
		limit := len(slowTimings)
		if limit > 3 {
			limit = 3
		}
		var topParts []string
		for _, item := range slowTimings[:limit] {
			topParts = append(topParts, fmt.Sprintf("%s %s（目录 %s/YAML %s/UMI %s）",
				item.Name, formatScanDuration(item.Total), formatScanDuration(item.DirWalk), formatScanDuration(item.ShardYAML), formatScanDuration(item.UMI)))
		}
		ScanLog(fmt.Sprintf("慢会话 Top%d（共 %d 个 ≥100ms）：%s", limit, len(slowTimings), strings.Join(topParts, "；")))
	}

	postStarted := time.Now()
	seen, ordered, duplicateProblems := uniqueScanRecords(recs)
	problems = append(problems, duplicateProblems...)
	over := 0
	for _, r := range ordered {
		if r.PRTLocal != "" && r.PRTLocal != r.Room {
			over++
		}
	}
	if over > 0 && hasOv {
		problems = append(problems, fmt.Sprintf("界面城市/房间覆盖了 %d 个数据集的 PRT（OSS 路径与本地目录名不同，列表里已标出）。要让路径跟随文件夹名，请清空城市/房间后重新扫描", over))
	}

	misplacedMKDirs := FindMisplacedMKDirsInNormalDirs(normalDirs)
	postElapsed := time.Since(postStarted)
	allProbs := append(append([]string{}, problems...), discProbs...)
	PL.Lock()
	Datasets = seen
	Problems = allProbs
	MisplacedMKDirs = misplacedMKDirs
	LastScanOpts = opts
	PL.Unlock()

	saveStarted := time.Now()
	saveErr := SaveDatasets(ordered)
	saveElapsed := time.Since(saveStarted)
	ScanLog(fmt.Sprintf("保存结果：%s（写入 %d 条，整理检查 %s）",
		formatScanDuration(saveElapsed), len(ordered), formatScanDuration(postElapsed)))

	overCount := 0
	if hasOv {
		overCount = over
	}
	res = &ScanResult{
		Count:      len(seen),
		Problems:   len(allProbs),
		Cached:     cached,
		Scanned:    freshScanned,
		Overridden: overCount,
	}
	if saveErr != nil {
		msg := "扫描结果已计算完成，但保存到 SQLite 失败：" + saveErr.Error()
		PL.Lock()
		Problems = append(Problems, msg)
		PL.Unlock()
		res.Problems++
		res.Error = msg
		ScanLog("✘ " + msg)
	}

	totalElapsed := time.Since(scanStarted)
	ScanLog(fmt.Sprintf("✔ 扫描完成：总耗时 %s｜阶段占比：查找目录 %s(%.0f%%) · 识别 %s(%.0f%%) · 统计 %s(%.0f%%) · 保存 %s(%.0f%%)｜会话 %d（重算 %d / 缓存 %d，问题 %d）",
		formatScanDuration(totalElapsed),
		formatScanDuration(findElapsed), scanPercent(findElapsed, totalElapsed),
		formatScanDuration(discoverElapsed), scanPercent(discoverElapsed, totalElapsed),
		formatScanDuration(inspectElapsed), scanPercent(inspectElapsed, totalElapsed),
		formatScanDuration(saveElapsed+postElapsed), scanPercent(saveElapsed+postElapsed, totalElapsed),
		len(seen), freshScanned, cached, res.Problems))
}
