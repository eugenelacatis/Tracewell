// Package api is query-svc's HTTP layer: routes, auth and tenancy middleware, response caching,
// errors and structured request logging.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/eugenelacatis/tracewell/services/query/internal/auth"
	"github.com/eugenelacatis/tracewell/services/query/internal/cache"
	"github.com/eugenelacatis/tracewell/services/query/internal/model"
	"github.com/eugenelacatis/tracewell/services/query/internal/store"
)

// Store is what the handlers need from ClickHouse.
type Store interface {
	ListTraces(ctx context.Context, p store.ListParams) ([]model.Trace, error)
	GetTrace(ctx context.Context, projectID, traceID string) (model.TraceDetail, error)
	ListSessions(ctx context.Context, p store.SessionListParams) ([]model.Session, error)
	GetSession(ctx context.Context, projectID, sessionID string) (model.SessionDetail, error)
	GetMetrics(ctx context.Context, p store.MetricsParams) (model.MetricsResponse, error)
	GetEvalsSummary(ctx context.Context, p store.EvalsSummaryParams) ([]model.EvaluatorSummary, error)
	GetEvalFailures(ctx context.Context, p store.EvalFailuresParams) ([]model.EvalFailure, error)
	GetTagBreakdown(ctx context.Context, p store.TagBreakdownParams) ([]model.TagBreakdown, error)
	GetIntegrity(ctx context.Context, projectID string) (model.IntegrityResponse, error)
}

// MetricsClient queries Prometheus for live Kafka DLQ and consumer-lag counts.
type MetricsClient interface {
	IntegrityMetrics(ctx context.Context) (dlq *int64, lag *model.ConsumerLag)
}

// MetaStore is what the handlers need from Postgres for users, orgs, projects, API keys and alerts.
type MetaStore interface {
	UserByEmail(ctx context.Context, lowerEmail string) (store.UserAuthRow, error)
	Me(ctx context.Context, userID string) (model.MeResponse, error)
	CanAccessProject(ctx context.Context, userID, projectID string) (bool, error)
	CreateProject(ctx context.Context, userID, projectID, orgID, name string) (model.Project, error)
	CreateAPIKey(ctx context.Context, projectID, name, keyPrefix, keyHash string) (string, error)
	ListAPIKeys(ctx context.Context, projectID string) ([]model.APIKey, error)
	RevokeAPIKey(ctx context.Context, projectID string, keyID int64) (string, error)
	ListAlertRules(ctx context.Context, projectID string) ([]model.AlertRule, error)
	GetAlertRule(ctx context.Context, projectID string, id int64) (model.AlertRule, error)
	CreateAlertRule(ctx context.Context, projectID string, in model.AlertRule) (model.AlertRule, error)
	UpdateAlertRule(ctx context.Context, projectID string, id int64, in model.AlertRule) (model.AlertRule, error)
	DeleteAlertRule(ctx context.Context, projectID string, id int64) error
	ListAlertEvents(ctx context.Context, q store.AlertEventParams) ([]model.AlertEvent, error)
}

// Keys resolves an API key to a project_id.
type Keys interface {
	ProjectID(ctx context.Context, key string) (string, error)
}

// Pinger is a dependency /readyz checks.
type Pinger func(ctx context.Context) error

type Server struct {
	Store    Store
	Meta     MetaStore
	Keys     Keys
	Sessions auth.Sessions
	Cache    cache.Store
	Prom     MetricsClient
	Ready    map[string]Pinger
	Logger   *slog.Logger
	Now      func() time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

var requestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "query_http_request_duration_seconds",
	Help: "HTTP request latency by route and status.",
}, []string{"route", "status"})

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.Handle("GET /metrics", promhttp.Handler())

	// Auth and tenancy (round 2).
	mux.Handle("POST /v1/auth/login", s.instrument("/v1/auth/login", http.HandlerFunc(s.login)))
	mux.Handle("POST /v1/auth/logout", s.instrument("/v1/auth/logout", s.requireSession(s.logout)))
	mux.Handle("GET /v1/me", s.instrument("/v1/me", s.requireSession(s.me)))
	mux.Handle("POST /v1/projects", s.instrument("/v1/projects", s.requireSession(s.createProject)))
	mux.Handle("POST /v1/projects/{projectId}/api-keys", s.instrument("/v1/projects/{projectId}/api-keys", s.requireSession(s.createAPIKey)))
	mux.Handle("GET /v1/projects/{projectId}/api-keys", s.instrument("/v1/projects/{projectId}/api-keys", s.requireSession(s.listAPIKeys)))
	mux.Handle("DELETE /v1/projects/{projectId}/api-keys/{id}", s.instrument("/v1/projects/{projectId}/api-keys/{id}", s.requireSession(s.revokeAPIKey)))

	// Project-scoped ClickHouse read routes (cached in Redis for 10s).
	mux.Handle("GET /v1/traces", s.instrument("/v1/traces", s.requireProject(s.cached(s.listTraces))))
	mux.Handle("GET /v1/traces/{traceId}", s.instrument("/v1/traces/{traceId}", s.requireProject(s.cached(s.getTrace))))
	mux.Handle("GET /v1/sessions", s.instrument("/v1/sessions", s.requireProject(s.cached(s.listSessions))))
	mux.Handle("GET /v1/sessions/{sessionId}", s.instrument("/v1/sessions/{sessionId}", s.requireProject(s.cached(s.getSession))))
	mux.Handle("GET /v1/metrics", s.instrument("/v1/metrics", s.requireProject(s.cached(s.getMetrics))))
	mux.Handle("GET /v1/evals/summary", s.instrument("/v1/evals/summary", s.requireProject(s.cached(s.getEvalsSummary))))
	mux.Handle("GET /v1/evals/failures", s.instrument("/v1/evals/failures", s.requireProject(s.cached(s.getEvalFailures))))
	mux.Handle("GET /v1/metrics/breakdown", s.instrument("/v1/metrics/breakdown", s.requireProject(s.cached(s.getTagBreakdown))))

	// Project-scoped alert rule and event routes (uncached so dashboard edits show immediately).
	mux.Handle("GET /v1/alert-rules", s.instrument("/v1/alert-rules", s.requireProject(s.listAlertRules)))
	mux.Handle("POST /v1/alert-rules", s.instrument("/v1/alert-rules", s.requireProject(s.createAlertRule)))
	mux.Handle("GET /v1/alert-rules/{id}", s.instrument("/v1/alert-rules/{id}", s.requireProject(s.getAlertRule)))
	mux.Handle("PATCH /v1/alert-rules/{id}", s.instrument("/v1/alert-rules/{id}", s.requireProject(s.patchAlertRule)))
	mux.Handle("DELETE /v1/alert-rules/{id}", s.instrument("/v1/alert-rules/{id}", s.requireProject(s.deleteAlertRule)))
	mux.Handle("GET /v1/alert-events", s.instrument("/v1/alert-events", s.requireProject(s.listAlertEvents)))

	// Project-scoped integrity route (uncached so live chaos and DLQ replay updates appear immediately).
	mux.Handle("GET /v1/integrity", s.instrument("/v1/integrity", s.requireProject(s.getIntegrity)))

	return mux
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	for name, ping := range s.Ready {
		if err := ping(ctx); err != nil {
			s.Logger.Warn("not ready", "dependency", name, "err", err)
			http.Error(w, name+" unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	_, _ = w.Write([]byte("ok"))
}

type ctxKey struct{}

type reqInfo struct {
	projectID string
	userID    string
	session   string
}

func info(ctx context.Context) *reqInfo {
	if ri, ok := ctx.Value(ctxKey{}).(*reqInfo); ok {
		return ri
	}
	return &reqInfo{}
}

func projectFrom(ctx context.Context) string { return info(ctx).projectID }
func userFrom(ctx context.Context) string    { return info(ctx).userID }
func sessionFrom(ctx context.Context) string { return info(ctx).session }

func bearerToken(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok = strings.TrimSpace(tok)
	return tok, ok && tok != ""
}

// requireSession authenticates a "tws_..." dashboard session token.
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := bearerToken(r)
		if !ok || !strings.HasPrefix(tok, auth.SessionPrefix) || s.Sessions == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid session")
			return
		}
		uid, err := s.Sessions.UserID(r.Context(), tok)
		if errors.Is(err, auth.ErrUnknownSession) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid session")
			return
		}
		if err != nil {
			s.Logger.Error("session lookup failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable", "session backend unavailable")
			return
		}
		ri := info(r.Context())
		ri.userID = uid
		ri.session = tok
		next(w, r)
	}
}

// requireProject resolves either an API key or a session + X-Tracewell-Project header to a project_id.
// Handlers only ever read project_id from the context, never from the request.
func (s *Server) requireProject(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := bearerToken(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing api key")
			return
		}
		if strings.HasPrefix(tok, auth.SessionPrefix) {
			if s.Sessions == nil || s.Meta == nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "invalid session")
				return
			}
			uid, err := s.Sessions.UserID(r.Context(), tok)
			if errors.Is(err, auth.ErrUnknownSession) {
				writeError(w, http.StatusUnauthorized, "unauthorized", "invalid session")
				return
			}
			if err != nil {
				s.Logger.Error("session lookup failed", "err", err)
				writeError(w, http.StatusServiceUnavailable, "unavailable", "session backend unavailable")
				return
			}
			pid := strings.TrimSpace(r.Header.Get("X-Tracewell-Project"))
			if pid == "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", "X-Tracewell-Project header is required")
				return
			}
			allowed, err := s.Meta.CanAccessProject(r.Context(), uid, pid)
			if err != nil {
				s.Logger.Error("project membership lookup failed", "user_id", uid, "project_id", pid, "err", err)
				writeError(w, http.StatusServiceUnavailable, "unavailable", "auth backend unavailable")
				return
			}
			if !allowed {
				writeError(w, http.StatusNotFound, "not_found", "project not found")
				return
			}
			ri := info(r.Context())
			ri.userID = uid
			ri.projectID = pid
			next(w, r)
			return
		}

		pid, err := s.Keys.ProjectID(r.Context(), tok)
		if errors.Is(err, auth.ErrUnknownKey) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid api key")
			return
		}
		if err != nil {
			s.Logger.Error("api key lookup failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable", "auth backend unavailable")
			return
		}
		info(r.Context()).projectID = pid
		next(w, r)
	}
}

type bodyRecorder struct {
	header http.Header
	buf    bytes.Buffer
	status int
}

func (b *bodyRecorder) Header() http.Header         { return b.header }
func (b *bodyRecorder) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *bodyRecorder) WriteHeader(code int)        { b.status = code }

// cached serves project-scoped 200 GET responses from Redis for 10s, failing open when Redis errors.
func (s *Server) cached(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Cache == nil {
			next(w, r)
			return
		}
		pid := projectFrom(r.Context())
		key := cache.Key(pid, r.URL.Path, r.URL.Query())
		if cachedBody, hit, err := s.Cache.Get(r.Context(), key); err != nil {
			s.Logger.Warn("cache get failed, serving from store", "project_id", pid, "err", err)
			cache.RequestsTotal.WithLabelValues("miss").Inc()
		} else if hit {
			cache.RequestsTotal.WithLabelValues("hit").Inc()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cachedBody)
			return
		} else {
			cache.RequestsTotal.WithLabelValues("miss").Inc()
		}

		rec := &bodyRecorder{header: make(http.Header), status: http.StatusOK}
		next(rec, r)
		for k, vals := range rec.header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.Header().Set("X-Cache", "MISS")
		w.WriteHeader(rec.status)
		body := rec.buf.Bytes()
		_, _ = w.Write(body)

		if rec.status == http.StatusOK {
			if err := s.Cache.Set(r.Context(), key, body, cache.DefaultTTL); err != nil {
				s.Logger.Warn("cache set failed", "project_id", pid, "err", err)
			}
		}
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.Meta == nil || s.Sessions == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "auth backend unavailable")
		return
	}
	var req model.LoginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "invalid json body")
		return
	}
	lowerEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if lowerEmail == "" || req.Password == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid email or password")
		return
	}

	if err := s.Sessions.AllowLogin(r.Context(), lowerEmail); errors.Is(err, auth.ErrRateLimited) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
		return
	} else if err != nil {
		s.Logger.Warn("login rate limit check failed", "err", err)
	}

	row, err := s.Meta.UserByEmail(r.Context(), lowerEmail)
	if errors.Is(err, store.ErrNotFound) {
		_ = auth.CheckPassword("", req.Password)
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid email or password")
		return
	}
	if err != nil {
		s.Logger.Error("user lookup failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "auth backend unavailable")
		return
	}
	if !auth.CheckPassword(row.PasswordHash, req.Password) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid email or password")
		return
	}

	tok, exp, err := s.Sessions.CreateSession(r.Context(), row.User.ID, auth.SessionTTL)
	if err != nil {
		s.Logger.Error("create session failed", "user_id", row.User.ID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "session backend unavailable")
		return
	}
	writeJSON(w, http.StatusOK, model.LoginResponse{
		Token:     tok,
		ExpiresAt: model.Time(exp),
		User:      row.User,
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.DeleteSession(r.Context(), sessionFrom(r.Context())); err != nil {
		s.Logger.Error("delete session failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "session backend unavailable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	uid := userFrom(r.Context())
	resp, err := s.Meta.Me(r.Context(), uid)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid session")
		return
	}
	if err != nil {
		s.Logger.Error("me lookup failed", "user_id", uid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req model.CreateProjectRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "invalid json body")
		return
	}
	req.OrgID = strings.TrimSpace(req.OrgID)
	req.Name = strings.TrimSpace(req.Name)
	if req.OrgID == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "orgId is required")
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "name is required")
		return
	}
	pid, err := auth.NewProjectID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to generate project id")
		return
	}
	pr, err := s.Meta.CreateProject(r.Context(), userFrom(r.Context()), pid, req.OrgID, req.Name)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "org not found")
		return
	}
	if errors.Is(err, store.ErrForbidden) {
		writeError(w, http.StatusForbidden, "forbidden", "must be owner of org")
		return
	}
	if err != nil {
		s.Logger.Error("create project failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	info(r.Context()).projectID = pr.ID
	writeJSON(w, http.StatusCreated, pr)
}

func (s *Server) checkSessionProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	pid := r.PathValue("projectId")
	allowed, err := s.Meta.CanAccessProject(r.Context(), userFrom(r.Context()), pid)
	if err != nil {
		s.Logger.Error("project access check failed", "project_id", pid, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "auth backend unavailable")
		return "", false
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "not_found", "project not found")
		return "", false
	}
	info(r.Context()).projectID = pid
	return pid, true
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.checkSessionProject(w, r)
	if !ok {
		return
	}
	var req model.CreateAPIKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "invalid json body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "name is required")
		return
	}
	key, prefix, hash, err := auth.NewAPIKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to generate api key")
		return
	}
	id, err := s.Meta.CreateAPIKey(r.Context(), pid, req.Name, prefix, hash)
	if err != nil {
		s.Logger.Error("create api key failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusCreated, model.CreatedAPIKey{
		ID:        id,
		Name:      req.Name,
		KeyPrefix: prefix,
		Key:       key,
	})
}

func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.checkSessionProject(w, r)
	if !ok {
		return
	}
	keys, err := s.Meta.ListAPIKeys(r.Context(), pid)
	if err != nil {
		s.Logger.Error("list api keys failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, model.APIKeyList{APIKeys: keys})
}

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.checkSessionProject(w, r)
	if !ok {
		return
	}
	keyID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || keyID <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "api key not found")
		return
	}
	keyHash, err := s.Meta.RevokeAPIKey(r.Context(), pid, keyID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "api key not found")
		return
	}
	if err != nil {
		s.Logger.Error("revoke api key failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	if ev, ok := s.Keys.(interface{ EvictHash(string) }); ok {
		ev.EvictHash(keyHash)
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseTimeBounds(q map[string][]string) (from, to time.Time, errMsg string) {
	for _, item := range []struct {
		name string
		dst  *time.Time
	}{{"from", &from}, {"to", &to}} {
		vals := q[item.name]
		if len(vals) > 0 && vals[0] != "" {
			t, err := time.Parse(time.RFC3339Nano, vals[0])
			if err != nil {
				return time.Time{}, time.Time{}, item.name + " must be RFC 3339"
			}
			*item.dst = t.UTC()
		}
	}
	return from, to, ""
}

func (s *Server) listTraces(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()

	limit, err := ParseLimit(q.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	from, to, errMsg := parseTimeBounds(q)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	p := store.ListParams{ProjectID: pid, From: from, To: to, Limit: limit + 1}
	if v := q.Get("cursor"); v != "" {
		c, err := DecodeCursor(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "invalid cursor")
			return
		}
		p.AfterStartTime, p.AfterTraceID = c.StartTime, c.TraceID
	}

	traces, err := s.Store.ListTraces(r.Context(), p)
	if err != nil {
		s.Logger.Error("list traces failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	resp := model.TraceList{Traces: traces}
	if len(traces) > limit {
		resp.Traces = traces[:limit]
		last := resp.Traces[limit-1]
		next := EncodeCursor(Cursor{StartTime: time.Time(last.StartTime), TraceID: last.TraceID})
		resp.NextCursor = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getTrace(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	tid := r.PathValue("traceId")
	d, err := s.Store.GetTrace(r.Context(), pid, tid)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "trace not found")
		return
	}
	if err != nil {
		s.Logger.Error("get trace failed", "project_id", pid, "trace_id", tid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()

	limit, err := ParseLimit(q.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	from, to, errMsg := parseTimeBounds(q)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	p := store.SessionListParams{ProjectID: pid, From: from, To: to, Limit: limit + 1}
	if v := q.Get("cursor"); v != "" {
		c, err := DecodeCursor(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "invalid cursor")
			return
		}
		p.AfterLastSeen, p.AfterSessionID = c.StartTime, c.TraceID
	}

	sessions, err := s.Store.ListSessions(r.Context(), p)
	if err != nil {
		s.Logger.Error("list sessions failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	resp := model.SessionList{Sessions: sessions}
	if len(sessions) > limit {
		resp.Sessions = sessions[:limit]
		last := resp.Sessions[limit-1]
		next := EncodeCursor(Cursor{StartTime: time.Time(last.LastSeen), TraceID: last.SessionID})
		resp.NextCursor = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	sid := r.PathValue("sessionId")
	d, err := s.Store.GetSession(r.Context(), pid, sid)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.Logger.Error("get session failed", "project_id", pid, "session_id", sid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) getMetrics(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()

	from, to, errMsg := parseTimeBounds(q)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	now := s.now().UTC()
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-time.Hour)
	}
	bucket := q.Get("bucket")
	if bucket == "" {
		bucket = "1m"
	}
	step, _, err := store.BucketStep(bucket)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if _, err := store.BuildMetricPoints(from, to, step, nil); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}

	resp, err := s.Store.GetMetrics(r.Context(), store.MetricsParams{
		ProjectID: pid,
		From:      from,
		To:        to,
		Bucket:    bucket,
		Model:     strings.TrimSpace(q.Get("model")),
	})
	if err != nil {
		s.Logger.Error("get metrics failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getEvalsSummary(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	from, to, errMsg := parseTimeBounds(r.URL.Query())
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	evals, err := s.Store.GetEvalsSummary(r.Context(), store.EvalsSummaryParams{
		ProjectID: pid,
		From:      from,
		To:        to,
	})
	if err != nil {
		s.Logger.Error("get evals summary failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, model.EvalsSummaryResponse{Evaluators: evals})
}

var (
	evaluatorName = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	tagPrefixRe   = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,64}$`)
)

// limitParam parses an optional limit, clamped to [1, max].
func limitParam(raw string, def, ceiling int) (int, bool) {
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return min(max(n, 1), ceiling), true
}

func (s *Server) getEvalFailures(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()
	from, to, errMsg := parseTimeBounds(q)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	evaluator := q.Get("evaluator")
	if evaluator != "" && !evaluatorName.MatchString(evaluator) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "evaluator must be lowercase letters, digits or _")
		return
	}
	limit, ok := limitParam(q.Get("limit"), 10, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_argument", "limit must be an integer")
		return
	}
	failures, err := s.Store.GetEvalFailures(r.Context(), store.EvalFailuresParams{
		ProjectID: pid, From: from, To: to, Evaluator: evaluator, Limit: limit,
	})
	if err != nil {
		s.Logger.Error("get eval failures failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, model.EvalFailuresResponse{Failures: failures})
}

func (s *Server) getTagBreakdown(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()
	from, to, errMsg := parseTimeBounds(q)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", errMsg)
		return
	}
	prefix := q.Get("tag_prefix")
	if !tagPrefixRe.MatchString(prefix) {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			"tag_prefix is required: 1 to 64 letters, digits or _ . : / -")
		return
	}
	limit, ok := limitParam(q.Get("limit"), 20, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_argument", "limit must be an integer")
		return
	}
	groups, err := s.Store.GetTagBreakdown(r.Context(), store.TagBreakdownParams{
		ProjectID: pid, From: from, To: to, TagPrefix: prefix, Limit: limit,
	})
	if err != nil {
		s.Logger.Error("get tag breakdown failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, model.TagBreakdownResponse{TagPrefix: prefix, Groups: groups})
}

func (s *Server) listAlertRules(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	rules, err := s.Meta.ListAlertRules(r.Context(), pid)
	if err != nil {
		s.Logger.Error("list alert rules failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, model.AlertRuleList{AlertRules: rules})
}

func (s *Server) getAlertRule(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	rule, err := s.Meta.GetAlertRule(r.Context(), pid, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	if err != nil {
		s.Logger.Error("get alert rule failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) createAlertRule(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	var in model.AlertRulePatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "invalid json body")
		return
	}
	if in.Threshold == nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "threshold is required")
		return
	}
	rule := model.AlertRule{
		Threshold:       *in.Threshold,
		WindowSeconds:   60,
		CooldownSeconds: 300,
		Enabled:         true,
	}
	if in.Name != nil {
		rule.Name = strings.TrimSpace(*in.Name)
	}
	if in.Metric != nil {
		rule.Metric = strings.TrimSpace(*in.Metric)
	}
	if in.WindowSeconds != nil {
		rule.WindowSeconds = *in.WindowSeconds
	}
	if in.CooldownSeconds != nil {
		rule.CooldownSeconds = *in.CooldownSeconds
	}
	if in.Channel != nil {
		rule.Channel = strings.TrimSpace(*in.Channel)
	}
	if in.Target != nil {
		rule.Target = strings.TrimSpace(*in.Target)
	}
	if in.Enabled != nil {
		rule.Enabled = *in.Enabled
	}
	if err := model.ValidateAlertRule(rule); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}

	created, err := s.Meta.CreateAlertRule(r.Context(), pid, rule)
	if err != nil {
		s.Logger.Error("create alert rule failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) patchAlertRule(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	var patch model.AlertRulePatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "invalid json body")
		return
	}

	cur, err := s.Meta.GetAlertRule(r.Context(), pid, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	if err != nil {
		s.Logger.Error("get alert rule failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}

	if patch.Name != nil {
		cur.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Metric != nil {
		cur.Metric = strings.TrimSpace(*patch.Metric)
	}
	if patch.Threshold != nil {
		cur.Threshold = *patch.Threshold
	}
	if patch.WindowSeconds != nil {
		cur.WindowSeconds = *patch.WindowSeconds
	}
	if patch.CooldownSeconds != nil {
		cur.CooldownSeconds = *patch.CooldownSeconds
	}
	if patch.Channel != nil {
		cur.Channel = strings.TrimSpace(*patch.Channel)
	}
	if patch.Target != nil {
		cur.Target = strings.TrimSpace(*patch.Target)
	}
	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	if err := model.ValidateAlertRule(cur); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}

	updated, err := s.Meta.UpdateAlertRule(r.Context(), pid, id, cur)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	if err != nil {
		s.Logger.Error("update alert rule failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteAlertRule(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	err = s.Meta.DeleteAlertRule(r.Context(), pid, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	if err != nil {
		s.Logger.Error("delete alert rule failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAlertEvents(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	q := r.URL.Query()

	limit, err := ParseLimit(q.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	p := store.AlertEventParams{ProjectID: pid, Limit: limit + 1}
	if v := q.Get("ruleId"); v != "" {
		rid, err := strconv.ParseInt(v, 10, 64)
		if err != nil || rid <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "ruleId must be a positive integer")
			return
		}
		p.RuleID = &rid
	}
	if v := q.Get("cursor"); v != "" {
		c, err := DecodeCursor(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "invalid cursor")
			return
		}
		afterID, err := strconv.ParseInt(c.TraceID, 10, 64)
		if err != nil || afterID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "invalid cursor")
			return
		}
		p.AfterFiredAt, p.AfterID = c.StartTime, afterID
	}

	events, err := s.Meta.ListAlertEvents(r.Context(), p)
	if err != nil {
		s.Logger.Error("list alert events failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	resp := model.AlertEventList{AlertEvents: events}
	if len(events) > limit {
		resp.AlertEvents = events[:limit]
		last := resp.AlertEvents[limit-1]
		next := EncodeCursor(Cursor{StartTime: time.Time(last.FiredAt), TraceID: last.ID})
		resp.NextCursor = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getIntegrity(w http.ResponseWriter, r *http.Request) {
	pid := projectFrom(r.Context())
	resp, err := s.Store.GetIntegrity(r.Context(), pid)
	if err != nil {
		s.Logger.Error("get integrity failed", "project_id", pid, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "query failed")
		return
	}
	if resp.Instances == nil {
		resp.Instances = []model.IntegrityInstance{}
	}
	if s.Prom != nil {
		dlq, lag := s.Prom.IntegrityMetrics(r.Context())
		resp.Summary.DLQMessages = dlq
		resp.ConsumerLag = lag
	}
	writeJSON(w, http.StatusOK, resp)
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var b errorBody
	b.Error.Code, b.Error.Message = code, msg
	writeJSON(w, status, b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// instrument logs each request and records its latency for /metrics.
func (s *Server) instrument(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		ri := &reqInfo{}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), ctxKey{}, ri)))
		elapsed := time.Since(start)
		requestDuration.WithLabelValues(route, strconv.Itoa(rec.status)).Observe(elapsed.Seconds())
		attrs := []any{"method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", elapsed.Milliseconds()}
		if reqID := r.Header.Get("X-Request-Id"); reqID != "" {
			attrs = append(attrs, "request_id", reqID)
		}
		if ri.projectID != "" {
			attrs = append(attrs, "project_id", ri.projectID)
		}
		if tid := r.PathValue("traceId"); tid != "" {
			attrs = append(attrs, "trace_id", tid)
		}
		s.Logger.Info("request", attrs...)
	})
}
