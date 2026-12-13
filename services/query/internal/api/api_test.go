package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/eugenelacatis/tracewell/services/query/internal/auth"
	"github.com/eugenelacatis/tracewell/services/query/internal/model"
	"github.com/eugenelacatis/tracewell/services/query/internal/store"
)

type fakeKeys struct {
	mu      sync.Mutex
	byPlain map[string]string
	byHash  map[string]string
}

func newFakeKeys() *fakeKeys {
	return &fakeKeys{
		byPlain: map[string]string{"good": "proj_a", "other": "proj_b"},
		byHash:  map[string]string{},
	}
}

func (f *fakeKeys) ProjectID(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pid, ok := f.byPlain[key]; ok {
		return pid, nil
	}
	if pid, ok := f.byHash[auth.HashKey(key)]; ok {
		return pid, nil
	}
	return "", auth.ErrUnknownKey
}

func (f *fakeKeys) EvictHash(h string) {
	f.mu.Lock()
	delete(f.byHash, h)
	f.mu.Unlock()
}

type fakeSessions struct {
	mu       sync.Mutex
	tokens   map[string]string
	attempts map[string]int
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{tokens: map[string]string{}, attempts: map[string]int{}}
}

func (s *fakeSessions) CreateSession(_ context.Context, userID string, ttl time.Duration) (string, time.Time, error) {
	tok, err := auth.NewSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	s.mu.Lock()
	s.tokens[tok] = userID
	s.mu.Unlock()
	return tok, time.Now().UTC().Add(ttl), nil
}

func (s *fakeSessions) UserID(_ context.Context, token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	uid, ok := s.tokens[token]
	if !ok {
		return "", auth.ErrUnknownSession
	}
	return uid, nil
}

func (s *fakeSessions) DeleteSession(_ context.Context, token string) error {
	s.mu.Lock()
	delete(s.tokens, token)
	s.mu.Unlock()
	return nil
}

func (s *fakeSessions) AllowLogin(_ context.Context, lowerEmail string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts[lowerEmail]++
	if s.attempts[lowerEmail] > auth.LoginLimitPerMin {
		return auth.ErrRateLimited
	}
	return nil
}

type memCache struct {
	mu      sync.Mutex
	entries map[string][]byte
	fail    bool
}

func (c *memCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	if c.fail {
		return nil, false, errors.New("redis down")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.entries[key]
	return b, ok, nil
}

func (c *memCache) Set(_ context.Context, key string, body []byte, _ time.Duration) error {
	if c.fail {
		return errors.New("redis down")
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string][]byte{}
	}
	c.entries[key] = append([]byte(nil), body...)
	c.mu.Unlock()
	return nil
}

type fakeStore struct {
	traces        []model.Trace // newest first
	sessions      []model.Session
	evals         []model.EvaluatorSummary
	failures      []model.EvalFailure
	breakdown     []model.TagBreakdown
	lastFailures  store.EvalFailuresParams
	lastBreakdown store.TagBreakdownParams
	integrity     model.IntegrityResponse
	integrityHits int
	lastList      store.ListParams
	lastMetrics   store.MetricsParams
	metricsHits   int
}

func (f *fakeStore) ListTraces(_ context.Context, p store.ListParams) ([]model.Trace, error) {
	f.lastList = p
	out := []model.Trace{}
	for _, t := range f.traces {
		if p.AfterTraceID != "" {
			st := time.Time(t.StartTime)
			if !(st.Before(p.AfterStartTime) || (st.Equal(p.AfterStartTime) && t.TraceID < p.AfterTraceID)) {
				continue
			}
		}
		if len(out) == p.Limit {
			break
		}
		out = append(out, t)
	}
	return out, nil
}

func (f *fakeStore) GetTrace(_ context.Context, projectID, traceID string) (model.TraceDetail, error) {
	for _, t := range f.traces {
		if projectID == "proj_a" && t.TraceID == traceID {
			return model.TraceDetail{Trace: t, Spans: []model.Span{}, Evals: []model.Eval{}}, nil
		}
	}
	return model.TraceDetail{}, store.ErrNotFound
}

func (f *fakeStore) ListSessions(_ context.Context, p store.SessionListParams) ([]model.Session, error) {
	out := []model.Session{}
	for _, s := range f.sessions {
		if p.AfterSessionID != "" {
			ls := time.Time(s.LastSeen)
			if !(ls.Before(p.AfterLastSeen) || (ls.Equal(p.AfterLastSeen) && s.SessionID < p.AfterSessionID)) {
				continue
			}
		}
		if len(out) == p.Limit {
			break
		}
		out = append(out, s)
	}
	return out, nil
}

func (f *fakeStore) GetSession(_ context.Context, projectID, sessionID string) (model.SessionDetail, error) {
	if projectID != "proj_a" {
		return model.SessionDetail{}, store.ErrNotFound
	}
	for _, s := range f.sessions {
		if s.SessionID == sessionID {
			return model.SessionDetail{Session: s, Traces: f.traces}, nil
		}
	}
	return model.SessionDetail{}, store.ErrNotFound
}

func (f *fakeStore) GetMetrics(_ context.Context, p store.MetricsParams) (model.MetricsResponse, error) {
	f.metricsHits++
	f.lastMetrics = p
	step, _, err := store.BucketStep(p.Bucket)
	if err != nil {
		return model.MetricsResponse{}, err
	}
	pts, err := store.BuildMetricPoints(p.From, p.To, step, map[int64]model.MetricPoint{
		p.From.UTC().Truncate(step).Unix(): {TraceCount: 3, CostUsd: 0.05},
	})
	if err != nil {
		return model.MetricsResponse{}, err
	}
	return model.MetricsResponse{Bucket: p.Bucket, Points: pts, Models: []string{"claude-opus-5-5"}}, nil
}

func (f *fakeStore) GetEvalsSummary(_ context.Context, _ store.EvalsSummaryParams) ([]model.EvaluatorSummary, error) {
	if f.evals == nil {
		return []model.EvaluatorSummary{}, nil
	}
	return f.evals, nil
}

func (f *fakeStore) GetEvalFailures(_ context.Context, p store.EvalFailuresParams) ([]model.EvalFailure, error) {
	f.lastFailures = p
	if f.failures == nil {
		return []model.EvalFailure{}, nil
	}
	return f.failures, nil
}

func (f *fakeStore) GetTagBreakdown(_ context.Context, p store.TagBreakdownParams) ([]model.TagBreakdown, error) {
	f.lastBreakdown = p
	if f.breakdown == nil {
		return []model.TagBreakdown{}, nil
	}
	return f.breakdown, nil
}

func (f *fakeStore) GetIntegrity(_ context.Context, _ string) (model.IntegrityResponse, error) {
	f.integrityHits++
	return f.integrity, nil
}

type fakeMeta struct {
	keys    *fakeKeys
	users   map[string]store.UserAuthRow // email -> row
	roles   map[string]map[string]string // userID -> orgID -> role
	projOrg map[string]string            // projectID -> orgID
	apiKeys map[int64]struct {
		projectID string
		keyHash   string
		item      model.APIKey
	}
	rules map[int64]struct {
		projectID string
		deleted   bool
		rule      model.AlertRule
	}
	events []model.AlertEvent
	nextID int64
}

func newFakeMeta(t *testing.T, fk *fakeKeys) *fakeMeta {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("tracewell"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeMeta{
		keys: fk,
		users: map[string]store.UserAuthRow{
			"dev@tracewell.local": {
				User:         model.User{ID: "usr_dev", Email: "dev@tracewell.local", Name: "Dev User"},
				PasswordHash: string(hash),
			},
			"member@tracewell.local": {
				User:         model.User{ID: "usr_mem", Email: "member@tracewell.local", Name: "Member"},
				PasswordHash: string(hash),
			},
		},
		roles: map[string]map[string]string{
			"usr_dev": {"org_dev": "owner"},
			"usr_mem": {"org_dev": "member"},
		},
		projOrg: map[string]string{
			"proj_a": "org_dev",
			"proj_b": "org_other",
		},
		apiKeys: map[int64]struct {
			projectID string
			keyHash   string
			item      model.APIKey
		}{},
		rules: map[int64]struct {
			projectID string
			deleted   bool
			rule      model.AlertRule
		}{},
		nextID: 1,
	}
}

func (m *fakeMeta) UserByEmail(_ context.Context, lowerEmail string) (store.UserAuthRow, error) {
	u, ok := m.users[lowerEmail]
	if !ok {
		return store.UserAuthRow{}, store.ErrNotFound
	}
	return u, nil
}

func (m *fakeMeta) Me(_ context.Context, userID string) (model.MeResponse, error) {
	for _, u := range m.users {
		if u.User.ID == userID {
			orgs := []model.OrgSummary{}
			for oid, role := range m.roles[userID] {
				projs := []model.ProjectSummary{}
				for pid, poid := range m.projOrg {
					if poid == oid {
						projs = append(projs, model.ProjectSummary{ID: pid, Name: pid})
					}
				}
				orgs = append(orgs, model.OrgSummary{ID: oid, Name: oid, Role: role, Projects: projs})
			}
			return model.MeResponse{User: u.User, Orgs: orgs}, nil
		}
	}
	return model.MeResponse{}, store.ErrNotFound
}

func (m *fakeMeta) CanAccessProject(_ context.Context, userID, projectID string) (bool, error) {
	oid, ok := m.projOrg[projectID]
	if !ok {
		return false, nil
	}
	_, member := m.roles[userID][oid]
	return member, nil
}

func (m *fakeMeta) CreateProject(_ context.Context, userID, projectID, orgID, name string) (model.Project, error) {
	role, ok := m.roles[userID][orgID]
	if !ok {
		return model.Project{}, store.ErrNotFound
	}
	if role != "owner" {
		return model.Project{}, store.ErrForbidden
	}
	m.projOrg[projectID] = orgID
	return model.Project{ID: projectID, OrgID: orgID, Name: name}, nil
}

func (m *fakeMeta) CreateAPIKey(_ context.Context, projectID, name, keyPrefix, keyHash string) (string, error) {
	id := m.nextID
	m.nextID++
	idStr := strconv.FormatInt(id, 10)
	m.apiKeys[id] = struct {
		projectID string
		keyHash   string
		item      model.APIKey
	}{
		projectID: projectID,
		keyHash:   keyHash,
		item:      model.APIKey{ID: idStr, Name: name, KeyPrefix: keyPrefix, CreatedAt: model.Time(time.Now().UTC())},
	}
	m.keys.mu.Lock()
	m.keys.byHash[keyHash] = projectID
	m.keys.mu.Unlock()
	return idStr, nil
}

func (m *fakeMeta) ListAPIKeys(_ context.Context, projectID string) ([]model.APIKey, error) {
	out := []model.APIKey{}
	for _, k := range m.apiKeys {
		if k.projectID == projectID {
			out = append(out, k.item)
		}
	}
	return out, nil
}

func (m *fakeMeta) RevokeAPIKey(_ context.Context, projectID string, keyID int64) (string, error) {
	k, ok := m.apiKeys[keyID]
	if !ok || k.projectID != projectID {
		return "", store.ErrNotFound
	}
	now := model.Time(time.Now().UTC())
	k.item.RevokedAt = &now
	m.apiKeys[keyID] = k
	m.keys.EvictHash(k.keyHash)
	return k.keyHash, nil
}

func (m *fakeMeta) ListAlertRules(_ context.Context, projectID string) ([]model.AlertRule, error) {
	out := []model.AlertRule{}
	for _, r := range m.rules {
		if r.projectID == projectID && !r.deleted {
			out = append(out, r.rule)
		}
	}
	return out, nil
}

func (m *fakeMeta) GetAlertRule(_ context.Context, projectID string, id int64) (model.AlertRule, error) {
	r, ok := m.rules[id]
	if !ok || r.projectID != projectID || r.deleted {
		return model.AlertRule{}, store.ErrNotFound
	}
	return r.rule, nil
}

func (m *fakeMeta) CreateAlertRule(_ context.Context, projectID string, in model.AlertRule) (model.AlertRule, error) {
	id := m.nextID
	m.nextID++
	now := model.Time(time.Now().UTC())
	in.ID = strconv.FormatInt(id, 10)
	in.CreatedAt = now
	in.UpdatedAt = now
	m.rules[id] = struct {
		projectID string
		deleted   bool
		rule      model.AlertRule
	}{projectID: projectID, rule: in}
	return in, nil
}

func (m *fakeMeta) UpdateAlertRule(_ context.Context, projectID string, id int64, in model.AlertRule) (model.AlertRule, error) {
	r, ok := m.rules[id]
	if !ok || r.projectID != projectID || r.deleted {
		return model.AlertRule{}, store.ErrNotFound
	}
	in.ID = r.rule.ID
	in.CreatedAt = r.rule.CreatedAt
	in.UpdatedAt = model.Time(time.Now().UTC())
	r.rule = in
	m.rules[id] = r
	return in, nil
}

func (m *fakeMeta) DeleteAlertRule(_ context.Context, projectID string, id int64) error {
	r, ok := m.rules[id]
	if !ok || r.projectID != projectID || r.deleted {
		return store.ErrNotFound
	}
	r.deleted = true
	r.rule.Enabled = false
	m.rules[id] = r
	return nil
}

func (m *fakeMeta) ListAlertEvents(_ context.Context, q store.AlertEventParams) ([]model.AlertEvent, error) {
	out := []model.AlertEvent{}
	for _, ev := range m.events {
		if q.RuleID != nil && ev.RuleID != strconv.FormatInt(*q.RuleID, 10) {
			continue
		}
		if q.AfterID > 0 {
			evID, _ := strconv.ParseInt(ev.ID, 10, 64)
			ft := time.Time(ev.FiredAt)
			if !(ft.Before(q.AfterFiredAt) || (ft.Equal(q.AfterFiredAt) && evID < q.AfterID)) {
				continue
			}
		}
		if len(out) == q.Limit {
			break
		}
		out = append(out, ev)
	}
	return out, nil
}

type testRig struct {
	srv      *Server
	handler  http.Handler
	store    *fakeStore
	meta     *fakeMeta
	keys     *fakeKeys
	sessions *fakeSessions
	cache    *memCache
}

func newRig(t *testing.T, fs *fakeStore) *testRig {
	t.Helper()
	fk := newFakeKeys()
	fm := newFakeMeta(t, fk)
	sess := newFakeSessions()
	mc := &memCache{}
	s := &Server{
		Store:    fs,
		Meta:     fm,
		Keys:     fk,
		Sessions: sess,
		Cache:    mc,
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:      func() time.Time { return time.Date(2026, 10, 26, 18, 0, 0, 0, time.UTC) },
	}
	return &testRig{srv: s, handler: s.Handler(), store: fs, meta: fm, keys: fk, sessions: sess, cache: mc}
}

func newTestServer(fs *fakeStore) http.Handler {
	s := &Server{
		Store:  fs,
		Keys:   newFakeKeys(),
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	return s.Handler()
}

func doReq(t *testing.T, h http.Handler, method, path, token, project string, reqBody any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if project != "" {
		req.Header.Set("X-Tracewell-Project", project)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
	}
	return rec, body
}

func do(t *testing.T, h http.Handler, key, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	return doReq(t, h, http.MethodGet, path, key, "", nil)
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func errMessage(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

func traceAt(id string, sec int) model.Trace {
	return model.Trace{TraceID: id, Tags: []string{}, StartTime: model.Time(time.Unix(int64(sec), 0).UTC())}
}

func TestUnauthorized(t *testing.T) {
	h := newTestServer(&fakeStore{})
	for _, key := range []string{"", "wrong"} {
		rec, body := do(t, h, key, "/v1/traces")
		if rec.Code != http.StatusUnauthorized || errCode(body) != "unauthorized" {
			t.Errorf("key %q: got %d %v", key, rec.Code, body)
		}
	}
}

func TestNotFoundAndProjectScoping(t *testing.T) {
	h := newTestServer(&fakeStore{traces: []model.Trace{traceAt("t1", 1)}})
	if rec, _ := do(t, h, "good", "/v1/traces/t1"); rec.Code != http.StatusOK {
		t.Fatalf("own trace: got %d", rec.Code)
	}
	for _, c := range []struct{ key, id string }{{"good", "missing"}, {"other", "t1"}} {
		rec, body := do(t, h, c.key, "/v1/traces/"+c.id)
		if rec.Code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Errorf("%+v: got %d %v", c, rec.Code, body)
		}
	}
}

func TestPaging(t *testing.T) {
	fs := &fakeStore{traces: []model.Trace{traceAt("c", 3), traceAt("b", 2), traceAt("a", 1)}}
	h := newTestServer(fs)

	rec, body := do(t, h, "good", "/v1/traces?limit=2")
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	if fs.lastList.ProjectID != "proj_a" {
		t.Fatalf("project_id should come from the key, got %q", fs.lastList.ProjectID)
	}
	if n := len(body["traces"].([]any)); n != 2 {
		t.Fatalf("want 2 traces, got %d", n)
	}
	next, ok := body["nextCursor"].(string)
	if !ok {
		t.Fatalf("want a nextCursor, got %v", body["nextCursor"])
	}

	_, body = do(t, h, "good", "/v1/traces?limit=2&cursor="+next)
	traces := body["traces"].([]any)
	if len(traces) != 1 || traces[0].(map[string]any)["traceId"] != "a" {
		t.Fatalf("second page wrong: %v", traces)
	}
	if body["nextCursor"] != nil {
		t.Fatalf("last page should have nextCursor null, got %v", body["nextCursor"])
	}
}

func TestBadParams(t *testing.T) {
	h := newTestServer(&fakeStore{})
	for _, q := range []string{"limit=abc", "cursor=%25%25", "from=yesterday"} {
		rec, body := do(t, h, "good", "/v1/traces?"+q)
		if rec.Code != http.StatusBadRequest || errCode(body) != "invalid_argument" {
			t.Errorf("%s: got %d %v", q, rec.Code, body)
		}
	}
}

func TestEmptyListIsArray(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/traces", nil)
	req.Header.Set("Authorization", "Bearer good")
	newTestServer(&fakeStore{}).ServeHTTP(rec, req)
	if got := rec.Body.String(); got != "{\"traces\":[],\"nextCursor\":null}\n" {
		t.Fatalf("got %s", got)
	}
}

func TestLoginLogoutRateLimitAndTenancy(t *testing.T) {
	rig := newRig(t, &fakeStore{traces: []model.Trace{traceAt("t1", 10)}})

	// Unknown email and bad password must return identical 401 responses.
	rec1, b1 := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "nobody@tracewell.local", "password": "wrong",
	})
	rec2, b2 := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "dev@tracewell.local", "password": "wrong",
	})
	if rec1.Code != http.StatusUnauthorized || rec2.Code != http.StatusUnauthorized || errMessage(b1) != errMessage(b2) {
		t.Fatalf("login errors differ: %d %v vs %d %v", rec1.Code, b1, rec2.Code, b2)
	}

	// Valid login (case-insensitive email).
	rec, loginBody := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "DEV@tracewell.local", "password": "tracewell",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %v", rec.Code, loginBody)
	}
	tok, _ := loginBody["token"].(string)
	if len(tok) < 10 {
		t.Fatalf("missing token: %v", loginBody)
	}

	// GET /v1/me returns orgs and projects.
	rec, meBody := doReq(t, rig.handler, http.MethodGet, "/v1/me", tok, "", nil)
	if rec.Code != http.StatusOK || len(meBody["orgs"].([]any)) != 1 {
		t.Fatalf("me failed: %d %v", rec.Code, meBody)
	}

	// Session missing X-Tracewell-Project gets 400.
	rec, b := doReq(t, rig.handler, http.MethodGet, "/v1/traces", tok, "", nil)
	if rec.Code != http.StatusBadRequest || errCode(b) != "invalid_argument" {
		t.Fatalf("missing project header: got %d %v", rec.Code, b)
	}

	// Session probing a project outside its org gets 404.
	rec, b = doReq(t, rig.handler, http.MethodGet, "/v1/traces", tok, "proj_b", nil)
	if rec.Code != http.StatusNotFound || errCode(b) != "not_found" {
		t.Fatalf("unauthorized project: got %d %v", rec.Code, b)
	}

	// Session with allowed project succeeds.
	rec, _ = doReq(t, rig.handler, http.MethodGet, "/v1/traces/t1", tok, "proj_a", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed project failed: %d", rec.Code)
	}

	// API key ignores X-Tracewell-Project header completely.
	rec, _ = doReq(t, rig.handler, http.MethodGet, "/v1/traces", "good", "proj_b", nil)
	if rec.Code != http.StatusOK || rig.store.lastList.ProjectID != "proj_a" {
		t.Fatalf("api key did not ignore X-Tracewell-Project: status=%d pid=%s", rec.Code, rig.store.lastList.ProjectID)
	}

	// Logout deletes the session -> subsequent calls get 401.
	rec, _ = doReq(t, rig.handler, http.MethodPost, "/v1/auth/logout", tok, "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout: got %d", rec.Code)
	}
	rec, _ = doReq(t, rig.handler, http.MethodGet, "/v1/me", tok, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout: got %d", rec.Code)
	}

	// Login rate limit: 11th attempt in one minute for the same email returns 429.
	for i := range auth.LoginLimitPerMin {
		r, _ := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
			"email": "flood@tracewell.local", "password": "bad",
		})
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d", i+1, r.Code)
		}
	}
	r429, b429 := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "flood@tracewell.local", "password": "bad",
	})
	if r429.Code != http.StatusTooManyRequests || errCode(b429) != "rate_limited" {
		t.Fatalf("11th attempt: got %d %v", r429.Code, b429)
	}
}

func TestProjectsAndAPIKeyLifecycle(t *testing.T) {
	rig := newRig(t, &fakeStore{})
	_, ownerLogin := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "dev@tracewell.local", "password": "tracewell",
	})
	ownerTok := ownerLogin["token"].(string)

	_, memLogin := doReq(t, rig.handler, http.MethodPost, "/v1/auth/login", "", "", map[string]string{
		"email": "member@tracewell.local", "password": "tracewell",
	})
	memTok := memLogin["token"].(string)

	// Member (non-owner) cannot create a project -> 403.
	rec, _ := doReq(t, rig.handler, http.MethodPost, "/v1/projects", memTok, "", map[string]string{
		"orgId": "org_dev", "name": "New Proj",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member create project: got %d", rec.Code)
	}

	// Owner creates project -> 201.
	rec, projBody := doReq(t, rig.handler, http.MethodPost, "/v1/projects", ownerTok, "", map[string]string{
		"orgId": "org_dev", "name": "Prod",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("owner create project: got %d %v", rec.Code, projBody)
	}
	newPID := projBody["id"].(string)

	// Create API key, use it, list it (no plaintext key), revoke it, confirm 401.
	rec, keyBody := doReq(t, rig.handler, http.MethodPost, "/v1/projects/"+newPID+"/api-keys", ownerTok, "", map[string]string{
		"name": "ci",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create api key: got %d %v", rec.Code, keyBody)
	}
	plainKey := keyBody["key"].(string)
	keyID := keyBody["id"].(string)

	rec, _ = doReq(t, rig.handler, http.MethodGet, "/v1/traces", plainKey, "", nil)
	if rec.Code != http.StatusOK || rig.store.lastList.ProjectID != newPID {
		t.Fatalf("new api key auth failed: %d pid=%s", rec.Code, rig.store.lastList.ProjectID)
	}

	rec, listBody := doReq(t, rig.handler, http.MethodGet, "/v1/projects/"+newPID+"/api-keys", ownerTok, "", nil)
	items := listBody["apiKeys"].([]any)
	if rec.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("list api keys: %d %v", rec.Code, listBody)
	}
	if _, leaked := items[0].(map[string]any)["key"]; leaked {
		t.Fatal("GET /api-keys must never return plaintext key")
	}

	rec, _ = doReq(t, rig.handler, http.MethodDelete, "/v1/projects/"+newPID+"/api-keys/"+keyID, ownerTok, "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke api key: got %d", rec.Code)
	}

	rec, _ = doReq(t, rig.handler, http.MethodGet, "/v1/traces", plainKey, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key should return 401, got %d", rec.Code)
	}
}

func TestSessionsMetricsEvalsAndAlertCRUD(t *testing.T) {
	t1 := time.Date(2026, 10, 26, 17, 5, 0, 0, time.UTC)
	t2 := time.Date(2026, 10, 26, 17, 10, 0, 0, time.UTC)
	rig := newRig(t, &fakeStore{
		traces: []model.Trace{traceAt("tr1", 100)},
		sessions: []model.Session{
			{SessionID: "s2", UserID: "u2", TraceCount: 2, FirstSeen: model.Time(t1), LastSeen: model.Time(t2)},
			{SessionID: "s1", UserID: "u1", TraceCount: 1, FirstSeen: model.Time(t1), LastSeen: model.Time(t1)},
		},
		evals: []model.EvaluatorSummary{{Evaluator: "pii", Count: 5, AvgScore: 0.8, FailCount: 1}},
	})
	rig.meta.events = []model.AlertEvent{
		{ID: "2", RuleID: "1", RuleName: "cost", Metric: "cost_usd", Value: 2.0, Threshold: 1.0, FiredAt: model.Time(t2)},
		{ID: "1", RuleID: "1", RuleName: "cost", Metric: "cost_usd", Value: 1.5, Threshold: 1.0, FiredAt: model.Time(t1)},
	}

	// Sessions paging + detail.
	rec, sBody := do(t, rig.handler, "good", "/v1/sessions?limit=1")
	if rec.Code != http.StatusOK || len(sBody["sessions"].([]any)) != 1 || sBody["nextCursor"] == nil {
		t.Fatalf("sessions page 1: %d %v", rec.Code, sBody)
	}
	rec, sdBody := do(t, rig.handler, "good", "/v1/sessions/s2")
	if rec.Code != http.StatusOK || sdBody["session"].(map[string]any)["sessionId"] != "s2" {
		t.Fatalf("session detail: %d %v", rec.Code, sdBody)
	}
	if rec404, _ := do(t, rig.handler, "good", "/v1/sessions/unknown"); rec404.Code != http.StatusNotFound {
		t.Fatalf("unknown session: got %d", rec404.Code)
	}

	// Metrics default 1h window (60 buckets) + >500 buckets rejected + model filter passed.
	rec, mBody := do(t, rig.handler, "good", "/v1/metrics?model=claude-opus-5-5")
	if rec.Code != http.StatusOK || len(mBody["points"].([]any)) != 60 || rig.store.lastMetrics.Model != "claude-opus-5-5" {
		t.Fatalf("metrics: %d len=%d model=%s", rec.Code, len(mBody["points"].([]any)), rig.store.lastMetrics.Model)
	}
	rec, _ = do(t, rig.handler, "good", "/v1/metrics?from=2026-10-26T00:00:00Z&to=2026-10-26T10:00:00Z&bucket=1m")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("600 buckets should return 400, got %d", rec.Code)
	}

	// Evals summary.
	rec, evBody := do(t, rig.handler, "good", "/v1/evals/summary")
	if rec.Code != http.StatusOK || len(evBody["evaluators"].([]any)) != 1 {
		t.Fatalf("evals summary: %d %v", rec.Code, evBody)
	}

	// Alert rule CRUD + validation + soft delete.
	rec, rBody := doReq(t, rig.handler, http.MethodPost, "/v1/alert-rules", "good", "", map[string]any{
		"name": "cost spike", "metric": "cost_usd", "threshold": 0.0,
		"windowSeconds": 60, "cooldownSeconds": 60,
		"channel": "slack", "target": "https://hooks.slack.com/services/T/B/X", "enabled": true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create rule: %d %v", rec.Code, rBody)
	}
	ruleID := rBody["id"].(string)

	rec, patched := doReq(t, rig.handler, http.MethodPatch, "/v1/alert-rules/"+ruleID, "good", "", map[string]any{
		"enabled": false,
	})
	if rec.Code != http.StatusOK || patched["enabled"] != false {
		t.Fatalf("patch rule: %d %v", rec.Code, patched)
	}

	rec, _ = doReq(t, rig.handler, http.MethodDelete, "/v1/alert-rules/"+ruleID, "good", "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete rule: %d", rec.Code)
	}
	rec, listRules := do(t, rig.handler, "good", "/v1/alert-rules")
	if rec.Code != http.StatusOK || len(listRules["alertRules"].([]any)) != 0 {
		t.Fatalf("deleted rule still listed: %v", listRules)
	}

	// Alert events cursor paging.
	rec, aeBody := do(t, rig.handler, "good", "/v1/alert-events?limit=1")
	if rec.Code != http.StatusOK || len(aeBody["alertEvents"].([]any)) != 1 || aeBody["nextCursor"] == nil {
		t.Fatalf("alert events page 1: %d %v", rec.Code, aeBody)
	}
}

func TestRedisCacheHitIsolationAndFailOpen(t *testing.T) {
	rig := newRig(t, &fakeStore{})

	rec1, _ := do(t, rig.handler, "good", "/v1/metrics?bucket=5m")
	if rec1.Header().Get("X-Cache") != "MISS" || rig.store.metricsHits != 1 {
		t.Fatalf("first call: X-Cache=%q hits=%d", rec1.Header().Get("X-Cache"), rig.store.metricsHits)
	}

	rec2, _ := do(t, rig.handler, "good", "/v1/metrics?bucket=5m")
	if rec2.Header().Get("X-Cache") != "HIT" || rig.store.metricsHits != 1 {
		t.Fatalf("second call should HIT cache: X-Cache=%q hits=%d", rec2.Header().Get("X-Cache"), rig.store.metricsHits)
	}

	// Different project must never receive proj_a's cached response.
	recOther, _ := do(t, rig.handler, "other", "/v1/metrics?bucket=5m")
	if recOther.Header().Get("X-Cache") != "MISS" || rig.store.metricsHits != 2 || rig.store.lastMetrics.ProjectID != "proj_b" {
		t.Fatalf("cross-project cache leak: X-Cache=%q hits=%d pid=%s",
			recOther.Header().Get("X-Cache"), rig.store.metricsHits, rig.store.lastMetrics.ProjectID)
	}

	// Redis failure fails open to ClickHouse with 200 OK.
	rig.cache.fail = true
	recDown, _ := do(t, rig.handler, "good", "/v1/metrics?bucket=5m")
	if recDown.Code != http.StatusOK || recDown.Header().Get("X-Cache") != "MISS" || rig.store.metricsHits != 3 {
		t.Fatalf("redis fail-open broken: status=%d X-Cache=%q hits=%d",
			recDown.Code, recDown.Header().Get("X-Cache"), rig.store.metricsHits)
	}
}

type fakeProm struct {
	dlq *int64
	lag *model.ConsumerLag
}

func (p fakeProm) IntegrityMetrics(_ context.Context) (*int64, *model.ConsumerLag) {
	return p.dlq, p.lag
}

func TestIntegrityEndpointUncachedAndPromFailOpen(t *testing.T) {
	st := &fakeStore{
		integrity: model.IntegrityResponse{
			Summary: model.IntegritySummary{
				SDKInstances:    1,
				ExpectedBatches: 5,
				StoredBatches:   4,
				OpenGaps:        1,
				StoredTraces:    40,
			},
			Instances: []model.IntegrityInstance{{
				SDKInstanceID: "sdk_1",
				MaxSeq:        5,
				StoredBatches: 4,
				MissingSeqs:   []uint64{3},
				StoredTraces:  40,
				LastSeen:      model.Time(time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)),
			}},
		},
	}

	// Prometheus down (nil results) -> dlqMessages and consumerLag are JSON null.
	rig := newRig(t, st)
	rig.srv.Prom = fakeProm{}

	rec1, body1 := do(t, rig.handler, "good", "/v1/integrity")
	if rec1.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec1.Code)
	}
	if rec1.Header().Get("X-Cache") != "" {
		t.Fatalf("/v1/integrity must not be cached, got X-Cache=%q", rec1.Header().Get("X-Cache"))
	}
	summary := body1["summary"].(map[string]any)
	if summary["openGaps"].(float64) != 1 || summary["dlqMessages"] != nil || body1["consumerLag"] != nil {
		t.Fatalf("expected openGaps=1 and null prom fields, got %v", body1)
	}

	// Second call must hit store again (never cached) and reflect updated Prometheus values.
	dlqVal, wLag, eLag, aLag := int64(2), int64(0), int64(5), int64(0)
	rig.srv.Prom = fakeProm{
		dlq: &dlqVal,
		lag: &model.ConsumerLag{Writer: &wLag, Evals: &eLag, Alerter: &aLag},
	}
	rec2, body2 := do(t, rig.handler, "good", "/v1/integrity")
	if rec2.Code != http.StatusOK || st.integrityHits != 2 {
		t.Fatalf("second call: status=%d hits=%d", rec2.Code, st.integrityHits)
	}
	if body2["summary"].(map[string]any)["dlqMessages"].(float64) != 2 {
		t.Fatalf("dlqMessages = %v, want 2", body2["summary"])
	}
	if body2["consumerLag"].(map[string]any)["evals"].(float64) != 5 {
		t.Fatalf("consumerLag = %v, want evals=5", body2["consumerLag"])
	}
}

func TestEvalFailuresAndTagBreakdown(t *testing.T) {
	rig := newRig(t, &fakeStore{
		failures:  []model.EvalFailure{{TraceID: "t1", SpanID: "s1", Evaluator: "pii", Label: "phone,credit_card"}},
		breakdown: []model.TagBreakdown{{Tag: "customer:lumen-labs", Value: "lumen-labs", TraceCount: 3}},
	})

	rec, body := do(t, rig.handler, "good", "/v1/evals/failures?evaluator=pii&limit=500")
	if rec.Code != http.StatusOK || len(body["failures"].([]any)) != 1 {
		t.Fatalf("failures: %d %v", rec.Code, body)
	}
	if p := rig.store.lastFailures; p.Evaluator != "pii" || p.Limit != 100 || p.ProjectID == "" {
		t.Fatalf("failures params: %+v (limit should clamp to 100)", p)
	}
	if rec, _ := do(t, rig.handler, "good", "/v1/evals/failures"); rec.Code != http.StatusOK || rig.store.lastFailures.Limit != 10 {
		t.Fatalf("failures default limit: %d %+v", rec.Code, rig.store.lastFailures)
	}
	for _, bad := range []string{"evaluator=PII", "evaluator=a%27b", "limit=ten", "from=yesterday"} {
		if rec, _ := do(t, rig.handler, "good", "/v1/evals/failures?"+bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("failures %s: want 400, got %d", bad, rec.Code)
		}
	}

	rec, body = do(t, rig.handler, "good", "/v1/metrics/breakdown?tag_prefix=customer:")
	if rec.Code != http.StatusOK || body["tagPrefix"] != "customer:" || len(body["groups"].([]any)) != 1 {
		t.Fatalf("breakdown: %d %v", rec.Code, body)
	}
	if p := rig.store.lastBreakdown; p.TagPrefix != "customer:" || p.Limit != 20 {
		t.Fatalf("breakdown params: %+v", p)
	}
	for _, bad := range []string{"", "tag_prefix=", "tag_prefix=a'b", "tag_prefix=customer:&limit=x"} {
		if rec, _ := do(t, rig.handler, "good", "/v1/metrics/breakdown?"+bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("breakdown %q: want 400, got %d", bad, rec.Code)
		}
	}

	if rec, _ := do(t, rig.handler, "", "/v1/evals/failures"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("failures without auth: want 401, got %d", rec.Code)
	}
}
