// Package dbtest gives integration tests their own migrated PostgreSQL schema.
//
// Every call to New creates a fresh schema (a namespace inside the test
// database), applies all migrations to it and drops it when the test ends.
// Tests are fully isolated from each other, even when test packages run in
// parallel, and nothing is left behind in the database.
package dbtest

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	// Blank imports register the "pgx5" database driver and the "file"
	// migration source with golang-migrate (they run init functions).
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// New returns a pool connected to a new, migrated schema in the database at
// TEST_DATABASE_URL. The schema is dropped when the test ends. If
// TEST_DATABASE_URL is not set, the test is skipped.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()

	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping integration test (run `make test`)")
	}

	if err := ensureExtensions(t.Context(), baseURL); err != nil {
		t.Fatalf("preparing test database (is `make up` running and `make test-db` done?): %v", err)
	}

	schema := fmt.Sprintf("test_%016x", rand.Uint64())
	if err := createSchema(t.Context(), baseURL, schema); err != nil {
		t.Fatalf("creating test schema: %v", err)
	}
	// t.Context() is already cancelled when cleanups run, so dropping the
	// schema gets its own short-lived context.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := dropSchema(ctx, baseURL, schema); err != nil {
			t.Errorf("dropping test schema %s: %v", schema, err)
		}
	})

	schemaURL, err := withSearchPath(baseURL, schema)
	if err != nil {
		t.Fatalf("building test database URL: %v", err)
	}
	if err := migrateUp(schemaURL); err != nil {
		t.Fatalf("applying migrations: %v", err)
	}

	pool, err := pgxpool.New(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	// Cleanups run last-registered first, so the pool closes before the
	// schema is dropped.
	t.Cleanup(pool.Close)
	return pool
}

// extensionLockID is an arbitrary key for a PostgreSQL advisory lock.
const extensionLockID = 7_201_004

// ensureExtensions installs pgvector into the shared public schema once.
// Extensions belong to the whole database, so a test schema can't own one;
// the transaction-scoped advisory lock stops parallel test packages from
// racing to create it.
func ensureExtensions(ctx context.Context, databaseURL string) error {
	return execOnce(ctx, databaseURL, fmt.Sprintf(`
		BEGIN;
		SELECT pg_advisory_xact_lock(%d);
		CREATE EXTENSION IF NOT EXISTS vector SCHEMA public;
		COMMIT;`, extensionLockID))
}

func createSchema(ctx context.Context, databaseURL, schema string) error {
	return execOnce(ctx, databaseURL, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
}

func dropSchema(ctx context.Context, databaseURL, schema string) error {
	return execOnce(ctx, databaseURL, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
}

// execOnce opens a single connection, runs one statement and closes it.
func execOnce(ctx context.Context, databaseURL, sql string) (err error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connecting: %w", err)
	}
	defer func() {
		err = errors.Join(err, conn.Close(ctx))
	}()
	if _, err := conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("running %q: %w", sql, err)
	}
	return nil
}

// withSearchPath adds search_path=<schema>,public to a postgres:// URL. pgx
// sends unknown URL parameters to the server as session settings, so every
// connection from the pool works inside the schema and still sees shared
// extension types such as pgvector's "vector" in public.
func withSearchPath(databaseURL, schema string) (string, error) {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return "", fmt.Errorf("parsing URL: %w", err)
	}
	q := u.Query()
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// migrateUp applies every migration in the repository's migrations folder.
func migrateUp(databaseURL string) (err error) {
	m, err := migrate.New("file://"+migrationsDir(), pgx5URL(databaseURL))
	if err != nil {
		return fmt.Errorf("opening migrations: %w", err)
	}
	defer func() {
		srcErr, dbErr := m.Close()
		err = errors.Join(err, srcErr, dbErr)
	}()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrating up: %w", err)
	}
	return nil
}

// migrationsDir finds <repo>/migrations from this source file's location,
// so it works no matter which package's tests are running.
func migrationsDir() string {
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "migrations")
}

// pgx5URL switches a postgres:// URL to golang-migrate's pgx5:// scheme.
func pgx5URL(databaseURL string) string {
	for _, prefix := range []string{"postgres://", "postgresql://"} {
		if rest, ok := strings.CutPrefix(databaseURL, prefix); ok {
			return "pgx5://" + rest
		}
	}
	return databaseURL
}
