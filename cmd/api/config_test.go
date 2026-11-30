package main

import (
	"log/slog"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	const dbURL = "postgres://user:pass@localhost:5433/db"
	base := config{addr: ":8080", logLevel: slog.LevelInfo, databaseURL: dbURL, embedDim: 768, geminiThinking: "low"}

	tests := []struct {
		name    string
		env     map[string]string
		want    func(c config) config // changes from base
		wantErr bool
	}{
		{
			name: "defaults when only DATABASE_URL is set",
			env:  map[string]string{"DATABASE_URL": dbURL},
			want: func(c config) config { return c },
		},
		{
			name: "values from environment",
			env:  map[string]string{"API_ADDR": "127.0.0.1:9000", "LOG_LEVEL": "debug", "DATABASE_URL": dbURL, "REDIS_URL": "redis://r:6379/0"},
			want: func(c config) config {
				c.addr, c.logLevel, c.redisURL = "127.0.0.1:9000", slog.LevelDebug, "redis://r:6379/0"
				return c
			},
		},
		{
			name: "Gemini settings are trimmed",
			env: map[string]string{"DATABASE_URL": dbURL, "GEMINI_API_KEY": "  key \n", "GEMINI_MODEL": " model ",
				"GEMINI_EMBED_MODEL": "embed", "EMBED_DIM": "768"},
			want: func(c config) config {
				c.geminiAPIKey, c.geminiModel, c.geminiEmbedModel = "key", "model", "embed"
				return c
			},
		},
		{
			name: "log level is case-insensitive",
			env:  map[string]string{"LOG_LEVEL": "WARN", "DATABASE_URL": dbURL},
			want: func(c config) config { c.logLevel = slog.LevelWarn; return c },
		},
		{
			name: "thinking level can be changed or turned off",
			env:  map[string]string{"DATABASE_URL": dbURL, "GEMINI_THINKING_LEVEL": "none"},
			want: func(c config) config { c.geminiThinking = ""; return c },
		},
		{name: "invalid log level", env: map[string]string{"LOG_LEVEL": "loud", "DATABASE_URL": dbURL}, wantErr: true},
		{name: "missing DATABASE_URL", env: map[string]string{}, wantErr: true},
		{name: "EMBED_DIM not a number", env: map[string]string{"DATABASE_URL": dbURL, "EMBED_DIM": "big"}, wantErr: true},
		{name: "EMBED_DIM not matching the database", env: map[string]string{"DATABASE_URL": dbURL, "EMBED_DIM": "1536"}, wantErr: true},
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
			if want := tt.want(base); got != want {
				t.Errorf("loadConfig() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAgentEnabled(t *testing.T) {
	if (config{geminiAPIKey: "k"}).agentEnabled() {
		t.Error("agent enabled without a model")
	}
	if !(config{geminiAPIKey: "k", geminiModel: "m"}).agentEnabled() {
		t.Error("agent disabled with a key and a model")
	}
}
