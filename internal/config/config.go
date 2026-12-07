// Package config reads service configuration from the environment with local-dev defaults (REQ-001-5).
package config

import "os"

// Config is shared by all services.
type Config struct {
	DatabaseURL string
	NATSURL     string
	HTTPAddr    string
}

// Load reads the environment.
func Load() Config {
	return Config{
		DatabaseURL: Env("DATABASE_URL", "postgres://postgres:cv@localhost:5433/campusvision?sslmode=disable"),
		NATSURL:     Env("NATS_URL", "nats://localhost:4222"),
		HTTPAddr:    Env("HTTP_ADDR", ":8080"),
	}
}

// Env returns the variable or a default.
func Env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}
