package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// embeddingColumnSize is the vector size of spec_chunks.embedding
// (migration 000003). EMBED_DIM must match it.
const embeddingColumnSize = 768

// config holds the settings the API server reads from the environment.
type config struct {
	addr        string
	logLevel    slog.Level
	databaseURL string // contains a password: never log it
	redisURL    string // optional; without it, specs aren't queued

	geminiAPIKey     string // secret: never log it
	geminiModel      string
	geminiEmbedModel string
	geminiThinking   string // thinking level for the agent's model; "" sends none
	embedDim         int
}

// agentEnabled reports whether the Gemini agent can be created.
func (c config) agentEnabled() bool {
	return c.geminiAPIKey != "" && c.geminiModel != ""
}

// loadConfig builds a config from environment variables, using defaults for
// unset ones. It takes getenv as a parameter instead of calling os.Getenv,
// so tests can pass a fake environment without touching the real one.
// Values are trimmed: a stray space in .env must not break an API key.
func loadConfig(getenv func(string) string) (config, error) {
	get := func(key string) string { return strings.TrimSpace(getenv(key)) }

	cfg := config{
		addr:             ":8080",
		logLevel:         slog.LevelInfo,
		databaseURL:      get("DATABASE_URL"),
		redisURL:         get("REDIS_URL"),
		geminiAPIKey:     get("GEMINI_API_KEY"),
		geminiModel:      get("GEMINI_MODEL"),
		geminiEmbedModel: get("GEMINI_EMBED_MODEL"),
		geminiThinking:   "low",
		embedDim:         embeddingColumnSize,
	}
	// The agent's thinking level defaults to "low"; "none" sends no setting.
	switch v := get("GEMINI_THINKING_LEVEL"); v {
	case "":
	case "none":
		cfg.geminiThinking = ""
	default:
		cfg.geminiThinking = v
	}

	if v := get("API_ADDR"); v != "" {
		cfg.addr = v
	}
	if v := get("LOG_LEVEL"); v != "" {
		if err := cfg.logLevel.UnmarshalText([]byte(v)); err != nil {
			return config{}, fmt.Errorf("parsing LOG_LEVEL %q: %w", v, err)
		}
	}
	if cfg.databaseURL == "" {
		return config{}, errors.New("DATABASE_URL is required")
	}
	if v := get("EMBED_DIM"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return config{}, fmt.Errorf("parsing EMBED_DIM %q: %w", v, err)
		}
		if n != embeddingColumnSize {
			return config{}, fmt.Errorf("EMBED_DIM is %d but the database stores %d-dimensional embeddings", n, embeddingColumnSize)
		}
		cfg.embedDim = n
	}

	return cfg, nil
}
