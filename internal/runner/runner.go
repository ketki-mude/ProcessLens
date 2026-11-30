// Package runner runs discovery in the background and reports progress.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/store"
)

// Store is the storage the runner needs. *store.Store satisfies it.
type Store interface {
	Events(ctx context.Context, logID int64) ([]eventlog.Event, error)
	MarkRunRunning(ctx context.Context, runID int64) error
	SaveRunResult(ctx context.Context, runID int64, r discovery.Result) error
	MarkRunFailed(ctx context.Context, runID int64, reason string) error
}

// Publisher receives progress updates. *Broker satisfies it.
type Publisher interface {
	Publish(p Progress)
}

// failTimeout bounds recording a failure, which must happen even when the
// run's own context has been cancelled.
const failTimeout = 5 * time.Second

// AfterSuccess is called after a run's results are saved, for follow-up
// work such as queueing the spec. Its error is logged; the run stays
// succeeded.
type AfterSuccess func(ctx context.Context, runID int64) error

// Runner executes discovery runs in background goroutines, at most
// maxConcurrent at a time.
type Runner struct {
	store        Store
	progress     Publisher
	cfg          discovery.Config
	logger       *slog.Logger
	afterSuccess AfterSuccess // may be nil

	// lifetime is cancelled by Shutdown. Go usually advises against storing
	// a context in a struct, but this one is the runner's own lifetime, not
	// a request's, and every run derives from it.
	lifetime context.Context
	stop     context.CancelFunc

	slots chan struct{} // a buffered channel used as a counting semaphore
	wg    sync.WaitGroup
}

// New returns a Runner that analyzes logs with cfg. afterSuccess may be nil.
func New(st Store, progress Publisher, cfg discovery.Config, logger *slog.Logger, maxConcurrent int, afterSuccess AfterSuccess) *Runner {
	lifetime, stop := context.WithCancel(context.Background())
	return &Runner{
		store:        st,
		progress:     progress,
		cfg:          cfg,
		logger:       logger,
		afterSuccess: afterSuccess,
		lifetime:     lifetime,
		stop:         stop,
		slots:        make(chan struct{}, max(maxConcurrent, 1)),
	}
}

// Start runs discovery for an already-created (queued) run in the
// background and returns immediately.
func (r *Runner) Start(runID, logID int64) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.execute(runID, logID)
	}()
}

// Shutdown cancels runs in progress and waits until each has recorded its
// outcome, or until ctx ends.
func (r *Runner) Shutdown(ctx context.Context) error {
	r.stop()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for discovery runs to stop: %w", ctx.Err())
	}
}

// execute waits for a free slot, runs discovery and records the outcome.
func (r *Runner) execute(runID, logID int64) {
	// A bug in discovery must fail the run, not crash the whole server.
	defer func() {
		if p := recover(); p != nil {
			r.fail(runID, fmt.Errorf("internal error: %v", p))
		}
	}()

	select {
	case r.slots <- struct{}{}: // take a slot
		defer func() { <-r.slots }() // give it back
	case <-r.lifetime.Done():
		r.fail(runID, errors.New("the server shut down before the run started"))
		return
	}

	if err := r.analyze(r.lifetime, runID, logID); err != nil {
		r.fail(runID, err)
		return
	}
	r.publish(runID, store.RunSucceeded, "done", 100)
	r.logger.Info("discovery run succeeded", "run_id", runID, "log_id", logID)

	if r.afterSuccess != nil {
		if err := r.afterSuccess(r.lifetime, runID); err != nil {
			r.logger.Error("follow-up after discovery failed", "run_id", runID, "err", err)
		}
	}
}

func (r *Runner) analyze(ctx context.Context, runID, logID int64) error {
	if err := r.store.MarkRunRunning(ctx, runID); err != nil {
		return fmt.Errorf("starting run: %w", err)
	}
	r.publish(runID, store.RunRunning, "loading events", 10)

	events, err := r.store.Events(ctx, logID)
	if err != nil {
		return fmt.Errorf("loading events: %w", err)
	}
	r.publish(runID, store.RunRunning, fmt.Sprintf("analyzing %d events", len(events)), 40)

	result, err := discovery.Discover(events, r.cfg)
	if err != nil {
		return fmt.Errorf("analyzing events: %w", err)
	}
	r.publish(runID, store.RunRunning, "saving results", 80)

	if err := r.store.SaveRunResult(ctx, runID, result); err != nil {
		return fmt.Errorf("saving results: %w", err)
	}
	return nil
}

// fail records a failed run and tells watchers. It uses a fresh context
// because the run's context may already be cancelled (during shutdown), and
// the failure still has to be saved.
func (r *Runner) fail(runID int64, cause error) {
	r.logger.Error("discovery run failed", "run_id", runID, "err", cause)

	ctx, cancel := context.WithTimeout(context.Background(), failTimeout)
	defer cancel()
	if err := r.store.MarkRunFailed(ctx, runID, cause.Error()); err != nil {
		r.logger.Error("recording failed run", "run_id", runID, "err", err)
	}

	r.progress.Publish(Progress{RunID: runID, Status: store.RunFailed, Stage: "failed", Percent: 100, Error: cause.Error()})
}

func (r *Runner) publish(runID int64, status store.RunStatus, stage string, percent int) {
	r.progress.Publish(Progress{RunID: runID, Status: status, Stage: stage, Percent: percent})
}
