//go:build integration

// Runs the real SQL against the compose ClickHouse:
//
//	docker compose up -d clickhouse
//	go test -tags integration ./internal/store/
//
// It applies docs/contracts/clickhouse.sql (every statement is IF NOT EXISTS), seeds rows under a
// fresh project_id, and inserts every row twice to check that FINAL hides the duplicate.
package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func openTest(t *testing.T) *ClickHouse {
	t.Helper()
	dsn := os.Getenv("QUERY_CLICKHOUSE_DSN")
	if dsn == "" {
		dsn = "clickhouse://tracewell:tracewell@localhost:9000/tracewell"
	}
	ch, err := OpenClickHouse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := ch.Ping(ctx); err != nil {
		t.Skipf("ClickHouse not reachable at %s: %v", dsn, err)
	}
	schema, err := os.ReadFile("../../../../docs/contracts/clickhouse.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Drop "--" comments first (one contains a ';'), then run each statement.
	var lines []string
	for _, l := range strings.Split(string(schema), "\n") {
		if i := strings.Index(l, "--"); i >= 0 {
			l = l[:i]
		}
		lines = append(lines, l)
	}
	for _, stmt := range strings.Split(strings.Join(lines, "\n"), ";") {
		if sql := strings.TrimSpace(stmt); sql != "" {
			if err := ch.Conn.Exec(ctx, sql); err != nil {
				t.Fatalf("schema: %v\n%s", err, sql)
			}
		}
	}
	return ch
}

func us(t time.Time) int64 { return t.UnixMicro() }

func TestClickHouseReadPath(t *testing.T) {
	ch := openTest(t)
	defer ch.Close()
	ctx := context.Background()
	pid := fmt.Sprintf("proj_it_%d", time.Now().UnixNano())
	base := time.Date(2026, 10, 26, 17, 0, 0, 250000000, time.UTC) // sub-second on purpose

	// Three traces, the two newest share a start_time so the trace_id tiebreak gets exercised.
	traces := []struct {
		id    string
		start time.Time
	}{
		{"aaaa0000000000000000000000000001", base.Add(900 * time.Millisecond)}, // 0.1s before the cursor: rounding to seconds would drop it
		{"aaaa0000000000000000000000000002", base.Add(time.Second)},
		{"aaaa0000000000000000000000000003", base.Add(time.Second)},
	}
	for range 2 { // insert twice: FINAL must collapse the copies
		for _, tr := range traces {
			if err := ch.Conn.Exec(ctx, `INSERT INTO tracewell.traces
				(project_id, trace_id, session_id, user_id, name, tags, start_time, end_time,
				 status, span_count, total_tokens, cost_usd, idempotency_key)
				VALUES (?, ?, 's', 'u', 'chat turn', ['example'], fromUnixTimestamp64Micro(?), fromUnixTimestamp64Micro(?), 'OK', 2, 12, 0.0000045, 'k:1')`,
				pid, tr.id, us(tr.start), us(tr.start.Add(1200*time.Millisecond))); err != nil {
				t.Fatal(err)
			}
		}
		if err := ch.Conn.Exec(ctx, `INSERT INTO tracewell.spans
			(project_id, trace_id, span_id, parent_span_id, name, kind, start_time, end_time, status,
			 error_message, provider, model, prompt, completion, params, prompt_tokens,
			 completion_tokens, total_tokens, cost_usd, metadata)
			VALUES
			(?, ?, '00000000000000a1', '', 'root', 'SPAN', fromUnixTimestamp64Micro(?), fromUnixTimestamp64Micro(?), 'OK', '', '', '', '', '', '', 0, 0, 0, 0, ?),
			(?, ?, '00000000000000a2', '00000000000000a1', 'openai.chat', 'GENERATION', fromUnixTimestamp64Micro(?), fromUnixTimestamp64Micro(?), 'OK', '',
			 'openai', 'gpt-4o-mini', 'hi', 'Hello!', ?, 9, 3, 12, 0.0000045, ?)`,
			pid, traces[0].id, us(base), us(base.Add(1200*time.Millisecond)), "{}",
			pid, traces[0].id, us(base.Add(100*time.Millisecond)), us(base.Add(1100*time.Millisecond)),
			`{"temperature":0.2}`, "{}"); err != nil {
			t.Fatal(err)
		}
		if err := ch.Conn.Exec(ctx, `INSERT INTO tracewell.evals
			(project_id, trace_id, span_id, evaluator, score, label, reasoning, created_at)
			VALUES (?, ?, '00000000000000a2', 'latency', 1.0, 'ok', '1000ms', fromUnixTimestamp64Micro(?))`,
			pid, traces[0].id, us(base.Add(2*time.Second))); err != nil {
			t.Fatal(err)
		}
	}

	page1, err := ch.ListTraces(ctx, ListParams{ProjectID: pid, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || page1[0].TraceID != traces[2].id || page1[1].TraceID != traces[1].id {
		t.Fatalf("page 1 wrong order or duplicates: %+v", page1)
	}
	if page1[0].DurationMs != 1200 || page1[0].Tags[0] != "example" || page1[0].Status != "OK" {
		t.Fatalf("page 1 fields wrong: %+v", page1[0])
	}

	last := page1[1]
	page2, err := ch.ListTraces(ctx, ListParams{
		ProjectID: pid, Limit: 2,
		AfterStartTime: time.Time(last.StartTime), AfterTraceID: last.TraceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 1 || page2[0].TraceID != traces[0].id {
		t.Fatalf("page 2 wrong: %+v", page2)
	}

	filtered, err := ch.ListTraces(ctx, ListParams{ProjectID: pid, Limit: 10, From: base.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 {
		t.Fatalf("from filter: want 2, got %d", len(filtered))
	}

	d, err := ch.GetTrace(ctx, pid, traces[0].id)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Spans) != 2 || d.Spans[0].Generation != nil || d.Spans[1].Generation == nil {
		t.Fatalf("spans wrong: %+v", d.Spans)
	}
	if d.Spans[1].Generation.Usage.TotalTokens != 12 || d.Spans[1].DurationMs != 1000 {
		t.Fatalf("generation span wrong: %+v", d.Spans[1])
	}
	if len(d.Evals) != 1 || d.Evals[0].Evaluator != "latency" {
		t.Fatalf("evals wrong: %+v", d.Evals)
	}

	if _, err := ch.GetTrace(ctx, "proj_other", traces[0].id); err != ErrNotFound {
		t.Fatalf("other project should get ErrNotFound, got %v", err)
	}

	sessions, err := ch.ListSessions(ctx, SessionListParams{ProjectID: pid, Limit: 10})
	if err != nil || len(sessions) != 1 || sessions[0].TraceCount != 3 {
		t.Fatalf("sessions wrong: %+v, %v", sessions, err)
	}
	sDetail, err := ch.GetSession(ctx, pid, "s")
	if err != nil || len(sDetail.Traces) != 3 || sDetail.Traces[0].TraceID != traces[0].id {
		t.Fatalf("session detail wrong: %+v, %v", sDetail, err)
	}

	mResp, err := ch.GetMetrics(ctx, MetricsParams{
		ProjectID: pid,
		From:      base.Truncate(time.Minute),
		To:        base.Truncate(time.Minute).Add(2 * time.Minute),
		Bucket:    "1m",
		Model:     "gpt-4o-mini",
	})
	if err != nil || len(mResp.Points) != 2 || mResp.Points[0].TraceCount != 1 || len(mResp.Models) != 1 {
		t.Fatalf("metrics with GLOBAL IN model filter wrong: %+v, %v", mResp, err)
	}

	evSum, err := ch.GetEvalsSummary(ctx, EvalsSummaryParams{ProjectID: pid})
	if err != nil || len(evSum) != 1 || evSum[0].Count != 1 {
		t.Fatalf("evals summary wrong: %+v, %v", evSum, err)
	}
}

func TestClickHouseIntegrity(t *testing.T) {
	ch := openTest(t)
	defer ch.Close()
	ctx := context.Background()
	pid := fmt.Sprintf("proj_int_%d", time.Now().UnixNano())
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	insertBatch := func(project, inst string, seq uint64, traces uint32, ts time.Time) {
		t.Helper()
		if err := ch.Conn.Exec(ctx, `INSERT INTO tracewell.ingest_batches
			(project_id, sdk_instance_id, batch_seq, idempotency_key, trace_count, span_count, kafka_partition, kafka_offset, ingested_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, fromUnixTimestamp64Micro(?))`,
			project, inst, seq, fmt.Sprintf("%s:%d", inst, seq), traces, traces*2, int64(seq), us(ts)); err != nil {
			t.Fatal(err)
		}
	}

	// Instance A: contiguous 1..3, inserted twice so FINAL must collapse duplicates.
	for range 2 {
		for seq := uint64(1); seq <= 3; seq++ {
			insertBatch(pid, "sdk_contig", seq, 10, base.Add(time.Duration(seq)*time.Second))
		}
	}
	// Instance B: interior gap at 3 (has 1, 2, 4, 5), newer last_seen so it orders first.
	for _, seq := range []uint64{1, 2, 4, 5} {
		insertBatch(pid, "sdk_gap", seq, 5, base.Add(time.Minute+time.Duration(seq)*time.Second))
	}
	// Another project must be excluded.
	insertBatch("proj_other", "sdk_other", 10, 1, base.Add(2*time.Minute))

	got, err := ch.GetIntegrity(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.SDKInstances != 2 || got.Summary.ExpectedBatches != 8 || got.Summary.StoredBatches != 7 ||
		got.Summary.OpenGaps != 1 || got.Summary.StoredTraces != 50 {
		t.Fatalf("unexpected summary: %+v", got.Summary)
	}
	if len(got.Instances) != 2 || got.Instances[0].SDKInstanceID != "sdk_gap" || got.Instances[1].SDKInstanceID != "sdk_contig" {
		t.Fatalf("unexpected instance order: %+v", got.Instances)
	}
	if len(got.Instances[0].MissingSeqs) != 1 || got.Instances[0].MissingSeqs[0] != 3 {
		t.Fatalf("gap instance missingSeqs = %v, want [3]", got.Instances[0].MissingSeqs)
	}
	if len(got.Instances[1].MissingSeqs) != 0 || got.Instances[1].StoredBatches != 3 {
		t.Fatalf("contiguous instance wrong (duplicate not collapsed?): %+v", got.Instances[1])
	}
}
