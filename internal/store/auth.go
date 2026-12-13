package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- sessions (SPEC-013 REQ-013-2) ----

// AuthSession is a browser session held by the gateway. IDHash is the SHA-256 of the cookie;
// Sealed holds the refresh and ID tokens, encrypted with the cookie as additional data.
type AuthSession struct {
	IDHash          []byte
	Subject         string
	Username        string
	Name            string
	Roles           []string
	Scope           []string
	Tenant          string // the cv_tenant claim (SPEC-017 REQ-017-6)
	Sealed          []byte
	SealNonce       []byte
	AccessExpiresAt time.Time
	CreatedAt       time.Time
	LastSeenAt      time.Time
}

// CreateSession inserts a session.
func (s *Store) CreateSession(ctx context.Context, a *AuthSession) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO auth_sessions(id_hash, subject, username, name, roles, scope, sealed, seal_nonce,
			access_expires_at, created_at, last_seen_at, tenant) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		a.IDHash, a.Subject, a.Username, a.Name, nonNil(a.Roles), nonNil(a.Scope), a.Sealed, a.SealNonce,
		a.AccessExpiresAt, a.CreatedAt, a.LastSeenAt, a.Tenant)
	return err
}

// GetSession returns the session with the cookie hash, or ErrNotFound.
func (s *Store) GetSession(ctx context.Context, idHash []byte) (*AuthSession, error) {
	a := AuthSession{IDHash: idHash}
	err := s.Pool.QueryRow(ctx, `SELECT subject, username, name, roles, scope, sealed, seal_nonce, access_expires_at, created_at,
			last_seen_at, tenant FROM auth_sessions WHERE id_hash=$1`, idHash).
		Scan(&a.Subject, &a.Username, &a.Name, &a.Roles, &a.Scope, &a.Sealed, &a.SealNonce, &a.AccessExpiresAt, &a.CreatedAt,
			&a.LastSeenAt, &a.Tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &a, err
}

// UpdateSession stores refreshed tokens, identity, roles and scope, and the last-seen time.
func (s *Store) UpdateSession(ctx context.Context, a *AuthSession) error {
	_, err := s.Pool.Exec(ctx, `UPDATE auth_sessions SET username=$2, name=$3, roles=$4, scope=$5, sealed=$6, seal_nonce=$7,
			access_expires_at=$8, last_seen_at=$9, tenant=$10 WHERE id_hash=$1`,
		a.IDHash, a.Username, a.Name, nonNil(a.Roles), nonNil(a.Scope), a.Sealed, a.SealNonce, a.AccessExpiresAt, a.LastSeenAt, a.Tenant)
	return err
}

// TouchSession records activity.
func (s *Store) TouchSession(ctx context.Context, idHash []byte, t time.Time) error {
	_, err := s.Pool.Exec(ctx, `UPDATE auth_sessions SET last_seen_at=$2 WHERE id_hash=$1`, idHash, t)
	return err
}

// DeleteSession removes a session (logout, expiry, failed refresh).
func (s *Store) DeleteSession(ctx context.Context, idHash []byte) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM auth_sessions WHERE id_hash=$1`, idHash)
	return err
}

// DeleteExpiredSessions removes sessions idle since idleBefore or created before createdBefore.
func (s *Store) DeleteExpiredSessions(ctx context.Context, idleBefore, createdBefore time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM auth_sessions WHERE last_seen_at < $1 OR created_at < $2`, idleBefore, createdBefore)
	return tag.RowsAffected(), err
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// ---- audit log (SPEC-013 REQ-013-7) ----

// AuditRecord is one audit-log entry. Details never hold passwords, tokens or stream credentials.
type AuditRecord struct {
	ID        int64           `json:"id"`
	TS        time.Time       `json:"ts"`
	ActorSub  string          `json:"actor_sub"`
	ActorName string          `json:"actor_name"`
	Action    string          `json:"action"`
	Resource  string          `json:"resource"`
	Outcome   string          `json:"outcome"`
	ClientIP  string          `json:"client_ip"`
	Details   json.RawMessage `json:"details"`
	// TenantID is the tenant whose log holds the record; empty for platform events such as a
	// failed sign-in (SPEC-017 REQ-017-8).
	TenantID string `json:"tenant_id,omitempty"`
}

// Audit outcomes.
const (
	OutcomeOK     = "ok"
	OutcomeDenied = "denied"
	OutcomeError  = "error"
)

// WriteAudit appends a record. A zero TS means now. The record's TenantID, or else the tenant
// bound to ctx, names the tenant's log.
func (s *Store) WriteAudit(ctx context.Context, r AuditRecord) error {
	if len(r.Details) == 0 {
		r.Details = json.RawMessage(`{}`)
	}
	var ts *time.Time
	if !r.TS.IsZero() {
		ts = &r.TS
	}
	if r.TenantID == "" {
		r.TenantID = TenantFrom(ctx)
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO audit_log(ts, actor_sub, actor_name, action, resource, outcome, client_ip, details, tenant_id)
		VALUES (COALESCE($1, now()), $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''))`,
		ts, r.ActorSub, r.ActorName, r.Action, r.Resource, r.Outcome, r.ClientIP, r.Details, r.TenantID)
	return err
}

// AuditFilter selects audit records. Empty fields match everything.
type AuditFilter struct {
	From, To time.Time
	Actor    string // subject or username
	Action   string
	Limit    int
}

// ListAudit returns matching records, newest first.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, ts, actor_sub, actor_name, action, resource, outcome, client_ip, details,
			COALESCE(tenant_id, '') FROM audit_log WHERE ts >= $1 AND ts < $2
		  AND ($3 = '' OR actor_sub = $3 OR actor_name = $3) AND ($4 = '' OR action = $4)
		ORDER BY ts DESC, id DESC LIMIT $5`, f.From, f.To, f.Actor, f.Action, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRecord{}
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(&r.ID, &r.TS, &r.ActorSub, &r.ActorName, &r.Action, &r.Resource, &r.Outcome, &r.ClientIP, &r.Details, &r.TenantID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetAuditRetention replaces the audit log's retention policy (whole chunks are dropped).
func (s *Store) SetAuditRetention(ctx context.Context, days int) error {
	if days < 1 {
		return fmt.Errorf("audit retention must be at least 1 day, got %d", days)
	}
	if _, err := s.Pool.Exec(ctx, `SELECT remove_retention_policy('audit_log', if_exists => TRUE)`); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, fmt.Sprintf(`SELECT add_retention_policy('audit_log', INTERVAL '%d days')`, days))
	return err
}

// ---- scope resolution (SPEC-013 REQ-013-5) ----

// Place is where a floor is: its building and site.
type Place struct {
	SiteID     string
	BuildingID string
}

// FloorPlace returns the floor's building and site, or ErrNotFound.
func (s *Store) FloorPlace(ctx context.Context, floorID string) (Place, error) {
	var p Place
	err := s.Pool.QueryRow(ctx, `SELECT b.site_id, f.building_id FROM floors f JOIN buildings b ON b.id = f.building_id
		WHERE f.id=$1`, floorID).Scan(&p.SiteID, &p.BuildingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// FloorPlaces maps every floor to its building and site.
func (s *Store) FloorPlaces(ctx context.Context) (map[string]Place, error) {
	rows, err := s.Pool.Query(ctx, `SELECT f.id, b.site_id, f.building_id FROM floors f JOIN buildings b ON b.id = f.building_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Place{}
	for rows.Next() {
		var id string
		var p Place
		if err := rows.Scan(&id, &p.SiteID, &p.BuildingID); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}
