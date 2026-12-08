//go:build integration

// Integration tests against the compose Postgres: go test -tags integration ./internal/store/
// (DATABASE_URL defaults to the compose database).
package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"campusvision/internal/config"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), config.Load().DatabaseURL)
	if err != nil {
		t.Skipf("no database: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

// REQ-013-7: the audit log accepts inserts and refuses UPDATE and DELETE; retention is a policy.
func TestAuditAppendOnly(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	action := "test.append_only." + time.Now().Format("150405.000000")
	if err := st.WriteAudit(ctx, AuditRecord{ActorSub: "it", ActorName: "integration", Action: action, Outcome: OutcomeOK,
		Details: json.RawMessage(`{"n":1}`)}); err != nil {
		t.Fatal(err)
	}
	recs, err := st.ListAudit(ctx, AuditFilter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Minute), Action: action})
	if err != nil || len(recs) != 1 || recs[0].ActorName != "integration" {
		t.Fatalf("list: %+v %v", recs, err)
	}
	for _, sql := range []string{
		`UPDATE audit_log SET outcome='denied' WHERE action=$1`,
		`DELETE FROM audit_log WHERE action=$1`,
	} {
		_, err := st.Pool.Exec(ctx, sql, action)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := st.SetAuditRetention(ctx, 365); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM timescaledb_information.jobs
		WHERE hypertable_name='audit_log' AND proc_name='policy_retention'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("retention policies: %d %v", n, err)
	}
}

// REQ-013-2: sessions round-trip and expire.
func TestSessionStore(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	h := []byte("integration-" + now.Format(time.RFC3339Nano))
	s := &AuthSession{IDHash: h, Subject: "s", Roles: []string{"viewer"}, Scope: []string{"*"}, Sealed: []byte{1}, SealNonce: []byte{2},
		AccessExpiresAt: now.Add(5 * time.Minute), CreatedAt: now.Add(-13 * time.Hour), LastSeenAt: now}
	if err := st.CreateSession(ctx, s); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSession(ctx, h)
	if err != nil || got.Subject != "s" || got.Roles[0] != "viewer" || !got.AccessExpiresAt.Equal(s.AccessExpiresAt) {
		t.Fatalf("%+v %v", got, err)
	}
	if n, err := st.DeleteExpiredSessions(ctx, now.Add(-30*time.Minute), now.Add(-12*time.Hour)); err != nil || n < 1 {
		t.Fatalf("expired: %d %v", n, err)
	}
	if _, err := st.GetSession(ctx, h); err != ErrNotFound {
		t.Fatalf("still there: %v", err)
	}
}
