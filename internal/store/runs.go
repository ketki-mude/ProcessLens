package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ketki-mude/processlens/internal/discovery"
)

// RunStatus is the state of a discovery run.
type RunStatus string

// Run statuses. A run moves queued → running → succeeded or failed.
const (
	RunQueued    RunStatus = "queued"
	RunRunning   RunStatus = "running"
	RunSucceeded RunStatus = "succeeded"
	RunFailed    RunStatus = "failed"
)

// Done reports whether the run has finished, successfully or not.
func (s RunStatus) Done() bool {
	return s == RunSucceeded || s == RunFailed
}

// Run is one discovery run over an event log.
type Run struct {
	ID         int64      `json:"id" db:"id"`
	LogID      int64      `json:"log_id" db:"log_id"`
	Status     RunStatus  `json:"status" db:"status"`
	Error      string     `json:"error,omitempty" db:"error"`
	CaseCount  int64      `json:"case_count" db:"case_count"`
	EventCount int64      `json:"event_count" db:"event_count"`
	StartedAt  time.Time  `json:"started_at" db:"started_at"`
	FinishedAt *time.Time `json:"finished_at" db:"finished_at"` // nil until the run is done
}

const runColumns = `id, log_id, status, error, case_count, event_count, started_at, finished_at`

// CreateRun records a new queued run for a log, or returns ErrNotFound.
func (s *Store) CreateRun(ctx context.Context, logID int64) (Run, error) {
	rows, err := s.pool.Query(ctx,
		`INSERT INTO discovery_runs (log_id) VALUES ($1) RETURNING `+runColumns, logID)
	if err != nil {
		return Run{}, fmt.Errorf("inserting run for log %d: %w", logID, err)
	}
	run, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Run])
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgForeignKeyViolation {
			return Run{}, ErrNotFound
		}
		return Run{}, fmt.Errorf("inserting run for log %d: %w", logID, err)
	}
	return run.inUTC(), nil
}

// GetRun returns one run, or ErrNotFound.
func (s *Store) GetRun(ctx context.Context, id int64) (Run, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM discovery_runs WHERE id = $1`, id)
	if err != nil {
		return Run{}, fmt.Errorf("querying run %d: %w", id, err)
	}
	run, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, fmt.Errorf("reading run %d: %w", id, err)
	}
	return run.inUTC(), nil
}

// MarkRunRunning moves a queued run to running.
func (s *Store) MarkRunRunning(ctx context.Context, id int64) error {
	return s.updateRun(ctx, id,
		`UPDATE discovery_runs SET status = 'running' WHERE id = $1 AND status = 'queued'`)
}

// MarkRunFailed records why a run failed. A run that already finished is
// left as it is.
func (s *Store) MarkRunFailed(ctx context.Context, id int64, reason string) error {
	return s.updateRun(ctx, id, `
		UPDATE discovery_runs SET status = 'failed', error = $2, finished_at = now()
		WHERE id = $1 AND status IN ('queued', 'running')`, reason)
}

// updateRun runs an UPDATE on one run and reports ErrNotFound if no row
// matched (the run doesn't exist or isn't in the expected state).
func (s *Store) updateRun(ctx context.Context, id int64, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, append([]any{id}, args...)...)
	if err != nil {
		return fmt.Errorf("updating run %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FailStaleRuns marks runs left queued or running (for example after a
// crash) as failed, and returns how many there were. Call it at startup,
// before any new run begins.
func (s *Store) FailStaleRuns(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE discovery_runs
		SET status = 'failed', error = 'interrupted: the server stopped before the run finished', finished_at = now()
		WHERE status IN ('queued', 'running')`)
	if err != nil {
		return 0, fmt.Errorf("failing stale runs: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SaveRunResult stores every part of a result and marks the run succeeded,
// all in one transaction: readers see either the complete result or none.
func (s *Store) SaveRunResult(ctx context.Context, runID int64, r discovery.Result) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := copyRows(ctx, tx, "dfg_edges",
			[]string{"run_id", "position", "from_activity", "to_activity", "count", "avg_seconds", "median_seconds"},
			r.Edges, func(i int, e discovery.Edge) []any {
				return []any{runID, i + 1, e.From, e.To, e.Count, e.AvgSeconds, e.MedianSeconds}
			}); err != nil {
			return err
		}
		if err := copyRows(ctx, tx, "variants",
			[]string{"run_id", "position", "variant_hash", "activities", "case_count", "share"},
			r.Variants, func(i int, v discovery.Variant) []any {
				return []any{runID, i + 1, v.Hash, v.Activities, v.Cases, v.Share}
			}); err != nil {
			return err
		}
		if err := copyRows(ctx, tx, "step_stats",
			[]string{"run_id", "position", "activity", "occurrences", "cases", "repeat_occurrences",
				"rework_rate", "avg_wait_seconds", "p90_wait_seconds", "wait_by_weekday"},
			r.Steps, func(i int, st discovery.StepStat) []any {
				return []any{runID, i + 1, st.Activity, st.Occurrences, st.Cases, st.RepeatOccurrences,
					st.ReworkRate, st.AvgWaitSeconds, st.P90WaitSeconds, st.WaitByWeekday}
			}); err != nil {
			return err
		}
		if err := copyRows(ctx, tx, "findings",
			[]string{"run_id", "position", "kind", "description", "affected_cases", "applicable_cases", "share", "sample_case_ids"},
			r.Findings, func(i int, f discovery.Finding) []any {
				return []any{runID, i + 1, f.Kind, f.Description, f.AffectedCases, f.ApplicableCases, f.Share, f.SampleCaseIDs}
			}); err != nil {
			return err
		}
		if err := copyRows(ctx, tx, "attribute_patterns",
			[]string{"run_id", "position", "attribute", "activity", "buckets"},
			r.Patterns, func(i int, p discovery.PatternResult) []any {
				return []any{runID, i + 1, p.Attribute, p.Activity, p.Buckets}
			}); err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `
			UPDATE discovery_runs
			SET status = 'succeeded', error = '', finished_at = now(), case_count = $2, event_count = $3
			WHERE id = $1 AND status = 'running'`, runID, r.Cases, r.Events)
		if err != nil {
			return fmt.Errorf("marking run succeeded: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("run %d is not running: %w", runID, ErrNotFound)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("saving results of run %d: %w", runID, err)
	}
	return nil
}

// copyRows bulk-inserts items into table with COPY. It is generic over the
// item type, so one helper serves all five result tables.
func copyRows[T any](ctx context.Context, tx pgx.Tx, table string, columns []string, items []T, row func(i int, item T) []any) error {
	source := pgx.CopyFromSlice(len(items), func(i int) ([]any, error) {
		return row(i, items[i]), nil
	})
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{table}, columns, source); err != nil {
		return fmt.Errorf("copying into %s: %w", table, err)
	}
	return nil
}

// RunEdges returns a run's directly-follows edges in engine order.
func (s *Store) RunEdges(ctx context.Context, runID int64) ([]discovery.Edge, error) {
	return queryAll(ctx, s, `
		SELECT from_activity, to_activity, count, avg_seconds, median_seconds
		FROM dfg_edges WHERE run_id = $1 ORDER BY position`, runID,
		func(row pgx.CollectableRow) (discovery.Edge, error) {
			var e discovery.Edge
			err := row.Scan(&e.From, &e.To, &e.Count, &e.AvgSeconds, &e.MedianSeconds)
			return e, err
		})
}

// RunVariants returns a run's variants, most common first.
func (s *Store) RunVariants(ctx context.Context, runID int64) ([]discovery.Variant, error) {
	return queryAll(ctx, s, `
		SELECT variant_hash, activities, case_count, share
		FROM variants WHERE run_id = $1 ORDER BY position`, runID,
		func(row pgx.CollectableRow) (discovery.Variant, error) {
			var v discovery.Variant
			err := row.Scan(&v.Hash, &v.Activities, &v.Cases, &v.Share)
			return v, err
		})
}

// RunSteps returns a run's step statistics in engine order.
func (s *Store) RunSteps(ctx context.Context, runID int64) ([]discovery.StepStat, error) {
	return queryAll(ctx, s, `
		SELECT activity, occurrences, cases, repeat_occurrences, rework_rate,
		       avg_wait_seconds, p90_wait_seconds, wait_by_weekday
		FROM step_stats WHERE run_id = $1 ORDER BY position`, runID,
		func(row pgx.CollectableRow) (discovery.StepStat, error) {
			var st discovery.StepStat
			err := row.Scan(&st.Activity, &st.Occurrences, &st.Cases, &st.RepeatOccurrences, &st.ReworkRate,
				&st.AvgWaitSeconds, &st.P90WaitSeconds, &st.WaitByWeekday)
			return st, err
		})
}

// RunFindings returns a run's conformance findings in config order.
func (s *Store) RunFindings(ctx context.Context, runID int64) ([]discovery.Finding, error) {
	return queryAll(ctx, s, `
		SELECT kind, description, affected_cases, applicable_cases, share, sample_case_ids
		FROM findings WHERE run_id = $1 ORDER BY position`, runID,
		func(row pgx.CollectableRow) (discovery.Finding, error) {
			var f discovery.Finding
			err := row.Scan(&f.Kind, &f.Description, &f.AffectedCases, &f.ApplicableCases, &f.Share, &f.SampleCaseIDs)
			return f, err
		})
}

// RunPatterns returns a run's attribute patterns in config order.
func (s *Store) RunPatterns(ctx context.Context, runID int64) ([]discovery.PatternResult, error) {
	return queryAll(ctx, s, `
		SELECT attribute, activity, buckets
		FROM attribute_patterns WHERE run_id = $1 ORDER BY position`, runID,
		func(row pgx.CollectableRow) (discovery.PatternResult, error) {
			var p discovery.PatternResult
			err := row.Scan(&p.Attribute, &p.Activity, &p.Buckets)
			return p, err
		})
}

// queryAll runs a query and turns every row into a T. It always returns a
// non-nil slice, so empty results encode as [] in JSON.
func queryAll[T any](ctx context.Context, s *Store, sql string, runID int64, scan pgx.RowToFunc[T]) ([]T, error) {
	rows, err := s.pool.Query(ctx, sql, runID)
	if err != nil {
		return nil, fmt.Errorf("querying results of run %d: %w", runID, err)
	}
	items, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, fmt.Errorf("reading results of run %d: %w", runID, err)
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}

// inUTC converts the run's timestamps to UTC (pgx returns local time).
func (r Run) inUTC() Run {
	r.StartedAt = r.StartedAt.UTC()
	if r.FinishedAt != nil {
		finished := r.FinishedAt.UTC()
		r.FinishedAt = &finished
	}
	return r
}
