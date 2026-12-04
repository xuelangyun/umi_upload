package umi

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	oss "github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
)

func TestConsecutiveOSSPartOffset(t *testing.T) {
	tests := []struct {
		name     string
		start    int32
		parts    []oss.Part
		partSize int64
		wantNext int32
		wantOK   bool
	}{
		{
			name:     "contiguous full parts",
			start:    1,
			parts:    []oss.Part{{PartNumber: 1, Size: 8}, {PartNumber: 2, Size: 8}},
			partSize: 8,
			wantNext: 3,
			wantOK:   true,
		},
		{
			name:     "gap stops resume offset",
			start:    1,
			parts:    []oss.Part{{PartNumber: 1, Size: 8}, {PartNumber: 3, Size: 8}},
			partSize: 8,
			wantNext: 2,
			wantOK:   false,
		},
		{
			name:     "short part stops resume offset",
			start:    1,
			parts:    []oss.Part{{PartNumber: 1, Size: 7}, {PartNumber: 2, Size: 8}},
			partSize: 8,
			wantNext: 1,
			wantOK:   false,
		},
		{
			name:     "unexpected part order stops resume offset",
			start:    2,
			parts:    []oss.Part{{PartNumber: 3, Size: 8}},
			partSize: 8,
			wantNext: 2,
			wantOK:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next, ok := consecutiveOSSPartOffset(tt.start, tt.parts, tt.partSize)
			if next != tt.wantNext || ok != tt.wantOK {
				t.Fatalf("consecutiveOSSPartOffset() = (%d, %v), want (%d, %v)", next, ok, tt.wantNext, tt.wantOK)
			}
		})
	}
}

func TestConsecutiveOSSPartOffsetAcrossPages(t *testing.T) {
	next, ok := consecutiveOSSPartOffset(1, []oss.Part{{PartNumber: 1, Size: 8}}, 8)
	if !ok {
		t.Fatal("first page should be contiguous")
	}
	next, ok = consecutiveOSSPartOffset(next, []oss.Part{{PartNumber: 2, Size: 8}}, 8)
	if !ok || next != 3 {
		t.Fatalf("second page offset = (%d, %v), want (3, true)", next, ok)
	}
	if got := int64(next-1) * 8; got != 16 {
		t.Fatalf("resume offset = %d, want 16", got)
	}
}

func TestCalcAdaptivePartSize(t *testing.T) {
	if got := CalcAdaptivePartSize(5 * 1024 * 1024); got != PartSize {
		t.Fatalf("small file partSize = %d, want %d", got, PartSize)
	}
	if got := CalcAdaptivePartSize(100 * 1024 * 1024); got != 4*1024*1024 {
		t.Fatalf("100 MiB partSize = %d, want 4 MiB", got)
	}
	if got := CalcAdaptivePartSize(2 * 1024 * 1024 * 1024); got != 21*1024*1024 {
		t.Fatalf("2 GiB partSize = %d, want 21 MiB", got)
	}
	largeSize := int64(10) * 1024 * 1024 * 1024
	if got := CalcAdaptivePartSize(largeSize); got != 52*1024*1024 {
		t.Fatalf("10 GiB partSize = %d, want 52 MiB", got)
	}
	hugeSize := int64(700) * 1024 * 1024 * 1024
	gotHuge := CalcAdaptivePartSize(hugeSize)
	if (hugeSize+gotHuge-1)/gotHuge >= int64(oss.MaxUploadParts) {
		t.Fatalf("huge file partSize = %d produces >= MaxUploadParts parts", gotHuge)
	}
}

func TestCalcAdaptiveParallel(t *testing.T) {
	mb := int64(1024 * 1024)
	if got := CalcAdaptiveParallel(5*mb, PartSize, 12); got != 1 {
		t.Fatalf("below multipart threshold parallel = %d, want 1", got)
	}
	if got := CalcAdaptiveParallel(12*mb, 4*mb, 12); got != 2 {
		t.Fatalf("3-part stepped parallel = %d, want 2", got)
	}
	if got := CalcAdaptiveParallel(50*mb, 4*mb, 12); got != 4 {
		t.Fatalf("13-part stepped parallel = %d, want 4", got)
	}
	if got := CalcAdaptiveParallel(100*mb, 4*mb, 12); got != 8 {
		t.Fatalf("25-part stepped parallel = %d, want 8", got)
	}
	if got := CalcAdaptiveParallel(1400*mb, 4*mb, 12); got != 10 {
		t.Fatalf("350-part stepped parallel = %d, want 10", got)
	}
	if got := CalcAdaptiveParallel(2100*mb, 4*mb, 12); got != 12 {
		t.Fatalf("525-part stepped parallel = %d, want 12", got)
	}
	if got := CalcAdaptiveParallel(100*mb, 4*mb, 6); got != 6 {
		t.Fatalf("runtime parallel limit = %d, want 6", got)
	}
}

func TestBuildUploadPartPlanUsesRuntimeParallel(t *testing.T) {
	old := runtimeParallel.Load()
	defer runtimeParallel.Store(old)

	mb := int64(1024 * 1024)
	runtimeParallel.Store(4)
	plan4 := BuildUploadPartPlan(100*mb, EffectiveAdaptiveParallel())
	if plan4.Parallel != 4 {
		t.Fatalf("parallel at runtime setting 4 = %d, want 4", plan4.Parallel)
	}

	runtimeParallel.Store(8)
	plan8 := BuildUploadPartPlan(100*mb, EffectiveAdaptiveParallel())
	if plan8.Parallel != 8 {
		t.Fatalf("parallel after runtime tuning to 8 = %d, want 8", plan8.Parallel)
	}
}

func TestBuildUploadPartPlanAndProgViewTelemetry(t *testing.T) {
	mb := int64(1024 * 1024)
	directPlan := BuildUploadPartPlan(4*mb, 12)
	if directPlan.PartCount != 1 || directPlan.Parallel != 1 || directPlan.PartSize != 4*mb {
		t.Fatalf("directPlan = %+v, want PartCount=1 Parallel=1 PartSize=4MiB", directPlan)
	}
	bigPlan := BuildUploadPartPlan(2*1024*mb, 12)
	if bigPlan.PartSize != 21*mb || bigPlan.PartCount != 98 || bigPlan.Parallel != 8 {
		t.Fatalf("2GiB plan = %+v, want PartSize=21MiB PartCount=98 Parallel=8", bigPlan)
	}

	job := &Job{ID: "job-part-tele", Action: "upload", Count: 1, TotalUnits: 1, T0: nowSec(), M: NewMeter()}
	ctx := &JobContext{Parent: job}
	doneSmall := BeginUploadPart(ctx, directPlan)
	doneBig := BeginUploadPart(ctx, bigPlan)

	view := ProgView(job)
	if view["active_uploads"] != 2 || view["part_streams"] != 9 {
		t.Fatalf("active telemetry = uploads:%v streams:%v, want 2/9", view["active_uploads"], view["part_streams"])
	}
	if view["part_size"] != 21*mb || view["part_count"] != 98 || view["part_parallel"] != 8 {
		t.Fatalf("rep part = size:%v count:%v parallel:%v, want 21MiB/98/8", view["part_size"], view["part_count"], view["part_parallel"])
	}

	doneBig()
	viewAfterBig := ProgView(job)
	if viewAfterBig["active_uploads"] != 1 || viewAfterBig["part_count"] != 1 || viewAfterBig["part_parallel"] != 1 {
		t.Fatalf("after big done telemetry = %v, want single-part fallback", viewAfterBig)
	}

	doneSmall()
	viewIdle := ProgView(job)
	if viewIdle["active_uploads"] != 0 || viewIdle["part_streams"] != 0 || viewIdle["part_size"] != int64(0) {
		t.Fatalf("idle telemetry = %v, want zeroed part fields", viewIdle)
	}
}

func TestProgViewUploadResumeProgressAndETA(t *testing.T) {
	mb := int64(1024 * 1024)
	total := 1000 * mb
	resumed := 500 * mb
	now := nowSec()
	job := &Job{
		ID:         "job-resume-eta",
		Action:     "upload",
		Count:      1,
		TotalUnits: total,
		T0:         now - 2.0,
		M: &Meter{
			win:   5.0,
			total: 50 * mb,
			q: []meterPoint{
				{t: now - 1.0, total: 0},
				{t: now, total: 50 * mb},
			},
		},
		Actives: []*JobContext{
			{
				Prog: ProgState{
					Sent:  resumed,
					Total: total,
				},
			},
		},
	}

	view := ProgView(job)
	if view["pct"] != 50.0 {
		t.Fatalf("resume upload pct = %v, want 50.0", view["pct"])
	}
	etaSec, ok := view["eta"].(float64)
	if !ok || etaSec < 9.5 || etaSec > 10.5 {
		t.Fatalf("resume upload eta = %v, want ~10s based on live speed", view["eta"])
	}
}

func TestSharedAliyunUploadTransport(t *testing.T) {
	tr1 := sharedAliyunUploadTransport()
	tr2 := sharedAliyunUploadTransport()
	if tr1 == nil || tr1 != tr2 {
		t.Fatal("sharedAliyunUploadTransport() should return a non-nil singleton")
	}
	if tr1.MaxIdleConns != 256 || tr1.MaxIdleConnsPerHost != 128 {
		t.Fatalf("unexpected pool sizes: MaxIdleConns=%d MaxIdleConnsPerHost=%d", tr1.MaxIdleConns, tr1.MaxIdleConnsPerHost)
	}
	if tr1.ResponseHeaderTimeout != 180*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 180s", tr1.ResponseHeaderTimeout)
	}
	if tr1.WriteBufferSize != 64*1024 || tr1.ReadBufferSize != 32*1024 {
		t.Fatalf("unexpected buffer sizes: Write=%d Read=%d", tr1.WriteBufferSize, tr1.ReadBufferSize)
	}
	if tr1.ForceAttemptHTTP2 {
		t.Fatal("ForceAttemptHTTP2 should be false to keep HTTP/1.1 multi-connection parallelism")
	}
}

func TestIsNoSuchUploadAndClearCheckpoints(t *testing.T) {
	if isNoSuchUpload(nil) {
		t.Fatal("nil error must not match NoSuchUpload")
	}
	if !isNoSuchUpload(&oss.ServiceError{Code: "NoSuchUpload"}) {
		t.Fatal("ServiceError NoSuchUpload should be detected")
	}
	if !isNoSuchUpload(errors.New("oss response status 404: NoSuchUpload")) {
		t.Fatal("NoSuchUpload error text should be detected")
	}
	if isNoSuchUpload(errors.New("timeout")) {
		t.Fatal("unrelated error must not match NoSuchUpload")
	}

	root := t.TempDir()
	ckptDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(ckptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(root, "video.mp4")
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum([]byte(absPath))
	prefix := hex.EncodeToString(sum[:]) + "-"

	stale1 := filepath.Join(ckptDir, prefix+"abc"+oss.CheckpointFileSuffixUploader)
	stale2 := filepath.Join(root, prefix+"def"+oss.CheckpointFileSuffixUploader)
	keep := filepath.Join(ckptDir, "other-keep"+oss.CheckpointFileSuffixUploader)
	for _, p := range []string{stale1, stale2, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	clearOSSUploadCheckpoints(localPath, ckptDir)
	for _, removed := range []string{stale1, stale2} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected stale checkpoint %s to be removed", removed)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated checkpoint %s should be kept: %v", keep, err)
	}
}
