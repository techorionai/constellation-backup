package config

import (
	"fmt"
	"log/slog"
	"path/filepath"

	platform "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/health"
)

// Env are the process settings. They come from environment variables with the
// prefix BACKUP_.
type Env struct {
	Config   string `env:"CONFIG" envDefault:"/etc/constellation-backup/config.yaml"`
	LogLevel string `env:"LOG_LEVEL" envDefault:"info"`
	// Admin is the admin server of the command schedule (decision D10 of
	// plan 002). BACKUP_ADMIN__ADDR sets the address.
	Admin health.Config `envPrefix:"ADMIN__"`
}

// LoadEnv reads the process settings.
func LoadEnv() (Env, error) {
	var e Env
	if err := platform.Load("BACKUP_", &e); err != nil {
		return e, err
	}
	if e.Config == "" || (!filepath.IsAbs(e.Config) && e.Config[0] != '/') {
		return e, fmt.Errorf("BACKUP_CONFIG must be an absolute path")
	}
	if _, err := e.Level(); err != nil {
		return e, err
	}
	return e, nil
}

// Level returns the log level.
func (e Env) Level() (slog.Level, error) {
	var l slog.Level
	switch e.LogLevel {
	case "debug", "info", "warn", "error":
		if err := l.UnmarshalText([]byte(e.LogLevel)); err != nil {
			return l, err
		}
		return l, nil
	}
	return l, fmt.Errorf("BACKUP_LOG_LEVEL must be debug, info, warn, or error")
}
