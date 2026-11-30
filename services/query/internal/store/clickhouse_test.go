package store

import (
	"errors"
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
