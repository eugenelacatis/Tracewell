// Package model holds the JSON shapes query-svc returns. Field names and nesting follow
// docs/contracts/http.md.
package model

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

// Trace is one item of GET /v1/traces and the "trace" object of GET /v1/traces/{traceId}.
type Trace struct {
	TraceID     string   `json:"traceId"`
	Name        string   `json:"name"`
	SessionID   string   `json:"sessionId"`
	UserID      string   `json:"userId"`
	Tags        []string `json:"tags"`
	StartTime   Time     `json:"startTime"`
	EndTime     Time     `json:"endTime"`
	DurationMs  float64  `json:"durationMs"`
	Status      string   `json:"status"`
	SpanCount   uint32   `json:"spanCount"`
	TotalTokens uint64   `json:"totalTokens"`
	CostUsd     float64  `json:"costUsd"`
}

type Usage struct {
	PromptTokens     uint32  `json:"promptTokens"`
	CompletionTokens uint32  `json:"completionTokens"`
	TotalTokens      uint32  `json:"totalTokens"`
	CostUsd          float64 `json:"costUsd"`
}

type Generation struct {
	Provider   string          `json:"provider"`
	Model      string          `json:"model"`
	Prompt     string          `json:"prompt"`
	Completion string          `json:"completion"`
	Params     json.RawMessage `json:"params"`
	Usage      Usage           `json:"usage"`
}

type Span struct {
	SpanID       string          `json:"spanId"`
	ParentSpanID string          `json:"parentSpanId"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	StartTime    Time            `json:"startTime"`
	EndTime      Time            `json:"endTime"`
	DurationMs   float64         `json:"durationMs"`
	Status       string          `json:"status"`
	ErrorMessage string          `json:"errorMessage"`
	Generation   *Generation     `json:"generation"`
	Metadata     json.RawMessage `json:"metadata"`
}

type Eval struct {
	SpanID    string  `json:"spanId"`
	Evaluator string  `json:"evaluator"`
	Score     float64 `json:"score"`
	Label     string  `json:"label"`
	Reasoning string  `json:"reasoning"`
	CreatedAt Time    `json:"createdAt"`
}

type TraceList struct {
	Traces     []Trace `json:"traces"`
	NextCursor *string `json:"nextCursor"`
}

type TraceDetail struct {
	Trace Trace  `json:"trace"`
	Spans []Span `json:"spans"`
	Evals []Eval `json:"evals"`
}

// Auth and tenancy models (round 2).

type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type LoginResponse struct {
	Token     string `json:"token"`
	ExpiresAt Time   `json:"expiresAt"`
	User      User   `json:"user"`
}

type ProjectSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type OrgSummary struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Role     string           `json:"role"`
	Projects []ProjectSummary `json:"projects"`
}

type MeResponse struct {
	User User         `json:"user"`
	Orgs []OrgSummary `json:"orgs"`
}

type CreateProjectRequest struct {
	OrgID string `json:"orgId"`
	Name  string `json:"name"`
}

type Project struct {
	ID    string `json:"id"`
	OrgID string `json:"orgId"`
	Name  string `json:"name"`
}

type CreateAPIKeyRequest struct {
	Name string `json:"name"`
}

type CreatedAPIKey struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	KeyPrefix string `json:"keyPrefix"`
	Key       string `json:"key"`
}

type APIKey struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	KeyPrefix string `json:"keyPrefix"`
	CreatedAt Time   `json:"createdAt"`
	RevokedAt *Time  `json:"revokedAt"`
}

type APIKeyList struct {
	APIKeys []APIKey `json:"apiKeys"`
}

// Sessions, metrics and eval summary models (round 2).

type Session struct {
	SessionID   string  `json:"sessionId"`
	UserID      string  `json:"userId"`
	TraceCount  uint64  `json:"traceCount"`
	ErrorCount  uint64  `json:"errorCount"`
	FirstSeen   Time    `json:"firstSeen"`
	LastSeen    Time    `json:"lastSeen"`
	TotalTokens uint64  `json:"totalTokens"`
	CostUsd     float64 `json:"costUsd"`
}

type SessionList struct {
	Sessions   []Session `json:"sessions"`
	NextCursor *string   `json:"nextCursor"`
}

type SessionDetail struct {
	Session Session `json:"session"`
	Traces  []Trace `json:"traces"`
}

type MetricPoint struct {
	T            Time    `json:"t"`
	TraceCount   uint64  `json:"traceCount"`
	ErrorCount   uint64  `json:"errorCount"`
	P50LatencyMs float64 `json:"p50LatencyMs"`
	P95LatencyMs float64 `json:"p95LatencyMs"`
	TotalTokens  uint64  `json:"totalTokens"`
	CostUsd      float64 `json:"costUsd"`
}

type MetricsResponse struct {
	Bucket string        `json:"bucket"`
	Points []MetricPoint `json:"points"`
	Models []string      `json:"models"`
}

type EvaluatorSummary struct {
	Evaluator string  `json:"evaluator"`
	Count     uint64  `json:"count"`
	AvgScore  float64 `json:"avgScore"`
	FailCount uint64  `json:"failCount"`
}

type EvalsSummaryResponse struct {
	Evaluators []EvaluatorSummary `json:"evaluators"`
}

// EvalFailure is one failed eval (score < 0.5) with enough context to link to its trace.
type EvalFailure struct {
	TraceID   string  `json:"traceId"`
	SpanID    string  `json:"spanId"`
	SpanName  string  `json:"spanName"`
	Evaluator string  `json:"evaluator"`
	Score     float64 `json:"score"`
	Label     string  `json:"label"`
	Reasoning string  `json:"reasoning"`
	CreatedAt Time    `json:"createdAt"`
	TraceName string  `json:"traceName"`
	SessionID string  `json:"sessionId"`
	UserID    string  `json:"userId"`
}

type EvalFailuresResponse struct {
	Failures []EvalFailure `json:"failures"`
}

// TagBreakdown is one tag's rollup in GET /v1/metrics/breakdown.
type TagBreakdown struct {
	Tag          string  `json:"tag"`   // the whole tag, such as "customer:lumen-labs"
	Value        string  `json:"value"` // the tag without the prefix, such as "lumen-labs"
	TraceCount   uint64  `json:"traceCount"`
	ErrorCount   uint64  `json:"errorCount"`
	CostUsd      float64 `json:"costUsd"`
	P95LatencyMs float64 `json:"p95LatencyMs"`
}

type TagBreakdownResponse struct {
	TagPrefix string         `json:"tagPrefix"`
	Groups    []TagBreakdown `json:"groups"`
}

// Alert rule and event models (round 2).

type AlertRule struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Metric          string  `json:"metric"`
	Threshold       float64 `json:"threshold"`
	WindowSeconds   int     `json:"windowSeconds"`
	CooldownSeconds int     `json:"cooldownSeconds"`
	Channel         string  `json:"channel"`
	Target          string  `json:"target"`
	Enabled         bool    `json:"enabled"`
	CreatedAt       Time    `json:"createdAt"`
	UpdatedAt       Time    `json:"updatedAt"`
}

type AlertRuleList struct {
	AlertRules []AlertRule `json:"alertRules"`
}

// AlertRulePatch carries the writable fields for POST and PATCH /v1/alert-rules.
type AlertRulePatch struct {
	Name            *string  `json:"name"`
	Metric          *string  `json:"metric"`
	Threshold       *float64 `json:"threshold"`
	WindowSeconds   *int     `json:"windowSeconds"`
	CooldownSeconds *int     `json:"cooldownSeconds"`
	Channel         *string  `json:"channel"`
	Target          *string  `json:"target"`
	Enabled         *bool    `json:"enabled"`
}

// ValidateAlertRule enforces docs/contracts/http.md validation rules and names the bad field.
func ValidateAlertRule(r AlertRule) error {
	if strings.TrimSpace(r.Name) == "" {
		return errors.New("name is required")
	}
	switch r.Metric {
	case "error_rate", "cost_usd", "p95_latency_ms":
	default:
		return errors.New("metric must be error_rate, cost_usd or p95_latency_ms")
	}
	if r.Threshold < 0 {
		return errors.New("threshold must be >= 0")
	}
	if r.Metric == "error_rate" && r.Threshold > 1 {
		return errors.New("threshold must be <= 1 for error_rate")
	}
	if r.WindowSeconds < 10 || r.WindowSeconds > 3600 {
		return errors.New("windowSeconds must be between 10 and 3600")
	}
	if r.CooldownSeconds < r.WindowSeconds {
		return errors.New("cooldownSeconds must be >= windowSeconds")
	}
	switch r.Channel {
	case "log":
		if r.Target != "" {
			return errors.New("target must be empty for log channel")
		}
	case "webhook", "slack":
		u, err := url.Parse(r.Target)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("target must be an https:// URL")
		}
	default:
		return errors.New("channel must be log, webhook or slack")
	}
	return nil
}

type AlertEvent struct {
	ID        string  `json:"id"`
	RuleID    string  `json:"ruleId"`
	RuleName  string  `json:"ruleName"`
	Metric    string  `json:"metric"`
	Value     float64 `json:"value"`
	Threshold float64 `json:"threshold"`
	Message   string  `json:"message"`
	FiredAt   Time    `json:"firedAt"`
}

type AlertEventList struct {
	AlertEvents []AlertEvent `json:"alertEvents"`
	NextCursor  *string      `json:"nextCursor"`
}

// Integrity models (round 3).

type IntegritySummary struct {
	SDKInstances    int    `json:"sdkInstances"`
	ExpectedBatches uint64 `json:"expectedBatches"`
	StoredBatches   uint64 `json:"storedBatches"`
	OpenGaps        uint64 `json:"openGaps"`
	StoredTraces    uint64 `json:"storedTraces"`
	DLQMessages     *int64 `json:"dlqMessages"`
}

type IntegrityInstance struct {
	SDKInstanceID string   `json:"sdkInstanceId"`
	MaxSeq        uint64   `json:"maxSeq"`
	StoredBatches uint64   `json:"storedBatches"`
	MissingSeqs   []uint64 `json:"missingSeqs"`
	StoredTraces  uint64   `json:"storedTraces"`
	LastSeen      Time     `json:"lastSeen"`
}

type ConsumerLag struct {
	Writer  *int64 `json:"writer"`
	Evals   *int64 `json:"evals"`
	Alerter *int64 `json:"alerter"`
}

type IntegrityResponse struct {
	Summary     IntegritySummary    `json:"summary"`
	Instances   []IntegrityInstance `json:"instances"`
	ConsumerLag *ConsumerLag        `json:"consumerLag"`
}

// Time marshals as RFC 3339 in UTC with trailing zeros trimmed ("2026-10-26T17:04:06.2Z").
type Time time.Time

func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Time(t).UTC().Format(time.RFC3339Nano))
}

// SpanRow is a raw row from tracewell.spans, before it becomes a Span.
type SpanRow struct {
	SpanID, ParentSpanID, Name, Kind string
	StartTime, EndTime               time.Time
	DurationMs                       float64
	Status, ErrorMessage             string
	Provider, Model                  string
	Prompt, Completion, Params       string
	PromptTokens, CompletionTokens   uint32
	TotalTokens                      uint32
	CostUsd                          float64
	Metadata                         string
}

// ToSpan applies the contract's mapping rules: enums lose any proto prefix, generation is null
// unless kind is GENERATION, and JSON columns are passed through as objects.
func (r SpanRow) ToSpan() Span {
	s := Span{
		SpanID:       r.SpanID,
		ParentSpanID: r.ParentSpanID,
		Name:         r.Name,
		Kind:         Enum(r.Kind, "SPAN_KIND_"),
		StartTime:    Time(r.StartTime),
		EndTime:      Time(r.EndTime),
		DurationMs:   r.DurationMs,
		Status:       Enum(r.Status, "STATUS_"),
		ErrorMessage: r.ErrorMessage,
		Metadata:     JSONObject(r.Metadata),
	}
	if s.Kind == "GENERATION" {
		s.Generation = &Generation{
			Provider:   r.Provider,
			Model:      r.Model,
			Prompt:     r.Prompt,
			Completion: r.Completion,
			Params:     JSONObject(r.Params),
			Usage: Usage{
				PromptTokens:     r.PromptTokens,
				CompletionTokens: r.CompletionTokens,
				TotalTokens:      r.TotalTokens,
				CostUsd:          r.CostUsd,
			},
		}
	}
	return s
}

// Enum returns a stored enum value in the contract's form: no proto prefix, and "UNSPECIFIED"
// when empty. ClickHouse should already hold unprefixed values; this keeps the API stable if a
// prefixed value slips through.
func Enum(v, prefix string) string {
	v = strings.TrimPrefix(v, prefix)
	if v == "" {
		return "UNSPECIFIED"
	}
	return v
}

// JSONObject turns a JSON column into a raw object, using {} for empty or malformed values so one
// bad row can't break the whole response.
func JSONObject(s string) json.RawMessage {
	if s == "" || !json.Valid([]byte(s)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}
