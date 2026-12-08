package auth

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// REQ-013-8: oidc is the default mode and needs issuer, client ID and secret, and the public URL.
func TestOIDCConfigRequired(t *testing.T) {
	full := map[string]string{"OIDC_ISSUER": "http://localhost:8081/realms/campusvision", "OIDC_CLIENT_ID": "campus-vision",
		"OIDC_CLIENT_SECRET": "x", "PUBLIC_URL": "http://localhost:8080/"}
	c, err := LoadConfig(env(full))
	if err != nil || c.Mode != ModeOIDC || c.PublicURL != "http://localhost:8080" || c.AuditRetention != 365 || c.origin() != "http://localhost:8080" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, k := range []string{"OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "PUBLIC_URL"} {
		m := map[string]string{}
		for kk, v := range full {
			if kk != k {
				m[kk] = v
			}
		}
		if _, err := LoadConfig(env(m)); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("missing %s: %v", k, err)
		}
	}
	if _, err := LoadConfig(env(map[string]string{})); err == nil {
		t.Error("empty environment accepted: the gateway would run open")
	}
	if c, err := LoadConfig(env(map[string]string{"AUTH_MODE": "off"})); err != nil || c.Mode != ModeOff {
		t.Errorf("off: %v", err)
	}
	bad := []map[string]string{
		{"AUTH_MODE": "none"},
		{"AUTH_MODE": "off", "AUDIT_RETENTION_DAYS": "0"},
	}
	m := map[string]string{}
	for k, v := range full {
		m[k] = v
	}
	m["PUBLIC_URL"] = "localhost:8080"
	bad = append(bad, m)
	for _, b := range bad {
		if _, err := LoadConfig(env(b)); err == nil {
			t.Errorf("accepted %v", b)
		}
	}
}
