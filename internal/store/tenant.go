package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---- the tenant of a request (SPEC-017 REQ-017-4) ----

type tenantKey struct{}

// WithTenant returns ctx bound to a tenant. Every query the store runs with this context is
// made on a connection whose app.tenant_id is the tenant, so row-level security admits that
// tenant's rows only (for the gateway's cv_app pool). An empty id binds no tenant.
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, tenantKey{}, tenantID)
}

// TenantFrom returns the tenant bound to ctx, or "".
func TenantFrom(ctx context.Context) string {
	t, _ := ctx.Value(tenantKey{}).(string)
	return t
}

// AppRole is the database role the gateway's requests run as (SPEC-017 D2).
const AppRole = "cv_app"

// connTenants remembers which tenant each pooled connection carries, so a connection is only
// reset when it was set.
type connTenants struct {
	mu sync.Mutex
	m  map[*pgx.Conn]string
}

func (c *connTenants) get(conn *pgx.Conn) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[conn]
}

func (c *connTenants) set(conn *pgx.Conn, t string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t == "" {
		delete(c.m, conn)
	} else {
		c.m[conn] = t
	}
}

// tenantHooks sets app.tenant_id from the acquiring context and resets it on release, so a
// pooled connection never carries one request's tenant into another (REQ-017-4).
func tenantHooks(cfg *pgxpool.Config) {
	ct := &connTenants{m: map[*pgx.Conn]string{}}
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		want := TenantFrom(ctx)
		if ct.get(conn) == want {
			return true, nil
		}
		if _, err := conn.Exec(ctx, `SELECT set_config('app.tenant_id', $1, false)`, want); err != nil {
			ct.set(conn, "")
			return false, err // the pool destroys the connection
		}
		ct.set(conn, want)
		return true, nil
	}
	cfg.AfterRelease = func(conn *pgx.Conn) bool {
		if ct.get(conn) == "" {
			return true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, `RESET app.tenant_id`); err != nil {
			ct.set(conn, "")
			return false
		}
		ct.set(conn, "")
		return true
	}
	prevClose := cfg.BeforeClose
	cfg.BeforeClose = func(conn *pgx.Conn) {
		ct.set(conn, "")
		if prevClose != nil {
			prevClose(conn)
		}
	}
}

// OpenApp connects like Open, then runs every connection as role (cv_app: row-level security
// enforced). The login may be cv_app itself or a role allowed to SET ROLE to it. REQ-017-4
func OpenApp(ctx context.Context, dsn, role string) (*Store, error) {
	return open(ctx, dsn, role)
}

func open(ctx context.Context, dsn, role string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	tenantHooks(cfg)
	if role != "" {
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `SELECT set_config('role', $1, false)`, role)
			return err
		}
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres ping: %w", err)
	}
	return &Store{Pool: pool}, nil
}

// IDTaken reports whether err is a write refused because the id belongs to another tenant: an
// upsert whose conflicting row row-level security hides (SPEC-017 D5).
func IDTaken(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42501" && strings.Contains(pe.Message, "row-level security")
}

// ---- tenants (REQ-017-1) ----

// Tenant is an organisation using the deployment.
type Tenant struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Timezone   string     `json:"timezone"`
	CreatedAt  time.Time  `json:"created_at"`
	DisabledAt *time.Time `json:"disabled_at"`
}

// TenantIDPattern is the form of a tenant id.
var TenantIDPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

const tenantCols = `id, name, timezone, created_at, disabled_at`

func scanTenant(r pgx.CollectableRow) (Tenant, error) {
	var t Tenant
	err := r.Scan(&t.ID, &t.Name, &t.Timezone, &t.CreatedAt, &t.DisabledAt)
	return t, err
}

// ListTenants returns every tenant (system connection) or the bound one (cv_app).
func (s *Store) ListTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+tenantCols+` FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTenant)
}

// GetTenant returns one tenant, or ErrNotFound.
func (s *Store) GetTenant(ctx context.Context, id string) (*Tenant, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+tenantCols+` FROM tenants WHERE id=$1`, id)
	if err != nil {
		return nil, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, scanTenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// UpsertTenant creates or renames a tenant and sets whether it is disabled (an already disabled
// tenant keeps its original time). It returns the stored tenant and whether it was created.
func (s *Store) UpsertTenant(ctx context.Context, t Tenant, disabled bool) (*Tenant, bool, error) {
	rows, err := s.Pool.Query(ctx, `INSERT INTO tenants(id, name, timezone, disabled_at)
		VALUES ($1, $2, $3, CASE WHEN $4 THEN now() END)
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, timezone=EXCLUDED.timezone,
			disabled_at = CASE WHEN $4 THEN COALESCE(tenants.disabled_at, now()) END
		RETURNING `+tenantCols+`, (xmax = 0)`, t.ID, t.Name, t.Timezone, disabled)
	if err != nil {
		return nil, false, err
	}
	var created bool
	out, err := pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (Tenant, error) {
		var t Tenant
		err := r.Scan(&t.ID, &t.Name, &t.Timezone, &t.CreatedAt, &t.DisabledAt, &created)
		return t, err
	})
	if err != nil {
		return nil, false, err
	}
	return &out, created, nil
}

// EnsureTenant creates the tenant when it does not exist; an existing one keeps its name and
// whether it is disabled (the seed must not re-enable a tenant). REQ-017-10
func (s *Store) EnsureTenant(ctx context.Context, t Tenant) error {
	if t.Timezone == "" {
		t.Timezone = "UTC"
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO tenants(id, name, timezone) VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING`,
		t.ID, t.Name, t.Timezone)
	return err
}

// SiteTenant returns the tenant of a site, or ErrNotFound (system connection).
func (s *Store) SiteTenant(ctx context.Context, siteID string) (string, error) {
	var t string
	err := s.Pool.QueryRow(ctx, `SELECT tenant_id FROM sites WHERE id=$1`, siteID).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return t, err
}
