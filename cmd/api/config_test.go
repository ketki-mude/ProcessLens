package main

import (
	"log/slog"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	const dbURL = "postgres://user:pass@localhost:5433/db"

	tests := []struct {
		name    string
		env     map[string]string
		want    config
		wantErr bool
	}{
		{
			name: "defaults when only DATABASE_URL is set",
			env:  map[string]string{"DATABASE_URL": dbURL},
			want: config{addr: ":8080", logLevel: slog.LevelInfo, databaseURL: dbURL},
		},
		{
			name: "values from environment",
			env:  map[string]string{"API_ADDR": "127.0.0.1:9000", "LOG_LEVEL": "debug", "DATABASE_URL": dbURL},
			want: config{addr: "127.0.0.1:9000", logLevel: slog.LevelDebug, databaseURL: dbURL},
		},
		{
			name: "log level is case-insensitive",
			env:  map[string]string{"LOG_LEVEL": "WARN", "DATABASE_URL": dbURL},
			want: config{addr: ":8080", logLevel: slog.LevelWarn, databaseURL: dbURL},
		},
		{
			name:    "invalid log level is an error",
			env:     map[string]string{"LOG_LEVEL": "loud", "DATABASE_URL": dbURL},
			wantErr: true,
		},
		{
			name:    "missing DATABASE_URL is an error",
			env:     map[string]string{},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A missing key in a map returns "", exactly like an unset env var.
			getenv := func(key string) string { return tt.env[key] }

			got, err := loadConfig(getenv)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("loadConfig() error = nil, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("loadConfig() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("loadConfig() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
