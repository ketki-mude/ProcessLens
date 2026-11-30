// Command api runs the ProcessLens HTTP server.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ketki-mude/processlens/internal/httpapi"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/store"
)

const (
	// shutdownTimeout is how long in-flight requests get to finish after a stop signal.
	shutdownTimeout = 10 * time.Second
	// dbConnectTimeout bounds the startup check that the database is reachable.
	dbConnectTimeout = 5 * time.Second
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
	api := httpapi.NewServer(logger, st, ingest.NewService(st))

	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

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

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down http server: %w", err)
	}
	logger.Info("http server stopped")
	return nil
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
