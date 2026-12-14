package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/eugenelacatis/tracewell/services/query/internal/model"
)

func TestBuildMetricPointsZeroFillAndLimits(t *testing.T) {
	from := time.Date(2026, 10, 26, 17, 0, 0, 0, time.UTC)
	to := from.Add(3 * time.Minute)
	raw := map[int64]model.MetricPoint{
		from.Add(time.Minute).Unix(): {TraceCount: 4, CostUsd: 0.01},
	}

	pts, err := BuildMetricPoints(from, to, time.Minute, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 3 {
		t.Fatalf("want 3 buckets, got %d", len(pts))
	}
	if pts[0].TraceCount != 0 || pts[1].TraceCount != 4 || pts[2].TraceCount != 0 {
		t.Fatalf("unexpected bucket values: %+v", pts)
	}

	if _, err := BuildMetricPoints(from, from.Add(501*time.Minute), time.Minute, nil); !errors.Is(err, ErrTooManyBuckets) {
		t.Fatalf("expected ErrTooManyBuckets, got %v", err)
	}
	if _, err := BuildMetricPoints(to, from, time.Minute, nil); err == nil {
		t.Fatal("expected error when to <= from")
	}
}

func TestComputeMissingSeqs(t *testing.T) {
	if got := ComputeMissingSeqs(4, []uint64{1, 2, 3, 4}, 20); len(got) != 0 || got == nil {
		t.Fatalf("contiguous: got %#v, want empty non-nil slice", got)
	}
	if got := ComputeMissingSeqs(5, []uint64{5, 2, 1, 4}, 20); !slices.Equal(got, []uint64{3}) {
		t.Fatalf("interior gap: got %v, want [3]", got)
	}
	if got := ComputeMissingSeqs(4, []uint64{3, 3, 4}, 20); !slices.Equal(got, []uint64{1, 2}) {
		t.Fatalf("leading gap with duplicate: got %v, want [1 2]", got)
	}
	if got := ComputeMissingSeqs(100, []uint64{1, 100}, 20); len(got) != 20 || got[0] != 2 || got[19] != 21 {
		t.Fatalf("capped at 20: got len=%d %v", len(got), got)
	}
}

func TestBuildMetricPointsDailyBucketsCoverThirtyDays(t *testing.T) {
	step, _, err := BucketStep("1d")
	if err != nil {
		t.Fatal(err)
	}
	to := time.Date(2026, 12, 13, 15, 30, 0, 0, time.UTC)
	day := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	pts, err := BuildMetricPoints(to.Add(-30*24*time.Hour), to, step, map[int64]model.MetricPoint{
		day.Unix(): {T: model.Time(day), TraceCount: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 30 days ending mid-afternoon touch 31 calendar days, the last one being today.
	if len(pts) != 31 || pts[len(pts)-2].TraceCount != 3 {
		t.Fatalf("got %d points, yesterday = %+v", len(pts), pts[len(pts)-2])
	}
}
