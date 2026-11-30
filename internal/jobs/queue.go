// Package jobs puts work for the Python spec worker on a Redis stream.
package jobs

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// Stream and job names shared with the Python worker (worker/).
const (
	SpecStream    = "processlens:spec-jobs"
	TypeWriteSpec = "write_spec" // write spec v1 for a discovery run
	TypeEmbedSpec = "embed_spec" // chunk and embed an existing spec version
)

// SpecJobStore records spec job status. *store.Store satisfies it.
type SpecJobStore interface {
	QueueSpecJob(ctx context.Context, runID int64) error
	FailSpecJob(ctx context.Context, runID int64, reason string) error
}

// Queue adds jobs to the spec stream.
type Queue struct {
	rdb    *redis.Client
	store  SpecJobStore
	stream string
}

// NewQueue returns a Queue writing to stream (normally SpecStream).
func NewQueue(rdb *redis.Client, store SpecJobStore, stream string) *Queue {
	return &Queue{rdb: rdb, store: store, stream: stream}
}

// RequestSpec asks the worker to write the spec for a discovery run. The
// status row is written first, so the UI shows "queued" as soon as the job
// exists; if the stream write fails, the row is marked failed.
func (q *Queue) RequestSpec(ctx context.Context, runID int64) error {
	if err := q.store.QueueSpecJob(ctx, runID); err != nil {
		return err
	}
	if err := q.add(ctx, map[string]any{"type": TypeWriteSpec, "run_id": runID, "attempt": 1}); err != nil {
		if failErr := q.store.FailSpecJob(ctx, runID, "could not queue the job: "+err.Error()); failErr != nil {
			return fmt.Errorf("%w (and recording the failure: %w)", err, failErr)
		}
		return err
	}
	return nil
}

// RequestEmbedding asks the worker to chunk and embed one spec version
// (after a person creates a new version, for example by approving a
// proposal).
func (q *Queue) RequestEmbedding(ctx context.Context, specID int64) error {
	return q.add(ctx, map[string]any{"type": TypeEmbedSpec, "spec_id": specID, "attempt": 1})
}

func (q *Queue) add(ctx context.Context, values map[string]any) error {
	if err := q.rdb.XAdd(ctx, &redis.XAddArgs{Stream: q.stream, Values: values}).Err(); err != nil {
		return fmt.Errorf("adding %s job to %s: %w", values["type"], q.stream, err)
	}
	return nil
}
