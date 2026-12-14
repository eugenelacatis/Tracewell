// Package store reads traces, spans, sessions, metrics and evals from ClickHouse
// (docs/contracts/clickhouse.sql) and metadata from Postgres (docs/contracts/postgres*.sql).
//
// Every ClickHouse query uses FINAL so ReplacingMergeTree duplicates collapse at read time, and
// binds timestamps as microsecond integers through fromUnixTimestamp64Micro(?).
package store

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/eugenelacatis/tracewell/services/query/internal/model"
)

var (
	// ErrNotFound means the requested resource isn't in this project or org.
	ErrNotFound = errors.New("not found")
	// ErrForbidden means the caller belongs to the org but lacks owner permissions.
	ErrForbidden = errors.New("forbidden")
	// ErrTooManyBuckets means GET /v1/metrics asked for more than 500 buckets.
	ErrTooManyBuckets = errors.New("time range exceeds max 500 buckets")
)

var clickhouseDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "query_clickhouse_duration_seconds",
	Help: "ClickHouse query duration in seconds by route.",
}, []string{"route"})

func observeCH(route string, start time.Time) {
	clickhouseDuration.WithLabelValues(route).Observe(time.Since(start).Seconds())
}

// ListParams filters GET /v1/traces. Zero times mean "no bound". After, when set, returns only
// traces strictly older than that (start_time, trace_id) pair.
type ListParams struct {
	ProjectID      string
	From, To       time.Time
	AfterStartTime time.Time
	AfterTraceID   string
	Limit          int
}

// SessionListParams filters GET /v1/sessions. Keyset cursor is (LastSeen, SessionID) descending.
type SessionListParams struct {
	ProjectID      string
	From, To       time.Time
	AfterLastSeen  time.Time
	AfterSessionID string
	Limit          int
}

// MetricsParams filters GET /v1/metrics.
type MetricsParams struct {
	ProjectID string
	From, To  time.Time
	Bucket    string // "1m", "5m", "1h"
	Model     string
}

// EvalsSummaryParams filters GET /v1/evals/summary.
type EvalsSummaryParams struct {
	ProjectID string
	From, To  time.Time
}

// EvalFailuresParams filters GET /v1/evals/failures.
type EvalFailuresParams struct {
	ProjectID string
	From, To  time.Time
	Evaluator string // "" for every evaluator
	Limit     int
}

// TagBreakdownParams filters GET /v1/metrics/breakdown.
type TagBreakdownParams struct {
	ProjectID string
	From, To  time.Time
	TagPrefix string // only tags that start with this, such as "customer:"
	Limit     int
}

type ClickHouse struct{ Conn driver.Conn }

func OpenClickHouse(dsn string) (*ClickHouse, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	return &ClickHouse{Conn: conn}, nil
}

func (c *ClickHouse) Ping(ctx context.Context) error { return c.Conn.Ping(ctx) }
func (c *ClickHouse) Close() error                   { return c.Conn.Close() }

const traceColumns = `trace_id, name, session_id, user_id, tags, start_time, end_time,
	duration_ms, status, span_count, total_tokens, cost_usd`

func scanTrace(rows driver.Rows) (model.Trace, error) {
	var t model.Trace
	var start, end time.Time
	err := rows.Scan(&t.TraceID, &t.Name, &t.SessionID, &t.UserID, &t.Tags, &start, &end,
		&t.DurationMs, &t.Status, &t.SpanCount, &t.TotalTokens, &t.CostUsd)
	t.StartTime, t.EndTime = model.Time(start), model.Time(end)
	t.Status = model.Enum(t.Status, "STATUS_")
	if t.Tags == nil {
		t.Tags = []string{}
	}
	return t, err
}

// ListTraces returns up to p.Limit traces, newest first.
func (c *ClickHouse) ListTraces(ctx context.Context, p ListParams) ([]model.Trace, error) {
	defer observeCH("/v1/traces", time.Now())

	q := `SELECT ` + traceColumns + ` FROM tracewell.traces FINAL WHERE project_id = ?`
	args := []any{p.ProjectID}
	if !p.From.IsZero() {
		q += ` AND start_time >= fromUnixTimestamp64Micro(?)`
		args = append(args, p.From.UnixMicro())
	}
	if !p.To.IsZero() {
		q += ` AND start_time < fromUnixTimestamp64Micro(?)`
		args = append(args, p.To.UnixMicro())
	}
	if p.AfterTraceID != "" {
		q += ` AND (start_time < fromUnixTimestamp64Micro(?)
			OR (start_time = fromUnixTimestamp64Micro(?) AND trace_id < ?))`
		after := p.AfterStartTime.UnixMicro()
		args = append(args, after, after, p.AfterTraceID)
	}
	q += ` ORDER BY start_time DESC, trace_id DESC LIMIT ?`
	args = append(args, p.Limit)

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Trace{}
	for rows.Next() {
		t, err := scanTrace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTrace returns one trace with its spans (by start time) and evals.
func (c *ClickHouse) GetTrace(ctx context.Context, projectID, traceID string) (model.TraceDetail, error) {
	defer observeCH("/v1/traces/{traceId}", time.Now())

	var d model.TraceDetail

	rows, err := c.Conn.Query(ctx, `SELECT `+traceColumns+` FROM tracewell.traces FINAL
		WHERE project_id = ? AND trace_id = ? LIMIT 1`, projectID, traceID)
	if err != nil {
		return d, err
	}
	found := rows.Next()
	if found {
		d.Trace, err = scanTrace(rows)
	}
	rows.Close()
	if err != nil {
		return d, err
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	if !found {
		return d, ErrNotFound
	}

	if d.Spans, err = c.spans(ctx, projectID, traceID); err != nil {
		return d, err
	}
	d.Evals, err = c.evals(ctx, projectID, traceID)
	return d, err
}

func (c *ClickHouse) spans(ctx context.Context, projectID, traceID string) ([]model.Span, error) {
	rows, err := c.Conn.Query(ctx, `SELECT span_id, parent_span_id, name, kind, start_time, end_time,
			duration_ms, status, error_message, provider, model, prompt, completion, params,
			prompt_tokens, completion_tokens, total_tokens, cost_usd, metadata
		FROM tracewell.spans FINAL
		WHERE project_id = ? AND trace_id = ?
		ORDER BY start_time, span_id`, projectID, traceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Span{}
	for rows.Next() {
		var r model.SpanRow
		if err := rows.Scan(&r.SpanID, &r.ParentSpanID, &r.Name, &r.Kind, &r.StartTime, &r.EndTime,
			&r.DurationMs, &r.Status, &r.ErrorMessage, &r.Provider, &r.Model, &r.Prompt,
			&r.Completion, &r.Params, &r.PromptTokens, &r.CompletionTokens, &r.TotalTokens,
			&r.CostUsd, &r.Metadata); err != nil {
			return nil, err
		}
		out = append(out, r.ToSpan())
	}
	return out, rows.Err()
}

func (c *ClickHouse) evals(ctx context.Context, projectID, traceID string) ([]model.Eval, error) {
	rows, err := c.Conn.Query(ctx, `SELECT span_id, evaluator, score, label, reasoning, created_at
		FROM tracewell.evals FINAL
		WHERE project_id = ? AND trace_id = ?
		ORDER BY span_id, evaluator`, projectID, traceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Eval{}
	for rows.Next() {
		var e model.Eval
		var created time.Time
		if err := rows.Scan(&e.SpanID, &e.Evaluator, &e.Score, &e.Label, &e.Reasoning, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = model.Time(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

func scanSession(rows driver.Rows) (model.Session, error) {
	var s model.Session
	var first, last time.Time
	err := rows.Scan(&s.SessionID, &s.UserID, &s.TraceCount, &s.ErrorCount, &first, &last, &s.TotalTokens, &s.CostUsd)
	s.FirstSeen, s.LastSeen = model.Time(first), model.Time(last)
	return s, err
}

// ListSessions aggregates non-empty session_id traces ordered by (last_seen, session_id) DESC.
func (c *ClickHouse) ListSessions(ctx context.Context, p SessionListParams) ([]model.Session, error) {
	defer observeCH("/v1/sessions", time.Now())

	q := `SELECT session_id,
			argMaxIf(user_id, start_time, user_id != '') AS uid,
			count() AS trace_count,
			countIf(status = 'ERROR') AS error_count,
			min(start_time) AS first_seen,
			max(start_time) AS last_seen,
			sum(total_tokens) AS total_tokens,
			sum(cost_usd) AS cost_usd
		FROM tracewell.traces FINAL
		WHERE project_id = ? AND session_id != ''`
	args := []any{p.ProjectID}
	if !p.From.IsZero() {
		q += ` AND start_time >= fromUnixTimestamp64Micro(?)`
		args = append(args, p.From.UnixMicro())
	}
	if !p.To.IsZero() {
		q += ` AND start_time < fromUnixTimestamp64Micro(?)`
		args = append(args, p.To.UnixMicro())
	}
	q += ` GROUP BY session_id`
	if p.AfterSessionID != "" {
		q += ` HAVING (last_seen < fromUnixTimestamp64Micro(?)
			OR (last_seen = fromUnixTimestamp64Micro(?) AND session_id < ?))`
		after := p.AfterLastSeen.UnixMicro()
		args = append(args, after, after, p.AfterSessionID)
	}
	q += ` ORDER BY last_seen DESC, session_id DESC LIMIT ?`
	args = append(args, p.Limit)

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Session{}
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetSession returns one session summary and up to 500 traces ordered oldest first.
func (c *ClickHouse) GetSession(ctx context.Context, projectID, sessionID string) (model.SessionDetail, error) {
	defer observeCH("/v1/sessions/{sessionId}", time.Now())

	var d model.SessionDetail
	if sessionID == "" {
		return d, ErrNotFound
	}

	rows, err := c.Conn.Query(ctx, `SELECT session_id,
			argMaxIf(user_id, start_time, user_id != '') AS uid,
			count() AS trace_count,
			countIf(status = 'ERROR') AS error_count,
			min(start_time) AS first_seen,
			max(start_time) AS last_seen,
			sum(total_tokens) AS total_tokens,
			sum(cost_usd) AS cost_usd
		FROM tracewell.traces FINAL
		WHERE project_id = ? AND session_id = ?
		GROUP BY session_id`, projectID, sessionID)
	if err != nil {
		return d, err
	}
	found := rows.Next()
	if found {
		d.Session, err = scanSession(rows)
	}
	rows.Close()
	if err != nil {
		return d, err
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	if !found {
		return d, ErrNotFound
	}

	tRows, err := c.Conn.Query(ctx, `SELECT `+traceColumns+` FROM tracewell.traces FINAL
		WHERE project_id = ? AND session_id = ?
		ORDER BY start_time ASC, trace_id ASC LIMIT 500`, projectID, sessionID)
	if err != nil {
		return d, err
	}
	defer tRows.Close()
	d.Traces = []model.Trace{}
	for tRows.Next() {
		t, err := scanTrace(tRows)
		if err != nil {
			return d, err
		}
		d.Traces = append(d.Traces, t)
	}
	return d, tRows.Err()
}

// BucketStep parses the metrics bucket parameter ("1m", "5m", "1h") and returns its duration and SQL interval.
func BucketStep(bucket string) (time.Duration, string, error) {
	switch bucket {
	case "", "1m":
		return time.Minute, "INTERVAL 1 MINUTE", nil
	case "5m":
		return 5 * time.Minute, "INTERVAL 5 MINUTE", nil
	case "1h":
		return time.Hour, "INTERVAL 1 HOUR", nil
	case "1d":
		return 24 * time.Hour, "INTERVAL 1 DAY", nil
	default:
		return 0, "", errors.New("bucket must be 1m, 5m, 1h or 1d")
	}
}

// BuildMetricPoints produces zero-filled buckets covering [from, to) at step increments.
// Returns ErrTooManyBuckets if the range spans more than 500 buckets or is empty.
func BuildMetricPoints(from, to time.Time, step time.Duration, raw map[int64]model.MetricPoint) ([]model.MetricPoint, error) {
	if !to.After(from) {
		return nil, errors.New("to must be after from")
	}
	startSlot := from.UTC().Truncate(step)
	endUTC := to.UTC()
	count := int((endUTC.Sub(startSlot) + step - 1) / step)
	if count <= 0 {
		return nil, errors.New("to must be after from")
	}
	if count > 500 {
		return nil, ErrTooManyBuckets
	}
	points := make([]model.MetricPoint, 0, count)
	for slot := startSlot; slot.Before(endUTC); slot = slot.Add(step) {
		if pt, ok := raw[slot.Unix()]; ok {
			pt.T = model.Time(slot)
			points = append(points, pt)
		} else {
			points = append(points, model.MetricPoint{T: model.Time(slot)})
		}
	}
	return points, nil
}

func cleanFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// GetMetrics returns zero-filled time-series points and distinct models seen in [From, To).
// When Model is set, GLOBAL IN keeps the spans subquery valid on the 2x2 Distributed cluster.
func (c *ClickHouse) GetMetrics(ctx context.Context, p MetricsParams) (model.MetricsResponse, error) {
	defer observeCH("/v1/metrics", time.Now())

	bucket := p.Bucket
	if bucket == "" {
		bucket = "1m"
	}
	step, sqlInterval, err := BucketStep(bucket)
	if err != nil {
		return model.MetricsResponse{}, err
	}
	if _, err := BuildMetricPoints(p.From, p.To, step, nil); err != nil {
		return model.MetricsResponse{}, err
	}

	// toDateTime: a one-day interval would otherwise come back as a Date.
	q := `SELECT toDateTime(toStartOfInterval(start_time, ` + sqlInterval + `, 'UTC'), 'UTC') AS b,
			count() AS trace_count,
			countIf(status = 'ERROR') AS error_count,
			quantile(0.50)(duration_ms) AS p50,
			quantile(0.95)(duration_ms) AS p95,
			sum(total_tokens) AS total_tokens,
			sum(cost_usd) AS cost_usd
		FROM tracewell.traces FINAL
		WHERE project_id = ?
			AND start_time >= fromUnixTimestamp64Micro(?)
			AND start_time < fromUnixTimestamp64Micro(?)`
	args := []any{p.ProjectID, p.From.UnixMicro(), p.To.UnixMicro()}
	if p.Model != "" {
		q += ` AND trace_id GLOBAL IN (
			SELECT trace_id FROM tracewell.spans FINAL
			WHERE project_id = ? AND kind = 'GENERATION' AND model = ?
				AND start_time >= fromUnixTimestamp64Micro(?)
		)`
		args = append(args, p.ProjectID, p.Model, p.From.UnixMicro())
	}
	q += ` GROUP BY b ORDER BY b ASC`

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return model.MetricsResponse{}, err
	}
	raw := map[int64]model.MetricPoint{}
	for rows.Next() {
		var slot time.Time
		var pt model.MetricPoint
		if err := rows.Scan(&slot, &pt.TraceCount, &pt.ErrorCount, &pt.P50LatencyMs, &pt.P95LatencyMs, &pt.TotalTokens, &pt.CostUsd); err != nil {
			rows.Close()
			return model.MetricsResponse{}, err
		}
		pt.P50LatencyMs = cleanFloat(pt.P50LatencyMs)
		pt.P95LatencyMs = cleanFloat(pt.P95LatencyMs)
		raw[slot.UTC().Unix()] = pt
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return model.MetricsResponse{}, err
	}

	points, err := BuildMetricPoints(p.From, p.To, step, raw)
	if err != nil {
		return model.MetricsResponse{}, err
	}

	mRows, err := c.Conn.Query(ctx, `SELECT DISTINCT model
		FROM tracewell.spans FINAL
		WHERE project_id = ? AND kind = 'GENERATION' AND model != ''
			AND start_time >= fromUnixTimestamp64Micro(?)
			AND start_time < fromUnixTimestamp64Micro(?)
		ORDER BY model ASC`, p.ProjectID, p.From.UnixMicro(), p.To.UnixMicro())
	if err != nil {
		return model.MetricsResponse{}, err
	}
	defer mRows.Close()
	models := []string{}
	for mRows.Next() {
		var m string
		if err := mRows.Scan(&m); err != nil {
			return model.MetricsResponse{}, err
		}
		models = append(models, m)
	}
	if err := mRows.Err(); err != nil {
		return model.MetricsResponse{}, err
	}
	return model.MetricsResponse{Bucket: bucket, Points: points, Models: models}, nil
}

// GetEvalsSummary aggregates evaluator counts, average score and fail count (score < 0.5).
func (c *ClickHouse) GetEvalsSummary(ctx context.Context, p EvalsSummaryParams) ([]model.EvaluatorSummary, error) {
	defer observeCH("/v1/evals/summary", time.Now())

	q := `SELECT evaluator,
			count() AS cnt,
			avg(score) AS avg_score,
			countIf(score < 0.5) AS fail_count
		FROM tracewell.evals FINAL
		WHERE project_id = ?`
	args := []any{p.ProjectID}
	if !p.From.IsZero() {
		q += ` AND created_at >= fromUnixTimestamp64Micro(?)`
		args = append(args, p.From.UnixMicro())
	}
	if !p.To.IsZero() {
		q += ` AND created_at < fromUnixTimestamp64Micro(?)`
		args = append(args, p.To.UnixMicro())
	}
	q += ` GROUP BY evaluator ORDER BY evaluator ASC`

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.EvaluatorSummary{}
	for rows.Next() {
		var e model.EvaluatorSummary
		if err := rows.Scan(&e.Evaluator, &e.Count, &e.AvgScore, &e.FailCount); err != nil {
			return nil, err
		}
		e.AvgScore = cleanFloat(e.AvgScore)
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetEvalFailures returns the newest failed evals (score < 0.5, the cutoff GetEvalsSummary uses), each
// with its span's name and its trace's name, session and user. One table per query, so it runs the
// same on the 2x2 Distributed cluster as on a single node.
func (c *ClickHouse) GetEvalFailures(ctx context.Context, p EvalFailuresParams) ([]model.EvalFailure, error) {
	defer observeCH("/v1/evals/failures", time.Now())

	q := `SELECT trace_id, span_id, evaluator, score, label, reasoning, created_at
		FROM tracewell.evals FINAL
		WHERE project_id = ? AND score < 0.5`
	args := []any{p.ProjectID}
	if !p.From.IsZero() {
		q += ` AND created_at >= fromUnixTimestamp64Micro(?)`
		args = append(args, p.From.UnixMicro())
	}
	if !p.To.IsZero() {
		q += ` AND created_at < fromUnixTimestamp64Micro(?)`
		args = append(args, p.To.UnixMicro())
	}
	if p.Evaluator != "" {
		q += ` AND evaluator = ?`
		args = append(args, p.Evaluator)
	}
	q += ` ORDER BY created_at DESC, trace_id ASC, span_id ASC, evaluator ASC LIMIT ?`
	args = append(args, p.Limit)

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.EvalFailure{}
	traceIDs := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var f model.EvalFailure
		var created time.Time
		if err := rows.Scan(&f.TraceID, &f.SpanID, &f.Evaluator, &f.Score, &f.Label, &f.Reasoning, &created); err != nil {
			return nil, err
		}
		f.Score = cleanFloat(f.Score)
		f.CreatedAt = model.Time(created)
		out = append(out, f)
		if !seen[f.TraceID] {
			seen[f.TraceID] = true
			traceIDs = append(traceIDs, f.TraceID)
		}
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}

	spanNames := map[[2]string]string{}
	sRows, err := c.Conn.Query(ctx, `SELECT trace_id, span_id, name FROM tracewell.spans FINAL
		WHERE project_id = ? AND trace_id IN ?`, p.ProjectID, traceIDs)
	if err != nil {
		return nil, err
	}
	defer sRows.Close()
	for sRows.Next() {
		var traceID, spanID, name string
		if err := sRows.Scan(&traceID, &spanID, &name); err != nil {
			return nil, err
		}
		spanNames[[2]string{traceID, spanID}] = name
	}
	if err := sRows.Err(); err != nil {
		return nil, err
	}

	type traceInfo struct{ name, session, user string }
	infos := map[string]traceInfo{}
	tRows, err := c.Conn.Query(ctx, `SELECT trace_id, name, session_id, user_id FROM tracewell.traces FINAL
		WHERE project_id = ? AND trace_id IN ?`, p.ProjectID, traceIDs)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var id string
		var ti traceInfo
		if err := tRows.Scan(&id, &ti.name, &ti.session, &ti.user); err != nil {
			return nil, err
		}
		infos[id] = ti
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		out[i].SpanName = spanNames[[2]string{out[i].TraceID, out[i].SpanID}]
		ti := infos[out[i].TraceID]
		out[i].TraceName, out[i].SessionID, out[i].UserID = ti.name, ti.session, ti.user
	}
	return out, nil
}

// GetTagBreakdown groups traces by each tag that starts with TagPrefix (for example one row per
// "customer:<slug>"), with trace count, error count, spend and p95 latency, highest spend first.
// A trace with two matching tags counts in both rows.
func (c *ClickHouse) GetTagBreakdown(ctx context.Context, p TagBreakdownParams) ([]model.TagBreakdown, error) {
	defer observeCH("/v1/metrics/breakdown", time.Now())

	q := `SELECT tag,
			count() AS trace_count,
			countIf(status = 'ERROR') AS error_count,
			sum(cost_usd) AS cost,
			quantile(0.95)(duration_ms) AS p95
		FROM tracewell.traces FINAL
		ARRAY JOIN tags AS tag
		WHERE project_id = ? AND startsWith(tag, ?)`
	args := []any{p.ProjectID, p.TagPrefix}
	if !p.From.IsZero() {
		q += ` AND start_time >= fromUnixTimestamp64Micro(?)`
		args = append(args, p.From.UnixMicro())
	}
	if !p.To.IsZero() {
		q += ` AND start_time < fromUnixTimestamp64Micro(?)`
		args = append(args, p.To.UnixMicro())
	}
	q += ` GROUP BY tag ORDER BY cost DESC, tag ASC LIMIT ?`
	args = append(args, p.Limit)

	rows, err := c.Conn.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.TagBreakdown{}
	for rows.Next() {
		var b model.TagBreakdown
		if err := rows.Scan(&b.Tag, &b.TraceCount, &b.ErrorCount, &b.CostUsd, &b.P95LatencyMs); err != nil {
			return nil, err
		}
		b.Value = strings.TrimPrefix(b.Tag, p.TagPrefix)
		b.CostUsd = cleanFloat(b.CostUsd)
		b.P95LatencyMs = cleanFloat(b.P95LatencyMs)
		out = append(out, b)
	}
	return out, rows.Err()
}

const (
	maxIntegrityInstances   = 100
	maxIntegrityMissingSeqs = 20
)

// ComputeMissingSeqs returns up to limit missing 1-based sequence numbers in [1, maxSeq]
// that do not appear in present. The returned slice is always non-nil.
func ComputeMissingSeqs(maxSeq uint64, present []uint64, limit int) []uint64 {
	missing := []uint64{}
	if maxSeq == 0 || limit <= 0 {
		return missing
	}
	sorted := slices.Clone(present)
	slices.Sort(sorted)

	var expected uint64 = 1
	for _, seq := range sorted {
		if seq == 0 || seq > maxSeq {
			continue
		}
		if seq < expected {
			continue
		}
		for expected < seq && len(missing) < limit {
			missing = append(missing, expected)
			expected++
		}
		if len(missing) >= limit {
			return missing
		}
		expected = seq + 1
	}
	for expected <= maxSeq && len(missing) < limit {
		missing = append(missing, expected)
		expected++
	}
	return missing
}

// GetIntegrity scans tracewell.ingest_batches FINAL for a project and returns sequence
// completeness across the newest 100 SDK instances by last_seen.
func (c *ClickHouse) GetIntegrity(ctx context.Context, projectID string) (model.IntegrityResponse, error) {
	defer observeCH("/v1/integrity", time.Now())

	rows, err := c.Conn.Query(ctx, `SELECT
			sdk_instance_id,
			max(batch_seq) AS max_seq,
			count() AS stored_batches,
			sum(trace_count) AS stored_traces,
			max(ingested_at) AS last_seen,
			if(max(batch_seq) > count(), groupArray(batch_seq), emptyArrayUInt64()) AS seqs
		FROM tracewell.ingest_batches FINAL
		WHERE project_id = ? AND sdk_instance_id != '' AND batch_seq > 0
		GROUP BY sdk_instance_id
		ORDER BY last_seen DESC, sdk_instance_id DESC
		LIMIT ?`, projectID, maxIntegrityInstances)
	if err != nil {
		return model.IntegrityResponse{}, err
	}
	defer rows.Close()

	instances := []model.IntegrityInstance{}
	var summary model.IntegritySummary
	for rows.Next() {
		var inst model.IntegrityInstance
		var lastSeen time.Time
		var seqs []uint64
		if err := rows.Scan(&inst.SDKInstanceID, &inst.MaxSeq, &inst.StoredBatches, &inst.StoredTraces, &lastSeen, &seqs); err != nil {
			return model.IntegrityResponse{}, err
		}
		inst.LastSeen = model.Time(lastSeen)
		if inst.MaxSeq > inst.StoredBatches {
			inst.MissingSeqs = ComputeMissingSeqs(inst.MaxSeq, seqs, maxIntegrityMissingSeqs)
			summary.OpenGaps += inst.MaxSeq - inst.StoredBatches
		} else {
			inst.MissingSeqs = []uint64{}
		}
		summary.ExpectedBatches += inst.MaxSeq
		summary.StoredBatches += inst.StoredBatches
		summary.StoredTraces += inst.StoredTraces
		instances = append(instances, inst)
	}
	if err := rows.Err(); err != nil {
		return model.IntegrityResponse{}, err
	}
	summary.SDKInstances = len(instances)
	return model.IntegrityResponse{
		Summary:   summary,
		Instances: instances,
	}, nil
}
