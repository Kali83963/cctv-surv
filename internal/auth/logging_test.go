package auth

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// REQ-013-10: tokens, the session cookie, the client secret and authorization codes appear in
// neither the logs nor the audit log, across sign-in, use, refresh, failures and logout.
func TestNoSecretsInLogs(t *testing.T) {
	f := newFixture(t)
	var codes []string
	// A successful sign-in, recording the code.
	loc, lc := f.startLogin(t, "/")
	q := f.idp.Authorize(loc, user("admin"))
	codes = append(codes, q.Get("code"))
	w := f.callback(q, lc)
	sc := cookieNamed(w, SessionCookie)
	if sc == nil {
		t.Fatal("no session")
	}
	// Use, refresh, a failed exchange (code replayed), a bad bearer token, a revoked refresh.
	_, _ = f.as(sc)
	f.clk.advance(6 * time.Minute)
	_, _ = f.as(sc)
	loc, lc = f.startLogin(t, "/")
	q2 := f.idp.Authorize(loc, user("admin"))
	q2.Set("code", codes[0])
	f.callback(q2, lc)
	r := newReq("GET", "/v1/sites")
	r.Header.Set("Authorization", "Bearer "+f.idp.Issued[0]+"x")
	f.a.Guard(AggregatesRead, okHandler).ServeHTTP(newRecorder(), r)
	r = newReq("POST", "/auth/logout")
	r.Header.Set("Origin", publicURL)
	r.AddCookie(sc)
	f.a.HandleLogout(newRecorder(), r)
	sc2, _ := f.login(t, user("viewer"), "/")
	f.idp.RefreshDisabled = true
	f.clk.advance(6 * time.Minute)
	_, _ = f.as(sc2)

	var audit strings.Builder
	for _, rec := range f.audit.recs {
		audit.WriteString(rec.Resource + " " + string(rec.Details) + "\n")
	}
	secrets := append(append([]string{sc.Value, sc2.Value, "s3cret-client"}, codes...), f.idp.Issued...)
	logs := f.logs.String()
	if !strings.Contains(logs, "sign-in failed") || !strings.Contains(logs, "session refresh failed") {
		t.Fatalf("expected log lines missing:\n%s", logs)
	}
	for _, s := range secrets {
		for _, part := range []string{s, url.QueryEscape(s)} {
			if strings.Contains(logs, part) {
				t.Fatalf("secret in logs:\n%s", logs)
			}
			if strings.Contains(audit.String(), part) {
				t.Fatalf("secret in audit:\n%s", audit.String())
			}
		}
	}
}
