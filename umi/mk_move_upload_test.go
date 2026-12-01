package umi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTestISuitSession 在指定分类目录下创建带自定义任务名与采集目的的 ISuit-V3 测试数据集。
// 参数 dir 为根路径、typ 为目录类型、dev 为设备目录、folder 为日期目录、prt 为房间目录、name 为会话名、taskName 为任务名、purpose 为采集目的、slices 为分片数量。
func makeTestISuitSession(t *testing.T, dir, typ, dev, folder, prt, name, taskName, purpose string, slices int) string {
	t.Helper()
	s := makeISuitSession(t, dir, typ, folder, prt, name, "tester", slices, 1795800000, "01351B7C", dev)
	conf := fmt.Sprintf("device_SN: 01351B7C\nrecord_purpose: %s\nrecord_operator: tester\nrecord_location: 测试地点\ntask_name: %s\nsub_task: 子任务\n", purpose, taskName)
	if err := os.WriteFile(filepath.Join(s, "datacollect_conf.yaml"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	// 预先遍历一次目录，确保 Windows NTFS 同步子目录索引时间戳，避免测试扫描与移动之间出现短暂元数据抖动。
	_ = Stats(s, name, true)
	return s
}

// makeTestMKSession 创建用于测试的 MK_MK 采集目录及业务文件（不含 datacollect_conf.yaml）。
// 参数 parts 为从根目录开始逐级拼接的路径段，返回创建的完整目录路径。
func makeTestMKSession(t *testing.T, parts ...string) string {
	t.Helper()
	s := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Join(s, "depth"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s, "rgb.jpg"), []byte("MK_RGB_DATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s, "depth", "0001.png"), []byte("MK_DEPTH_DATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

func resetGlobalStateForTest(t *testing.T, tmp string) {
	t.Helper()
	oldDB := DBPath
	oldCkpt := CkptDir
	oldOSS := NewOSSClientFunc
	DBPath = filepath.Join(tmp, "test.db")
	CkptDir = filepath.Join(tmp, "ckpt")
	PL.Lock()
	Datasets = map[string]*DatasetRecord{}
	Problems = []string{}
	MisplacedMKDirs = []string{}
	LastScanOpts = ScanOpts{}
	Jobs = map[string]*Job{}
	PL.Unlock()

	t.Cleanup(func() {
		CloseDB()
		DBPath = oldDB
		CkptDir = oldCkpt
		NewOSSClientFunc = oldOSS
		PL.Lock()
		Datasets = map[string]*DatasetRecord{}
		Problems = []string{}
		MisplacedMKDirs = []string{}
		LastScanOpts = ScanOpts{}
		Jobs = map[string]*Job{}
		PL.Unlock()
	})
}

func TestMKTargetOfAndPadRoom(t *testing.T) {
	gotUMI := TargetOf(`F:\data\umi_noraml\1B7C\20261127\PRT_WX_room004\ISuit-V3_2026-11-27-07-11-07`, "MK_UMI")
	wantUMI := `F:\data\MK_UMI\1B7C\20261127\PRT_WX_room004\ISuit-V3_2026-11-27-07-11-07`
	if gotUMI != wantUMI {
		t.Fatalf("TargetOf MK_UMI = %q, want %q", gotUMI, wantUMI)
	}

	gotMK := TargetOf(`F:\data\umi_noraml\1B7C_MK`, "MK_MK")
	wantMK := `F:\data\MK_MK\1B7C_MK`
	if gotMK != wantMK {
		t.Fatalf("TargetOf MK_MK = %q, want %q", gotMK, wantMK)
	}

	gotUnixMK := TargetOf("/data/umi_normal/1B7C_MK", "MK_MK")
	if gotUnixMK != "/data/MK_MK/1B7C_MK" {
		t.Fatalf("TargetOf unix MK_MK = %q, want /data/MK_MK/1B7C_MK", gotUnixMK)
	}

	padded := PadRoom("mech_mind/PRT_WX_room4/393栋301_PRT_WX_room4/2026-11-27/20261127_160927_卧室3床头柜1")
	wantPadded := "mech_mind/PRT_WX_room004/393栋301_PRT_WX_room4/2026-11-27/20261127_160927_卧室3床头柜1"
	if padded != wantPadded {
		t.Fatalf("PadRoom MK_MK = %q, want %q", padded, wantPadded)
	}
	if PadRoom("PRT_WX_room4") != "PRT_WX_room004" {
		t.Fatalf("PadRoom single segment failed: %q", PadRoom("PRT_WX_room4"))
	}
}

func TestMKScanMoveAndOSSPaths(t *testing.T) {
	tmp := t.TempDir()
	resetGlobalStateForTest(t, tmp)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	ApplyCfg()

	cli := &apiClient{
		t:       t,
		handler: NewHandler(os.DirFS(filepath.Join("..", "web"))),
	}

	dataRoot := filepath.Join(tmp, "data")
	// 1. normal 下任务名含 UMI（长/短均移往 MK_UMI）
	umiLong := makeTestISuitSession(t, dataRoot, "umi_noraml", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-11-07", "UMI抓杯子", "Normal", 8)
	umiShort := makeTestISuitSession(t, dataRoot, "umi_noraml", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-20-00", "umi桌面整理", "Normal", 1)
	// 2. normal 下显式标定（即便任务名含 UMI 也应移往 umi_calibration）
	umiCalName := makeTestISuitSession(t, dataRoot, "umi_noraml", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-30-00", "UMI标定测试", "Normal", 1)
	umiCalPurp := makeTestISuitSession(t, dataRoot, "umi_noraml", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-40-00", "UMI常规名称", "Calibration", 8)
	normShort := makeTestISuitSession(t, dataRoot, "umi_noraml", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-50-00", "普通短采集", "Normal", 1)
	// 3. normal 下以 _MK 结尾的设备目录（整体移往 MK_MK）
	mkDevInNormal := filepath.Join(dataRoot, "umi_noraml", "1B7C_MK")
	makeTestMKSession(t, mkDevInNormal, "393栋301_PRT_WX_room004", "2026-11-27", "20261127_160927_卧室3床头柜1")
	// 4. 已在 MK_UMI 与 MK_MK 下的标准目录
	makeTestISuitSession(t, dataRoot, "MK_UMI", "1CF3", "20261127", "PRT_WX_room002", "ISuit-V3_2026-11-27-16-37-43", "UMI操作", "Normal", 6)
	makeTestMKSession(t, dataRoot, "MK_MK", "2B8D_MK", "393栋301_PRT_WX_room004", "2026-11-27", "20261127_160927_卧室3床头柜1")

	cli.postJSON("/api/roots", map[string]any{"add": []string{dataRoot}})
	if scCode, _ := cli.postJSON("/api/scan", map[string]any{}); scCode != 200 {
		t.Fatalf("scan returned %d", scCode)
	}
	cli.waitScan()

	_, st := cli.getJSON("/api/state")
	if toInt64(st["mk_move_count"]) != 1 {
		t.Fatalf("expected mk_move_count=1, got %v", st["mk_move_count"])
	}
	rows := st["datasets"].([]any)
	bySource := map[string]map[string]any{}
	for _, item := range rows {
		m := item.(map[string]any)
		bySource[m["source"].(string)] = m
	}

	// 验证已有 MK_UMI 与 MK_MK 的 OSS URL 完全符合要求
	mkUMISrc := filepath.Join(dataRoot, "MK_UMI", "1CF3", "20261127", "PRT_WX_room002", "ISuit-V3_2026-11-27-16-37-43")
	wantMKUMIURL := "oss://hw-upload/raw_data/raw_data_261127/mech_umi/PRT_WX_room002/ISuit-V3_2026-11-27-16-37-43/"
	if got := bySource[mkUMISrc]["oss_url"]; got != wantMKUMIURL {
		t.Fatalf("MK_UMI oss_url = %v, want %q", got, wantMKUMIURL)
	}

	mkMKSrc := filepath.Join(dataRoot, "MK_MK", "2B8D_MK", "393栋301_PRT_WX_room004", "2026-11-27", "20261127_160927_卧室3床头柜1")
	wantMKMKURL := "oss://hw-upload/raw_data/raw_data_261127/mech_mind/PRT_WX_room004/393栋301_PRT_WX_room004/2026-11-27/20261127_160927_卧室3床头柜1/"
	if got := bySource[mkMKSrc]["oss_url"]; got != wantMKMKURL {
		t.Fatalf("MK_MK oss_url = %v, want %q", got, wantMKMKURL)
	}

	// 确认未移动前的 1B7C_MK 不会作为 normal 数据集被扫描
	for src := range bySource {
		if strings.Contains(src, "1B7C_MK") {
			t.Fatalf("1B7C_MK under umi_noraml should not be scanned as dataset before move: %s", src)
		}
	}

	// 验证移动计划
	_, mp := cli.getJSON("/api/move/plan")
	plans := mp["plans"].([]any)
	planBySrc := map[string]map[string]any{}
	var moveIDs []string
	for _, p := range plans {
		m := p.(map[string]any)
		planBySrc[m["source"].(string)] = m
		moveIDs = append(moveIDs, m["id"].(string))
	}
	if len(plans) != 6 {
		t.Fatalf("expected 6 auto move plans, got %d: %v", len(plans), plans)
	}
	if planBySrc[umiLong]["to"] != "MK_UMI" || planBySrc[umiShort]["to"] != "MK_UMI" {
		t.Fatalf("expected UMI tasks to plan -> MK_UMI: long=%v short=%v", planBySrc[umiLong], planBySrc[umiShort])
	}
	if planBySrc[umiCalName]["to"] != "calibration" || planBySrc[umiCalPurp]["to"] != "calibration" || planBySrc[normShort]["to"] != "calibration" {
		t.Fatalf("expected calibration tasks to plan -> calibration")
	}
	devPlan := planBySrc[mkDevInNormal]
	if devPlan["kind"] != "device_dir" || devPlan["to"] != "MK_MK" || devPlan["target"] != filepath.Join(dataRoot, "MK_MK", "1B7C_MK") {
		t.Fatalf("unexpected device_dir move plan: %v", devPlan)
	}

	// 执行全部自动移动
	mvCode, mvResp := cli.postJSON("/api/move", map[string]any{"ids": moveIDs})
	if mvCode != 200 || mvResp["ok"] != true {
		t.Fatalf("auto move failed: code=%d resp=%v", mvCode, mvResp)
	}

	// 检查本地磁盘移动结果
	movedUMISrc := filepath.Join(dataRoot, "MK_UMI", "1B7C", "20261127", "PRT_WX_room004", "ISuit-V3_2026-11-27-07-11-07")
	movedMKSess := filepath.Join(dataRoot, "MK_MK", "1B7C_MK", "393栋301_PRT_WX_room004", "2026-11-27", "20261127_160927_卧室3床头柜1")
	if _, err := os.Stat(movedUMISrc); err != nil {
		t.Fatalf("moved MK_UMI dir missing: %v", err)
	}
	if _, err := os.Stat(movedMKSess); err != nil {
		t.Fatalf("moved MK_MK dir missing: %v", err)
	}
	if _, err := os.Stat(umiLong); !os.IsNotExist(err) {
		t.Fatalf("source MK_UMI dir still exists: %s", umiLong)
	}
	if _, err := os.Stat(mkDevInNormal); !os.IsNotExist(err) {
		t.Fatalf("source 1B7C_MK dir still exists: %s", mkDevInNormal)
	}

	// 移动后无需重新扫描即可看到新移入的 MK_MK 与 MK_UMI 数据集
	_, stAfter := cli.getJSON("/api/state")
	if toInt64(stAfter["mk_move_count"]) != 0 {
		t.Fatalf("expected mk_move_count=0 after move, got %v", stAfter["mk_move_count"])
	}
	afterBySrc := map[string]map[string]any{}
	for _, item := range stAfter["datasets"].([]any) {
		m := item.(map[string]any)
		afterBySrc[m["source"].(string)] = m
	}
	if got := afterBySrc[movedMKSess]["oss_url"]; got != wantMKMKURL {
		t.Fatalf("incremental MK_MK oss_url = %v, want %q", got, wantMKMKURL)
	}
	if got := afterBySrc[movedUMISrc]["type"]; got != "MK_UMI" {
		t.Fatalf("moved UMI type = %v, want MK_UMI", got)
	}
	wantMovedUMIURL := "oss://hw-upload/raw_data/raw_data_261127/mech_umi/PRT_WX_room004/ISuit-V3_2026-11-27-07-11-07/"
	if got := afterBySrc[movedUMISrc]["oss_url"]; got != wantMovedUMIURL {
		t.Fatalf("moved MK_UMI oss_url = %v, want %q", got, wantMovedUMIURL)
	}
}

func TestMKUnmanagedUploadAndVerify(t *testing.T) {
	tmp := t.TempDir()
	resetGlobalStateForTest(t, tmp)

	mockOSS := newMockOSSServer()
	ossSrv := httptest.NewServer(mockOSS)
	defer ossSrv.Close()
	NewOSSClientFunc = func(p OSSParams) (OSSClient, error) {
		return NewAliyunOSSClient(p)
	}

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	_ = SetSetting("endpoint", ossSrv.URL)
	_ = SetSetting("ak", "test-ak")
	_ = SetSetting("sk", "test-sk")
	ApplyCfg()

	cli := &apiClient{
		t:       t,
		handler: NewHandler(os.DirFS(filepath.Join("..", "web"))),
	}

	dataRoot := filepath.Join(tmp, "data")
	makeTestMKSession(t, dataRoot, "MK_MK", "1B7C_MK", "393栋301_PRT_WX_room004", "2026-11-27", "20261127_160927_卧室3床头柜1")
	makeTestISuitSession(t, dataRoot, "MK_UMI", "1CF3", "20261127", "PRT_WX_room002", "ISuit-V3_2026-11-27-16-37-43", "UMI操作", "Normal", 2)

	cli.postJSON("/api/roots", map[string]any{"add": []string{dataRoot}})
	cli.postJSON("/api/scan", map[string]any{})
	cli.waitScan()

	_, st := cli.getJSON("/api/state")
	dsArr := st["datasets"].([]any)
	if len(dsArr) != 2 {
		t.Fatalf("expected 2 datasets, got %d: %v", len(dsArr), st["problems"])
	}
	var ids []string
	for _, x := range dsArr {
		ids = append(ids, x.(map[string]any)["id"].(string))
	}

	// 上传 MK_MK 与 MK_UMI
	code, _ := cli.postJSON("/api/run", map[string]any{"action": "upload", "ids": ids, "force": true})
	if code != 200 {
		t.Fatalf("upload failed to start: %d", code)
	}
	j := cli.waitJob()
	prog := j["prog"].(map[string]any)
	if toInt64(prog["ok"]) != 2 || toInt64(prog["fail"]) != 0 {
		t.Fatalf("expected 2 ok uploads, got %v, log=%v", prog, j["log"])
	}

	// 断言精确 OSS Key 存在且绝无 manifest.json / _READY
	keys := mockOSS.listBucketKeys("hw-upload")
	var hasMKRGB, hasMKDepth, hasUMIConf bool
	for _, k := range keys {
		if strings.HasSuffix(k, "/manifest.json") || strings.HasSuffix(k, "/_READY") {
			t.Fatalf("unmanaged upload must not write manifest.json or _READY, found key: %s", k)
		}
		if k == "raw_data/raw_data_261127/mech_mind/PRT_WX_room004/393栋301_PRT_WX_room004/2026-11-27/20261127_160927_卧室3床头柜1/rgb.jpg" {
			hasMKRGB = true
		}
		if k == "raw_data/raw_data_261127/mech_mind/PRT_WX_room004/393栋301_PRT_WX_room004/2026-11-27/20261127_160927_卧室3床头柜1/depth/0001.png" {
			hasMKDepth = true
		}
		if k == "raw_data/raw_data_261127/mech_umi/PRT_WX_room002/ISuit-V3_2026-11-27-16-37-43/datacollect_conf.yaml" {
			hasUMIConf = true
		}
	}
	if !hasMKRGB || !hasMKDepth || !hasUMIConf {
		t.Fatalf("missing expected OSS keys (rgb=%v depth=%v conf=%v), keys=%v", hasMKRGB, hasMKDepth, hasUMIConf, keys)
	}

	// 快速校验与深度校验均应返回 一致
	for _, action := range []string{"verify", "verify_deep"} {
		cli.postJSON("/api/run", map[string]any{"action": action, "ids": ids})
		cli.waitJob()
		_, stVer := cli.getJSON("/api/state")
		for _, item := range stVer["datasets"].([]any) {
			rem := item.(map[string]any)["remote"].(map[string]any)
			if rem["status"] != "一致" || rem["ready"] != true {
				t.Fatalf("%s expected 一致 & ready=true, got %v", action, rem)
			}
		}
	}

	// 验证官方导出格式中非托管类型 managed=false, status=success
	wExp := cli.req(http.MethodGet, "/api/export", nil, "", nil)
	if wExp.Code != 200 {
		t.Fatalf("/api/export code=%d", wExp.Code)
	}
	var exported []map[string]any
	if err := json.Unmarshal(wExp.Body.Bytes(), &exported); err != nil {
		t.Fatalf("unmarshal /api/export: %v", err)
	}
	for _, grp := range exported {
		if grp["managed"] != false {
			t.Fatalf("expected managed=false for %v", grp)
		}
		for _, it := range grp["items"].([]any) {
			if it.(map[string]any)["status"] != "success" {
				t.Fatalf("expected item status=success, got %v", it)
			}
		}
	}

	// 删除远端文件后校验应报告 不一致
	mockOSS.deleteKeySuffix("hw-upload", "rgb.jpg")
	mockOSS.deleteKeySuffix("hw-upload", "datacollect_conf.yaml")
	cli.postJSON("/api/run", map[string]any{"action": "verify", "ids": ids})
	cli.waitJob()
	_, stAfterDel := cli.getJSON("/api/state")
	for _, item := range stAfterDel["datasets"].([]any) {
		rem := item.(map[string]any)["remote"].(map[string]any)
		if rem["status"] != "不一致" {
			t.Fatalf("expected 不一致 after deleting remote object, got %v", rem)
		}
	}
}
