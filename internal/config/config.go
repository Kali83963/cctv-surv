// Package config reads service configuration from the environment with local-dev defaults (REQ-001-5).
package config

import (
	"fmt"
	"os"
	"strconv"
)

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

// DetectorInputPx reads DETECTOR_INPUT_PX, the detector's input size in pixels (default 640):
// the api-gateway's quality layer and the vision-worker's ownership must use the same value.
// REQ-015-10
func DetectorInputPx() (int, error) {
	v := Env("DETECTOR_INPUT_PX", "640")
	n, err := strconv.Atoi(v)
	if err != nil || n < 32 || n > 4096 {
		return 0, fmt.Errorf("DETECTOR_INPUT_PX %q: want a pixel size, 32..4096", v)
	}
	return n, nil
}
