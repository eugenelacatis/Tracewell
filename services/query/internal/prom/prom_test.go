package prom

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestIntegrityMetricsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		q := r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(q, "traces.dlq"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1733339524,"3"]}]}}`))
		case strings.Contains(q, "kafka_consumergroup_lag"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"consumergroup":"writer"},"value":[1733339524,"0"]},
				{"metric":{"consumergroup":"evals"},"value":[1733339524,"12"]},
				{"metric":{"consumergroup":"alerter"},"value":[1733339524,"-1"]},
				{"metric":{"consumergroup":"other"},"value":[1733339524,"99"]}
			]}}`))
		default:
			t.Errorf("unexpected query %q", q)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, quietLogger())
	dlq, lag := c.IntegrityMetrics(context.Background())

	if dlq == nil || *dlq != 3 {
		t.Fatalf("dlq = %v, want 3", dlq)
	}
	if lag == nil {
		t.Fatal("lag is nil")
	}
	if lag.Writer == nil || *lag.Writer != 0 {
		t.Fatalf("writer lag = %v, want 0", lag.Writer)
	}
	if lag.Evals == nil || *lag.Evals != 12 {
		t.Fatalf("evals lag = %v, want 12", lag.Evals)
	}
	if lag.Alerter == nil || *lag.Alerter != 0 {
		t.Fatalf("alerter lag = %v, want clamped 0", lag.Alerter)
	}
}

func TestIntegrityMetricsFailOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, quietLogger())
	dlq, lag := c.IntegrityMetrics(context.Background())
	if dlq != nil || lag != nil {
		t.Fatalf("expected nil on 503, got dlq=%v lag=%v", dlq, lag)
	}

	// Unreachable server also fails open cleanly.
	srv.Close()
	dlq, lag = c.IntegrityMetrics(context.Background())
	if dlq != nil || lag != nil {
		t.Fatalf("expected nil on closed server, got dlq=%v lag=%v", dlq, lag)
	}
}
