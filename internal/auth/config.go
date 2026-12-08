package auth

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Modes (REQ-013-8).
const (
	ModeOIDC = "oidc"
	ModeOff  = "off"
)

// Config configures authentication. Load it with LoadConfig.
type Config struct {
	Mode string
	// Issuer is the public issuer URL, as it appears in tokens and as browsers reach it.
	Issuer string
	// DiscoveryURL is where the gateway fetches the discovery document when it reaches the
	// provider by another name than browsers do (compose: http://keycloak:8080/...). Optional.
	DiscoveryURL string
	ClientID     string
	ClientSecret string
	// PublicURL is the gateway's external base URL (redirect URI, cookie Secure flag, CSRF origin).
	PublicURL string

	IdleTimeout     time.Duration // 30 min
	AbsoluteTimeout time.Duration // 12 h
	ClockSkew       time.Duration // 60 s
	AuditRetention  int           // days, 365
}

// Defaults of SPEC-013.
const (
	DefaultIdleTimeout     = 30 * time.Minute
	DefaultAbsoluteTimeout = 12 * time.Hour
	DefaultClockSkew       = 60 * time.Second
	DefaultAuditRetention  = 365
)

// LoadConfig reads AUTH_MODE, OIDC_ISSUER, OIDC_DISCOVERY_URL, OIDC_CLIENT_ID, OIDC_CLIENT_SECRET,
// PUBLIC_URL and AUDIT_RETENTION_DAYS through getenv. In oidc mode (the default) a missing value
// is an error: the gateway refuses to start rather than run open (REQ-013-8).
func LoadConfig(getenv func(string) string) (Config, error) {
	c := Config{
		Mode:            strings.ToLower(strings.TrimSpace(getenv("AUTH_MODE"))),
		Issuer:          strings.TrimRight(getenv("OIDC_ISSUER"), "/"),
		DiscoveryURL:    strings.TrimRight(getenv("OIDC_DISCOVERY_URL"), "/"),
		ClientID:        getenv("OIDC_CLIENT_ID"),
		ClientSecret:    getenv("OIDC_CLIENT_SECRET"),
		PublicURL:       strings.TrimRight(getenv("PUBLIC_URL"), "/"),
		IdleTimeout:     DefaultIdleTimeout,
		AbsoluteTimeout: DefaultAbsoluteTimeout,
		ClockSkew:       DefaultClockSkew,
		AuditRetention:  DefaultAuditRetention,
	}
	if v := getenv("AUDIT_RETENTION_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("AUDIT_RETENTION_DAYS must be a positive number of days, got %q", v)
		}
		c.AuditRetention = n
	}
	switch c.Mode {
	case "", ModeOIDC:
		c.Mode = ModeOIDC
	case ModeOff:
		return c, nil
	default:
		return c, fmt.Errorf("AUTH_MODE must be oidc or off, got %q", c.Mode)
	}
	var missing []string
	for _, kv := range [][2]string{{"OIDC_ISSUER", c.Issuer}, {"OIDC_CLIENT_ID", c.ClientID},
		{"OIDC_CLIENT_SECRET", c.ClientSecret}, {"PUBLIC_URL", c.PublicURL}} {
		if kv[1] == "" {
			missing = append(missing, kv[0])
		}
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("AUTH_MODE=oidc needs %s (or AUTH_MODE=off for tests and tools only)", strings.Join(missing, ", "))
	}
	for _, kv := range [][2]string{{"OIDC_ISSUER", c.Issuer}, {"PUBLIC_URL", c.PublicURL}, {"OIDC_DISCOVERY_URL", c.DiscoveryURL}} {
		if kv[1] == "" {
			continue
		}
		u, err := url.Parse(kv[1])
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, fmt.Errorf("%s must be an absolute http(s) URL", kv[0])
		}
	}
	return c, nil
}

// origin returns scheme://host of the public URL.
func (c Config) origin() string {
	u, err := url.Parse(c.PublicURL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// secure reports whether cookies get the Secure flag.
func (c Config) secure() bool { return strings.HasPrefix(c.PublicURL, "https://") }
