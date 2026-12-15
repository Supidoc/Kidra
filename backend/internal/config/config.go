// Package config holds process-wide settings: the env file, environment lookups and
// the build version.
package config

import (
	"os"
	"strings"
)

// Set at build time:
//
//	go build -ldflags "-X kidra/internal/config.Version=v1.2.3 -X kidra/internal/config.Commit=abc1234"
var (
	Version = "dev"
	Commit  = "unknown"
)

// EnvOr returns the trimmed value of an environment variable, or fallback when unset/empty.
func EnvOr(name string, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
