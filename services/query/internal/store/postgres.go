package store

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/eugenelacatis/tracewell/services/query/internal/model"
)

// UserAuthRow holds a user row including its bcrypt hash for login verification.
type UserAuthRow struct {
	User         model.User
	PasswordHash string
}

// AlertEventParams filters GET /v1/alert-events. Keyset cursor is (FiredAt, ID) descending.
type AlertEventParams struct {
	ProjectID    string
	RuleID       *int64
	AfterFiredAt time.Time
	AfterID      int64
	Limit        int
}

// Postgres reads and writes users, org memberships, projects, API keys, alert rules and alert events.
type Postgres struct {
	Pool *pgxpool.Pool
}

func (p Postgres) UserByEmail(ctx context.Context, lowerEmail string) (UserAuthRow, error) {
	var r UserAuthRow
	err := p.Pool.QueryRow(ctx,
		`SELECT id, email, name, password_hash FROM users WHERE email = $1`, lowerEmail,
	).Scan(&r.User.ID, &r.User.Email, &r.User.Name, &r.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserAuthRow{}, ErrNotFound
	}
	return r, err
}

func (p Postgres) Me(ctx context.Context, userID string) (model.MeResponse, error) {
	var me model.MeResponse
	err := p.Pool.QueryRow(ctx,
		`SELECT id, email, name FROM users WHERE id = $1`, userID,
	).Scan(&me.User.ID, &me.User.Email, &me.User.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return me, ErrNotFound
	}
	if err != nil {
		return me, err
	}

	orgRows, err := p.Pool.Query(ctx,
		`SELECT o.id, o.name, m.role
		 FROM memberships m
		 JOIN orgs o ON o.id = m.org_id
		 WHERE m.user_id = $1
		 ORDER BY o.created_at ASC, o.id ASC`, userID)
	if err != nil {
		return me, err
	}
	orgs := []model.OrgSummary{}
	idxByOrg := map[string]int{}
	orgIDs := []string{}
	for orgRows.Next() {
		var o model.OrgSummary
		if err := orgRows.Scan(&o.ID, &o.Name, &o.Role); err != nil {
			orgRows.Close()
			return me, err
		}
		o.Projects = []model.ProjectSummary{}
		idxByOrg[o.ID] = len(orgs)
		orgIDs = append(orgIDs, o.ID)
		orgs = append(orgs, o)
	}
	orgRows.Close()
	if err := orgRows.Err(); err != nil {
		return me, err
	}

	if len(orgIDs) > 0 {
		pRows, err := p.Pool.Query(ctx,
			`SELECT id, org_id, name
			 FROM projects
			 WHERE org_id = ANY($1)
			 ORDER BY created_at ASC, id ASC`, orgIDs)
		if err != nil {
			return me, err
		}
		defer pRows.Close()
		for pRows.Next() {
			var pr model.ProjectSummary
			var orgID string
			if err := pRows.Scan(&pr.ID, &orgID, &pr.Name); err != nil {
				return me, err
			}
			if i, ok := idxByOrg[orgID]; ok {
				orgs[i].Projects = append(orgs[i].Projects, pr)
			}
		}
		if err := pRows.Err(); err != nil {
			return me, err
		}
	}

	me.Orgs = orgs
	return me, nil
}

// CanAccessProject checks whether userID belongs to the org that owns projectID.
func (p Postgres) CanAccessProject(ctx context.Context, userID, projectID string) (bool, error) {
	var ok bool
	err := p.Pool.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1
			FROM projects pr
			JOIN memberships m ON m.org_id = pr.org_id
			WHERE pr.id = $1 AND m.user_id = $2
		)`, projectID, userID,
	).Scan(&ok)
	return ok, err
}

// CreateProject verifies userID is an owner of orgID, then inserts the project.
func (p Postgres) CreateProject(ctx context.Context, userID, projectID, orgID, name string) (model.Project, error) {
	var role string
	err := p.Pool.QueryRow(ctx,
		`SELECT role FROM memberships WHERE user_id = $1 AND org_id = $2`, userID, orgID,
	).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Project{}, ErrNotFound
	}
	if err != nil {
		return model.Project{}, err
	}
	if role != "owner" {
		return model.Project{}, ErrForbidden
	}

	var out model.Project
	err = p.Pool.QueryRow(ctx,
		`INSERT INTO projects (id, org_id, name) VALUES ($1, $2, $3) RETURNING id, org_id, name`,
		projectID, orgID, name,
	).Scan(&out.ID, &out.OrgID, &out.Name)
	return out, err
}

func (p Postgres) CreateAPIKey(ctx context.Context, projectID, name, keyPrefix, keyHash string) (string, error) {
	var id int64
	err := p.Pool.QueryRow(ctx,
		`INSERT INTO api_keys (project_id, name, key_prefix, key_hash)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id`,
		projectID, name, keyPrefix, keyHash,
	).Scan(&id)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
}

func (p Postgres) ListAPIKeys(ctx context.Context, projectID string) ([]model.APIKey, error) {
	rows, err := p.Pool.Query(ctx,
		`SELECT id, name, key_prefix, created_at, revoked_at
		 FROM api_keys
		 WHERE project_id = $1
		 ORDER BY created_at DESC, id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.APIKey{}
	for rows.Next() {
		var id int64
		var k model.APIKey
		var created time.Time
		var revoked *time.Time
		if err := rows.Scan(&id, &k.Name, &k.KeyPrefix, &created, &revoked); err != nil {
			return nil, err
		}
		k.ID = strconv.FormatInt(id, 10)
		k.CreatedAt = model.Time(created)
		if revoked != nil {
			rt := model.Time(*revoked)
			k.RevokedAt = &rt
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey sets revoked_at on the key and returns its key_hash so callers can evict caches.
func (p Postgres) RevokeAPIKey(ctx context.Context, projectID string, keyID int64) (string, error) {
	var keyHash string
	err := p.Pool.QueryRow(ctx,
		`UPDATE api_keys
		 SET revoked_at = COALESCE(revoked_at, now())
		 WHERE id = $1 AND project_id = $2
		 RETURNING key_hash`,
		keyID, projectID,
	).Scan(&keyHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return keyHash, err
}

func scanAlertRule(row pgx.Row) (model.AlertRule, error) {
	var id int64
	var r model.AlertRule
	var created, updated time.Time
	err := row.Scan(&id, &r.Name, &r.Metric, &r.Threshold, &r.WindowSeconds, &r.CooldownSeconds,
		&r.Channel, &r.Target, &r.Enabled, &created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AlertRule{}, ErrNotFound
	}
	if err != nil {
		return model.AlertRule{}, err
	}
	r.ID = strconv.FormatInt(id, 10)
	r.CreatedAt, r.UpdatedAt = model.Time(created), model.Time(updated)
	return r, nil
}

const alertRuleCols = `id, name, metric, threshold, window_seconds, cooldown_seconds, channel, target, enabled, created_at, updated_at`

func (p Postgres) ListAlertRules(ctx context.Context, projectID string) ([]model.AlertRule, error) {
	rows, err := p.Pool.Query(ctx,
		`SELECT `+alertRuleCols+`
		 FROM alert_rules
		 WHERE project_id = $1 AND deleted_at IS NULL
		 ORDER BY created_at DESC, id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlertRule{}
	for rows.Next() {
		r, err := scanAlertRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p Postgres) GetAlertRule(ctx context.Context, projectID string, id int64) (model.AlertRule, error) {
	row := p.Pool.QueryRow(ctx,
		`SELECT `+alertRuleCols+`
		 FROM alert_rules
		 WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL`, projectID, id)
	return scanAlertRule(row)
}

func (p Postgres) CreateAlertRule(ctx context.Context, projectID string, in model.AlertRule) (model.AlertRule, error) {
	row := p.Pool.QueryRow(ctx,
		`INSERT INTO alert_rules
			(project_id, name, metric, threshold, window_seconds, cooldown_seconds, channel, target, enabled)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 RETURNING `+alertRuleCols,
		projectID, in.Name, in.Metric, in.Threshold, in.WindowSeconds, in.CooldownSeconds,
		in.Channel, in.Target, in.Enabled)
	return scanAlertRule(row)
}

func (p Postgres) UpdateAlertRule(ctx context.Context, projectID string, id int64, in model.AlertRule) (model.AlertRule, error) {
	row := p.Pool.QueryRow(ctx,
		`UPDATE alert_rules
		 SET name = $3, metric = $4, threshold = $5, window_seconds = $6, cooldown_seconds = $7,
		     channel = $8, target = $9, enabled = $10, updated_at = now()
		 WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL
		 RETURNING `+alertRuleCols,
		projectID, id, in.Name, in.Metric, in.Threshold, in.WindowSeconds, in.CooldownSeconds,
		in.Channel, in.Target, in.Enabled)
	return scanAlertRule(row)
}

func (p Postgres) DeleteAlertRule(ctx context.Context, projectID string, id int64) error {
	tag, err := p.Pool.Exec(ctx,
		`UPDATE alert_rules
		 SET deleted_at = now(), enabled = false, updated_at = now()
		 WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL`, projectID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p Postgres) ListAlertEvents(ctx context.Context, q AlertEventParams) ([]model.AlertEvent, error) {
	sql := `SELECT e.id, e.rule_id, r.name, r.metric, e.value, r.threshold, e.message, e.fired_at
		FROM alert_events e
		JOIN alert_rules r ON r.id = e.rule_id
		WHERE e.project_id = $1`
	args := []any{q.ProjectID}
	nextArg := 2
	if q.RuleID != nil {
		sql += ` AND e.rule_id = $` + strconv.Itoa(nextArg)
		args = append(args, *q.RuleID)
		nextArg++
	}
	if q.AfterID > 0 {
		pTime := strconv.Itoa(nextArg)
		pID := strconv.Itoa(nextArg + 1)
		sql += ` AND (e.fired_at < $` + pTime + ` OR (e.fired_at = $` + pTime + ` AND e.id < $` + pID + `))`
		args = append(args, q.AfterFiredAt, q.AfterID)
		nextArg += 2
	}
	sql += ` ORDER BY e.fired_at DESC, e.id DESC LIMIT $` + strconv.Itoa(nextArg)
	args = append(args, q.Limit)

	rows, err := p.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlertEvent{}
	for rows.Next() {
		var id, ruleID int64
		var ev model.AlertEvent
		var fired time.Time
		if err := rows.Scan(&id, &ruleID, &ev.RuleName, &ev.Metric, &ev.Value, &ev.Threshold, &ev.Message, &fired); err != nil {
			return nil, err
		}
		ev.ID = strconv.FormatInt(id, 10)
		ev.RuleID = strconv.FormatInt(ruleID, 10)
		ev.FiredAt = model.Time(fired)
		out = append(out, ev)
	}
	return out, rows.Err()
}
