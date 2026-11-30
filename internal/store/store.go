// Package store reads and writes ProcessLens data in PostgreSQL.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// ErrNotFound means the requested row does not exist. Callers check it
// with errors.Is. (Sentinel errors like this and io.EOF are the accepted
// exception to "no global variables": they are never modified.)
var ErrNotFound = errors.New("not found")

// pgForeignKeyViolation is PostgreSQL's error code for a foreign key violation.
const pgForeignKeyViolation = "23503"

// Store runs queries against a PostgreSQL connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a Store that uses pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// EventLog is an uploaded event log with its event and case counts.
type EventLog struct {
	ID         int64     `json:"id" db:"id"`
	Name       string    `json:"name" db:"name"`
	CreatedAt  time.Time `json:"created_at" db:"created_at"`
	EventCount int64     `json:"event_count" db:"event_count"`
	CaseCount  int64     `json:"case_count" db:"case_count"`
}

// selectLogs selects logs with their counts; callers add WHERE/GROUP BY.
const selectLogs = `
	SELECT l.id, l.name, l.created_at,
	       count(e.id)               AS event_count,
	       count(DISTINCT e.case_id) AS case_count
	FROM event_logs l
	LEFT JOIN events e ON e.log_id = l.id`

// CreateLog inserts a new, empty event log.
func (s *Store) CreateLog(ctx context.Context, name string) (EventLog, error) {
	var l EventLog
	err := s.pool.QueryRow(ctx,
		`INSERT INTO event_logs (name) VALUES ($1) RETURNING id, name, created_at`,
		name,
	).Scan(&l.ID, &l.Name, &l.CreatedAt)
	if err != nil {
		return EventLog{}, fmt.Errorf("inserting event log: %w", err)
	}
	l.CreatedAt = l.CreatedAt.UTC()
	return l, nil
}

// GetLog returns one event log, or ErrNotFound.
func (s *Store) GetLog(ctx context.Context, id int64) (EventLog, error) {
	rows, err := s.pool.Query(ctx, selectLogs+` WHERE l.id = $1 GROUP BY l.id`, id)
	if err != nil {
		return EventLog{}, fmt.Errorf("querying event log %d: %w", id, err)
	}
	l, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[EventLog])
	if errors.Is(err, pgx.ErrNoRows) {
		return EventLog{}, ErrNotFound
	}
	if err != nil {
		return EventLog{}, fmt.Errorf("reading event log %d: %w", id, err)
	}
	l.CreatedAt = l.CreatedAt.UTC()
	return l, nil
}

// ListLogs returns all event logs, newest first.
func (s *Store) ListLogs(ctx context.Context) ([]EventLog, error) {
	rows, err := s.pool.Query(ctx, selectLogs+` GROUP BY l.id ORDER BY l.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("querying event logs: %w", err)
	}
	logs, err := pgx.CollectRows(rows, pgx.RowToStructByName[EventLog])
	if err != nil {
		return nil, fmt.Errorf("reading event logs: %w", err)
	}
	for i := range logs {
		logs[i].CreatedAt = logs[i].CreatedAt.UTC()
	}
	return logs, nil
}

// InsertEvents adds events to a log using PostgreSQL's COPY protocol, the
// fastest way to bulk-load rows. COPY is one statement, so either every
// event is stored or none is. Returns ErrNotFound if the log doesn't exist.
func (s *Store) InsertEvents(ctx context.Context, logID int64, events []eventlog.Event) (int64, error) {
	columns := []string{"log_id", "case_id", "activity", "ts", "resource", "attributes"}
	source := pgx.CopyFromSlice(len(events), func(i int) ([]any, error) {
		e := events[i]
		attrs := e.Attributes
		if attrs == nil {
			attrs = map[string]string{} // store {} rather than JSON null
		}
		return []any{logID, e.CaseID, e.Activity, e.Timestamp, e.Resource, attrs}, nil
	})

	n, err := s.pool.CopyFrom(ctx, pgx.Identifier{"events"}, columns, source)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgForeignKeyViolation {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("copying %d events into log %d: %w", len(events), logID, err)
	}
	return n, nil
}

// Events returns all events of a log, ordered by case and then time.
func (s *Store) Events(ctx context.Context, logID int64) ([]eventlog.Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT case_id, activity, ts, resource, attributes
		FROM events
		WHERE log_id = $1
		ORDER BY case_id, ts, id`, logID)
	if err != nil {
		return nil, fmt.Errorf("querying events of log %d: %w", logID, err)
	}

	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventlog.Event, error) {
		var e eventlog.Event
		if err := row.Scan(&e.CaseID, &e.Activity, &e.Timestamp, &e.Resource, &e.Attributes); err != nil {
			return eventlog.Event{}, err
		}
		e.Timestamp = e.Timestamp.UTC() // pgx returns timestamptz in the local zone
		return e, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading events of log %d: %w", logID, err)
	}
	return events, nil
}
