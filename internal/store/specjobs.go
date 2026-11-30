package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SpecJob is the status of writing the spec for one discovery run.
type SpecJob struct {
	RunID     int64     `json:"run_id" db:"run_id"`
	Status    string    `json:"status" db:"status"` // queued, running, succeeded or failed
	Error     string    `json:"error,omitempty" db:"error"`
	SpecID    *int64    `json:"spec_id" db:"spec_id"`
	Attempts  int       `json:"attempts" db:"attempts"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// QueueSpecJob records that a spec job for runID was queued, resetting any
// earlier attempt.
func (s *Store) QueueSpecJob(ctx context.Context, runID int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO spec_jobs (run_id, status) VALUES ($1, 'queued')
		ON CONFLICT (run_id) DO UPDATE SET status = 'queued', error = '', updated_at = now()`, runID)
	if err != nil {
		return fmt.Errorf("queueing spec job for run %d: %w", runID, err)
	}
	return nil
}

// FailSpecJob marks a spec job as failed with a reason.
func (s *Store) FailSpecJob(ctx context.Context, runID int64, reason string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE spec_jobs SET status = 'failed', error = $2, updated_at = now() WHERE run_id = $1`, runID, reason)
	if err != nil {
		return fmt.Errorf("failing spec job for run %d: %w", runID, err)
	}
	return nil
}

// GetSpecJob returns the spec job of a run, or ErrNotFound.
func (s *Store) GetSpecJob(ctx context.Context, runID int64) (SpecJob, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT run_id, status, error, spec_id, attempts, updated_at FROM spec_jobs WHERE run_id = $1`, runID)
	if err != nil {
		return SpecJob{}, fmt.Errorf("querying spec job for run %d: %w", runID, err)
	}
	job, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[SpecJob])
	if errors.Is(err, pgx.ErrNoRows) {
		return SpecJob{}, ErrNotFound
	}
	if err != nil {
		return SpecJob{}, fmt.Errorf("reading spec job for run %d: %w", runID, err)
	}
	job.UpdatedAt = job.UpdatedAt.UTC()
	return job, nil
}
