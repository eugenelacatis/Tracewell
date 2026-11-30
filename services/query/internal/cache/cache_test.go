package cache

import (
	"net/url"
	"strings"
	"testing"
)

func TestKeySortingAndProjectIsolation(t *testing.T) {
	q1, _ := url.ParseQuery("to=2026-10-26T18:00:00Z&from=2026-10-26T17:00:00Z&bucket=1m")
	q2, _ := url.ParseQuery("bucket=1m&from=2026-10-26T17:00:00Z&to=2026-10-26T18:00:00Z")

	k1 := Key("proj_a", "/v1/metrics", q1)
	k2 := Key("proj_a", "/v1/metrics", q2)
	if k1 != k2 {
		t.Fatalf("reordered query params produced different keys: %s vs %s", k1, k2)
	}
	if !strings.HasPrefix(k1, "qc:proj_a:/v1/metrics:") {
		t.Fatalf("unexpected key format: %s", k1)
	}

	kOther := Key("proj_b", "/v1/metrics", q1)
	if k1 == kOther {
		t.Fatal("different projects must never share a cache key")
	}
}
