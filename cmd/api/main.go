// Command api runs the ProcessLens HTTP server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/gemini"
	"github.com/ketki-mude/processlens/internal/httpapi"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/jobs"
	"github.com/ketki-mude/processlens/internal/runner"
	"github.com/ketki-mude/processlens/internal/store"
)

const (
	// shutdownTimeout is how long in-flight requests and discovery runs get
	// to finish after a stop signal.
	shutdownTimeout = 10 * time.Second
	// dbConnectTimeout bounds the startup check that the database is reachable.
	dbConnectTimeout = 5 * time.Second
	// maxConcurrentRuns limits how many discovery runs execute at once.
	maxConcurrentRuns = 2
)

func main() {
	if err := run(context.Background(), os.Getenv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "api: %v\n", err)
		os.Exit(1)
	}
}

// run is the real program. main only reports its error, so every deferred
// cleanup in run executes before the process exits.
func run(ctx context.Context, getenv func(string) string, logOut io.Writer) error {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: cfg.logLevel}))

	// ctx is cancelled on the first SIGINT (Ctrl+C) or SIGTERM (docker stop).
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := connectDB(ctx, cfg.databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	logger.Info("connected to database")

	st := store.New(pool)

	// Runs still marked queued or running belonged to a previous process
	// that stopped before finishing them; nothing will ever complete them.
	stale, err := st.FailStaleRuns(ctx)
	if err != nil {
		return err
	}
	if stale > 0 {
		logger.Warn("marked interrupted discovery runs as failed", "runs", stale)
	}

	// Redis carries spec jobs to the Python worker. Without it, discovery
	// still works but no spec is written.
	var queue *jobs.Queue
	var afterDiscovery runner.AfterSuccess
	if cfg.redisURL != "" {
		rdb, err := connectRedis(ctx, cfg.redisURL)
		if err != nil {
			return err
		}
		defer func() {
			if err := rdb.Close(); err != nil {
				logger.Error("closing Redis client", "err", err)
			}
		}()
		queue = jobs.NewQueue(rdb, st, jobs.SpecStream)
		afterDiscovery = queue.RequestSpec
		logger.Info("connected to Redis; specs are queued after discovery")
	} else {
		logger.Warn("REDIS_URL is not set: specs will not be written")
	}

	progress := runner.NewBroker()
	discoveryRunner := runner.New(st, progress, discovery.InvoiceApprovalConfig(), logger, maxConcurrentRuns, afterDiscovery)

	deps := httpapi.Deps{
		Logger:     logger,
		Logs:       st,
		Ingester:   ingest.NewService(st),
		Runs:       st,
		Discoverer: discoveryRunner,
		Progress:   progress,
	}
	deps.SpecDocs = st
	if queue != nil {
		deps.SpecQueue = queue // only when set: see the typed-nil note on Deps.Agent
	}
	if cfg.agentEnabled() {
		a, err := newAgent(ctx, cfg, st, logger)
		if err != nil {
			return err
		}
		deps.Agent = a
		logger.Info("agent enabled", "model", cfg.geminiModel, "embed_model", cfg.geminiEmbedModel)
	} else {
		logger.Warn("agent disabled: set GEMINI_API_KEY and GEMINI_MODEL to enable POST /api/ask")
	}
	api := httpapi.NewServer(deps)

	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second, // progress streams lift this for themselves
		IdleTimeout:       60 * time.Second,
	}
	// Shutdown waits for active requests; progress streams would keep it
	// waiting, so they are told to end as soon as shutdown begins.
	srv.RegisterOnShutdown(api.CloseStreams)

	// ListenAndServe blocks, so it runs in its own goroutine. The channel is
	// buffered so that goroutine can always send and exit, even if nobody reads.
	serveErr := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.addr)
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		// The server stopped by itself, for example because the port is taken.
		return fmt.Errorf("serving http: %w", err)
	case <-ctx.Done():
		// Restore default signal handling: a second Ctrl+C now exits immediately.
		stop()
		logger.Info("shutdown signal received, draining requests", "timeout", shutdownTimeout.String())
	}

	// ctx is already cancelled, so derive a context that keeps its values but
	// not its cancellation, then give Shutdown a fixed deadline.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	// Stop taking requests first (so no new runs start), then cancel the
	// runs in progress and wait for them to record their outcome. Both
	// steps always run; errors.Join reports either failure.
	err = errors.Join(
		wrapErr("shutting down http server", srv.Shutdown(shutdownCtx)),
		wrapErr("stopping discovery runs", discoveryRunner.Shutdown(shutdownCtx)),
	)
	if err != nil {
		return err
	}
	logger.Info("server stopped")
	return nil
}

// connectRedis opens a Redis client and checks, with a timeout, that the
// server answers.
func connectRedis(ctx context.Context, url string) (*redis.Client, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("parsing REDIS_URL: %w", err)
	}
	rdb := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, dbConnectTimeout)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		return nil, errors.Join(fmt.Errorf("connecting to Redis: %w", err), rdb.Close())
	}
	return rdb, nil
}

// newAgent builds the question-answering agent on Gemini. Spec search is
// available only when an embedding model is configured.
func newAgent(ctx context.Context, cfg config, st *store.Store, logger *slog.Logger) (*agent.Agent, error) {
	llm, err := gemini.New(ctx, gemini.Config{
		APIKey:        cfg.geminiAPIKey,
		Model:         cfg.geminiModel,
		EmbedModel:    cfg.geminiEmbedModel,
		EmbedDim:      cfg.embedDim,
		ThinkingLevel: cfg.geminiThinking,
	})
	if err != nil {
		return nil, fmt.Errorf("setting up Gemini: %w", err)
	}

	// Keep embedder a nil interface (not a nil *gemini.Client) when there
	// is no embedding model, so search_spec can tell it is unavailable.
	var embedder agent.Embedder
	if cfg.geminiEmbedModel != "" {
		embedder = llm
	}

	a, err := agent.New(llm, agent.ProcessTools(st, embedder), st, logger, agent.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating agent: %w", err)
	}
	return a, nil
}

// wrapErr adds context to err, keeping nil as nil.
func wrapErr(doing string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", doing, err)
}

// connectDB opens a connection pool and checks, with a timeout, that the
// database answers. The pool itself connects lazily, so without the ping a
// wrong URL would only show up on the first request.
func connectDB(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("creating database pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, dbConnectTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting to database: %w", err)
	}
	return pool, nil
}
