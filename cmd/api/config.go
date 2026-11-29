package main

import (
	"fmt"
	"log/slog"
)

// config holds the settings the API server reads from the environment.
type config struct {
	addr     string
	logLevel slog.Level
}

// loadConfig builds a config from environment variables, using defaults for
// unset ones. It takes getenv as a parameter instead of calling os.Getenv,
// so tests can pass a fake environment without touching the real one.
func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		addr:     ":8080",
		logLevel: slog.LevelInfo,
	}

	if v := getenv("API_ADDR"); v != "" {
		cfg.addr = v
	}

	if v := getenv("LOG_LEVEL"); v != "" {
		if err := cfg.logLevel.UnmarshalText([]byte(v)); err != nil {
			return config{}, fmt.Errorf("parsing LOG_LEVEL %q: %w", v, err)
		}
	}

	return cfg, nil
}
