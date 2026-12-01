package umi

import (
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
	if got := CalcAdaptiveParallel(5*mb, PartSize, 4, 12); got != 1 {
		t.Fatalf("below multipart threshold parallel = %d, want 1", got)
	}
	if got := CalcAdaptiveParallel(12*mb, 4*mb, 4, 12); got != 3 {
		t.Fatalf("3-part parallel capped at partCount = %d, want 3", got)
	}
	if got := CalcAdaptiveParallel(100*mb, 4*mb, 4, 12); got != 8 {
		t.Fatalf("25-part stepped parallel = %d, want 8", got)
	}
	if got := CalcAdaptiveParallel(1400*mb, 4*mb, 4, 12); got != 10 {
		t.Fatalf("350-part stepped parallel = %d, want 10", got)
	}
	if got := CalcAdaptiveParallel(2100*mb, 4*mb, 4, 12); got != 12 {
		t.Fatalf("525-part stepped parallel = %d, want 12", got)
	}
	if got := CalcAdaptiveParallel(100*mb, 4*mb, 4, 6); got != 6 {
		t.Fatalf("clamped maxParallel = %d, want 6", got)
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
	if tr1.ForceAttemptHTTP2 {
		t.Fatal("ForceAttemptHTTP2 should be false to keep HTTP/1.1 multi-connection parallelism")
	}
}
