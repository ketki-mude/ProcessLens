// Package dbtest gives integration tests a migrated PostgreSQL database.
//
// Tests share one database and never truncate it. Each test creates its own
// event log and only looks at rows for that log, so test packages can run
// in parallel without interfering with each other.
package dbtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	// Blank imports register the "pgx5" database driver and the "file"
	// migration source with golang-migrate (they run init functions).
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
)

// New connects to TEST_DATABASE_URL, applies all migrations and returns a
// pool that is closed when the test ends. If TEST_DATABASE_URL is not set,
// the test is skipped.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping integration test (run `make test`)")
	}

	if err := migrateUp(url); err != nil {
		t.Fatalf("applying migrations: %v", err)
	}

	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("pinging test database (is `make up` running and `make test-db` done?): %v", err)
	}
	return pool
}

// migrateUp applies every migration in the repository's migrations folder.
// golang-migrate takes a PostgreSQL advisory lock, so concurrent test
// packages can call this safely.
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
func pgx5URL(url string) string {
	for _, prefix := range []string{"postgres://", "postgresql://"} {
		if rest, ok := strings.CutPrefix(url, prefix); ok {
			return "pgx5://" + rest
		}
	}
	return url
}
