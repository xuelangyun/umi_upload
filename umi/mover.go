package umi

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var typeNameCN = map[string]string{
	"normal":      "常规",
	"calibration": "标定",
	"MK_UMI":      "MK_UMI",
	"MK_MK":       "MK_MK",
}

// TargetOf 将 src 中最后一个源类型根目录段替换为目标类型目录，同时保留其余子目录层级。
// 参数 src 为源本地路径，to 为目标类型（calibration / MK_UMI / MK_MK / normal），返回目标本地路径。
func TargetOf(src string, to string) string {
	if to == "" {
		to = "calibration"
	}
	var fromTypes []string
	if to == "normal" {
		fromTypes = []string{"calibration", "MK_UMI", "MK_MK"}
	} else {
		fromTypes = []string{"normal"}
	}
	allowed := map[string]bool{}
	for _, ft := range fromTypes {
		for _, n := range LocalDirs[ft] {
			allowed[strings.ToLower(n)] = true
		}
	}
	targetDir := LocalTargetDir(to)
	if targetDir == "" {
		return ""
	}
	prefix, parts := splitPathComponents(src)
	idx := -1
	for i := 0; i < len(parts)-1; i++ {
		if allowed[strings.ToLower(parts[i])] {
			idx = i
		}
	}
	if idx < 0 {
		return ""
	}
	newParts := make([]string, len(parts))
	copy(newParts, parts)
	newParts[idx] = targetDir
	return joinPathComponents(prefix, newParts, src)
}

func NewRelOf(rec *DatasetRecord, to string) string {
	if to == "" {
		to = "calibration"
	}
	idx := strings.IndexByte(rec.Rel, '/')
	if idx < 0 {
		return TypeSubdir[to] + "/" + rec.Rel
	}
	return TypeSubdir[to] + "/" + rec.Rel[idx+1:]
}

// MovePlan 表示一条待执行或受阻的数据集/设备目录移动计划。
type MovePlan struct {
	ID      string `json:"id"`      // 移动项标识（数据集 ID 或 dir: 前缀设备目录 ID）
	Kind    string `json:"kind"`    // 移动项类型：dataset（会话目录）或 device_dir（设备目录）
	Name    string `json:"name"`    // 目录名称
	Source  string `json:"source"`  // 源本地路径
	Target  string `json:"target"`  // 目标本地路径
	To      string `json:"to"`      // 目标类型（calibration / MK_UMI / MK_MK / normal）
	Reason  string `json:"reason"`  // 判定依据说明
	Blocked string `json:"blocked"` // 阻止移动的原因，空串表示可执行
}

// AutoMoveTarget 根据错放信息判定 ISuit-V3 自动移动的目标类型（MK_UMI 或 calibration）。
// 参数 rec 为数据集记录，不属于 umi_normal 自动移动对象时返回空串。
func AutoMoveTarget(rec *DatasetRecord) string {
	if rec == nil || rec.Type != "normal" || rec.Misplaced == "" {
		return ""
	}
	if strings.HasPrefix(rec.Misplaced, misplacedMKUMIPrefix) {
		return "MK_UMI"
	}
	return "calibration"
}

// PlanOne builds a MovePlan for a dataset.
// `to == ""` means automatic ISuit-V3 misplacement mode; `to == "normal" | "calibration"` means manual UMI_v3 mode.
func PlanOne(rec *DatasetRecord, existingRels map[string]bool, to string) *MovePlan {
	var reason string
	if to == "" {
		to = AutoMoveTarget(rec)
		if to == "" {
			return nil
		}
		reason = rec.Misplaced
		if idx := strings.Index(reason, "："); idx >= 0 {
			reason = reason[idx+len("："):]
		}
	} else {
		reason = "手动选择"
	}

	src := rec.Source
	tgt := TargetOf(src, to)
	p := &MovePlan{
		ID:      rec.ID,
		Kind:    "dataset",
		Name:    rec.Name,
		Source:  src,
		Target:  tgt,
		To:      to,
		Reason:  reason,
		Blocked: "",
	}

	if reason == "手动选择" && FmtOfName(rec.Name) != "umi_v3" {
		p.Blocked = "手动移动只用于 UMI_v3 数据"
		return p
	}
	if rec.Type == to {
		p.Blocked = "已经是" + TypeLabelCN(to) + "数据"
		return p
	}
	if tgt == "" {
		missingDir := "umi_normal"
		if to == "normal" {
			missingDir = LocalTargetDir(rec.Type)
			if missingDir == "" {
				missingDir = "umi_calibration"
			}
		}
		p.Blocked = "路径里找不到 " + missingDir + " 目录"
		return p
	}
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		p.Blocked = "本地目录不存在（可能已被移动/改名，请重新扫描）"
		return p
	}
	if _, err := os.Lstat(tgt); err == nil {
		p.Blocked = "目标已存在：" + tgt
		return p
	}
	newRel := NewRelOf(rec, to)
	if existingRels == nil {
		PL.Lock()
		existingRels = make(map[string]bool, len(Datasets))
		for _, d := range Datasets {
			existingRels[d.Rel] = true
		}
		PL.Unlock()
	}
	if existingRels[newRel] {
		p.Blocked = "已存在相同 OSS 路径的数据集：" + newRel
	}
	return p
}

// DeviceDirMoveID 生成设备目录移动项的唯一标识（带 dir: 前缀）。
// 参数 src 为设备目录本地路径，返回格式化后的标识字符串。
func DeviceDirMoveID(src string) string {
	return "dir:" + relID(filepath.ToSlash(src))
}

// FindMisplacedMKDirsInNormalDirs 查找 normal 目录第一层下以 _MK 结尾的设备目录。
// 参数 normalDirs 为 umi_normal/umi_noraml 路径列表，返回去重且排序后的完整路径切片。
func FindMisplacedMKDirsInNormalDirs(normalDirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, nd := range normalDirs {
		entries, _, err := readDirDirectories(nd, false)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !IsMKDeviceDirName(name) {
				continue
			}
			full := filepath.Join(nd, name)
			st, serr := os.Lstat(full)
			if serr != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
				continue
			}
			if !seen[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	sort.Strings(out)
	return out
}

// FindMisplacedMKDirsFromRoots 从根目录列表中找出所有位于 normal 下且以 _MK 结尾的设备目录。
// 参数 roots 为数据根目录路径列表，返回设备目录完整路径切片。
func FindMisplacedMKDirsFromRoots(roots []string) []string {
	var normalDirs []string
	for _, r := range roots {
		if st, err := os.Stat(r); err == nil && st.IsDir() {
			for _, fd := range FindDirs(r, 3) {
				if fd.Type == "normal" {
					normalDirs = append(normalDirs, fd.Path)
				}
			}
		}
	}
	return FindMisplacedMKDirsInNormalDirs(normalDirs)
}

// PlanDeviceMKDir 为位于 umi_normal 下的 *_MK 设备目录构建移入 MK_MK 的移动计划。
// 参数 src 为设备目录本地路径，返回 MovePlan。
func PlanDeviceMKDir(src string) *MovePlan {
	tgt := TargetOf(src, "MK_MK")
	p := &MovePlan{
		ID:     DeviceDirMoveID(src),
		Kind:   "device_dir",
		Name:   filepath.Base(src),
		Source: src,
		Target: tgt,
		To:     "MK_MK",
		Reason: "设备名以「_MK」结尾",
	}
	if tgt == "" {
		p.Blocked = "路径里找不到 umi_normal 目录"
		return p
	}
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		p.Blocked = "本地目录不存在（可能已被移动/改名，请重新扫描）"
		return p
	}
	if _, err := os.Lstat(tgt); err == nil {
		p.Blocked = "目标已存在：" + tgt
		return p
	}
	return p
}

func Plans(ids []string, to string) []MovePlan {
	PL.Lock()
	cur := make(map[string]*DatasetRecord, len(Datasets))
	rels := make(map[string]bool, len(Datasets))
	for k, v := range Datasets {
		cur[k] = v
		rels[v.Rel] = true
	}
	PL.Unlock()

	var pick []*DatasetRecord
	if to != "" {
		for _, id := range ids {
			if r, ok := cur[id]; ok {
				pick = append(pick, r)
			}
		}
	} else {
		for _, r := range cur {
			pick = append(pick, r)
		}
	}

	out := []MovePlan{}
	for _, r := range pick {
		if p := PlanOne(r, rels, to); p != nil {
			out = append(out, *p)
		}
	}
	if to == "" {
		mkDirs := FindMisplacedMKDirsFromRoots(listRootPaths())
		PL.Lock()
		MisplacedMKDirs = mkDirs
		PL.Unlock()
		for _, dir := range mkDirs {
			if p := PlanDeviceMKDir(dir); p != nil {
				out = append(out, *p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Source < out[j].Source
	})
	return out
}

type MovedItem struct {
	ID     string `json:"id"`
	NewID  string `json:"new_id"`
	Name   string `json:"name"`
	Target string `json:"target"`
	To     string `json:"to"`
	Rescan bool   `json:"rescan"`
}

type FailedMove struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

func movedRecordFallback(rec *DatasetRecord, plan *MovePlan) *DatasetRecord {
	moved := rec.Clone()
	moved.Type = plan.To
	moved.Source = plan.Target
	moved.Rel = NewRelOf(rec, plan.To)
	moved.ID = relID(moved.Rel)
	moved.PRTLocal, moved.PRTDir = LocalPRT(plan.Target)
	moved.Device = DeviceDir(plan.Target)
	moved.Misplaced = ""
	moved.Sig = ""
	moved.Cached = false
	return moved
}

func MoveIDs(ids []string, to string) ([]MovedItem, []FailedMove) {
	moved := []MovedItem{}
	failed := []FailedMove{}
	cfg := ApplyCfg()

	dirPlans := map[string]*MovePlan{}
	if to == "" {
		mkDirs := FindMisplacedMKDirsFromRoots(listRootPaths())
		if len(mkDirs) == 0 {
			PL.Lock()
			mkDirs = append([]string(nil), MisplacedMKDirs...)
			PL.Unlock()
		}
		for _, dir := range mkDirs {
			if p := PlanDeviceMKDir(dir); p != nil {
				dirPlans[p.ID] = p
			}
		}
	}

	for index, id := range ids {
		if AppCtx.Err() != nil {
			for _, pendingID := range ids[index:] {
				failed = append(failed, FailedMove{ID: pendingID, Error: "程序正在退出，移动已中断"})
			}
			break
		}
		if strings.HasPrefix(id, "dir:") {
			if to != "" {
				failed = append(failed, FailedMove{ID: id, Name: "", Error: "设备目录仅支持自动移动到 MK_MK"})
				continue
			}
			p := dirPlans[id]
			if p == nil {
				failed = append(failed, FailedMove{ID: id, Name: "", Error: "设备目录不存在，请重新扫描"})
				continue
			}
			if p.Blocked != "" {
				failed = append(failed, FailedMove{ID: id, Name: p.Name, Error: p.Blocked})
				continue
			}
			if err := os.MkdirAll(filepath.Dir(p.Target), 0o755); err != nil {
				failed = append(failed, FailedMove{ID: id, Name: p.Name, Error: err.Error()})
				continue
			}
			if AppCtx.Err() != nil {
				failed = append(failed, FailedMove{ID: id, Name: p.Name, Error: "程序正在退出，移动已中断"})
				for _, pendingID := range ids[index+1:] {
					failed = append(failed, FailedMove{ID: pendingID, Error: "程序正在退出，移动已中断"})
				}
				break
			}
			if err := os.Rename(p.Source, p.Target); err != nil {
				failed = append(failed, FailedMove{ID: id, Name: p.Name, Error: err.Error()})
				continue
			}

			// 从待移动设备目录移除后，增量发现新移入 MK_MK 的数据集并更新内存状态。
			PL.Lock()
			filteredMK := make([]string, 0, len(MisplacedMKDirs))
			for _, d := range MisplacedMKDirs {
				if d != p.Source {
					filteredMK = append(filteredMK, d)
				}
			}
			MisplacedMKDirs = filteredMK
			scanOpts := LastScanOpts
			PL.Unlock()

			if AppCtx.Err() == nil {
				route := RouteSpec{Type: "MK_MK", Path: p.Target}
				if scanOpts.City != "" && scanOpts.Room != "" {
					route.City = scanOpts.City
					route.Room = scanOpts.Room
				}
				metas, _ := Discover([]RouteSpec{route}, cfg)
				var discovered []*DatasetRecord
				for _, m := range metas {
					if AppCtx.Err() != nil {
						break
					}
					if inspected := Inspect(m, nil, scanOpts.Pad); inspected != nil {
						inspected.Cached = false
						discovered = append(discovered, inspected)
					}
				}
				srcPrefix := filepath.Clean(p.Source) + string(filepath.Separator)
				PL.Lock()
				for k, v := range Datasets {
					cleanSrc := filepath.Clean(v.Source)
					if cleanSrc == filepath.Clean(p.Source) || strings.HasPrefix(cleanSrc, srcPrefix) {
						delete(Datasets, k)
					}
				}
				for _, nr := range discovered {
					Datasets[nr.ID] = nr
				}
				PL.Unlock()
			}

			moved = append(moved, MovedItem{
				ID:     id,
				NewID:  "",
				Name:   p.Name,
				Target: p.Target,
				To:     "MK_MK",
				Rescan: false,
			})
			continue
		}
		PL.Lock()
		rec := Datasets[id]
		PL.Unlock()
		if rec == nil {
			failed = append(failed, FailedMove{ID: id, Name: "", Error: "数据集不存在，请重新扫描"})
			continue
		}
		p := PlanOne(rec, nil, to)
		if p == nil {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: "不是可移动的数据（不在 umi_normal 或未判定为标定）"})
			continue
		}
		if p.Blocked != "" {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: p.Blocked})
			continue
		}
		if rec.Sig != "" && SessionSig(rec.Source) != rec.Sig {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: "本地内容在上次扫描后有变化（可能还在采集），请重新扫描后再移动"})
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p.Target), 0o755); err != nil {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: err.Error()})
			continue
		}
		if AppCtx.Err() != nil {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: "程序正在退出，移动已中断"})
			for _, pendingID := range ids[index+1:] {
				failed = append(failed, FailedMove{ID: pendingID, Error: "程序正在退出，移动已中断"})
			}
			break
		}
		if err := os.Rename(rec.Source, p.Target); err != nil {
			failed = append(failed, FailedMove{ID: id, Name: rec.Name, Error: err.Error()})
			continue
		}

		// The directory has moved successfully. Preserve its new in-memory
		// and SQLite identity even if shutdown cancels the follow-up inspection.
		newRec := movedRecordFallback(rec, p)
		rescan := true
		if AppCtx.Err() == nil {
			if dsMeta, merr := MakeDS(newRec, cfg); merr == nil {
				if inspected := Inspect(dsMeta, nil, false); inspected != nil {
					inspected.Cached = false
					newRec = inspected
					rescan = false
				}
			}
		}

		PL.Lock()
		delete(Datasets, id)
		Datasets[newRec.ID] = newRec
		PL.Unlock()

		moved = append(moved, MovedItem{
			ID:     id,
			NewID:  newRec.ID,
			Name:   rec.Name,
			Target: p.Target,
			To:     p.To,
			Rescan: rescan,
		})
	}

	if len(moved) > 0 {
		PL.Lock()
		recs := make([]*DatasetRecord, 0, len(Datasets))
		for _, d := range Datasets {
			recs = append(recs, d)
		}
		PL.Unlock()
		_ = SaveDatasets(recs)
	}
	return moved, failed
}
