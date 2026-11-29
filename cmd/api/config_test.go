package main

import (
	"log/slog"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    config
		wantErr bool
	}{
		{
			name: "defaults when nothing is set",
			env:  map[string]string{},
			want: config{addr: ":8080", logLevel: slog.LevelInfo},
		},
		{
			name: "values from environment",
			env:  map[string]string{"API_ADDR": "127.0.0.1:9000", "LOG_LEVEL": "debug"},
			want: config{addr: "127.0.0.1:9000", logLevel: slog.LevelDebug},
		},
		{
			name: "log level is case-insensitive",
			env:  map[string]string{"LOG_LEVEL": "WARN"},
			want: config{addr: ":8080", logLevel: slog.LevelWarn},
		},
		{
			name:    "invalid log level is an error",
			env:     map[string]string{"LOG_LEVEL": "loud"},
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
