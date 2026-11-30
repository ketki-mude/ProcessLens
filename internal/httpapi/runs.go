package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/store"
)

// startDiscovery handles POST /api/logs/{id}/discover. It records a queued
// run, starts it in the background and replies 202 Accepted right away;
// clients follow progress at /api/runs/{id}/stream.
func (s *Server) startDiscovery(w http.ResponseWriter, r *http.Request) error {
	logID, err := pathID(r)
	if err != nil {
		return err
	}

	l, err := s.logs.GetLog(r.Context(), logID)
	if errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "event log %d not found", logID)
	}
	if err != nil {
		return fmt.Errorf("getting event log %d: %w", logID, err)
	}
	if l.EventCount == 0 {
		return errorf(http.StatusConflict, "event log %d has no events yet; upload events before running discovery", logID)
	}

	run, err := s.runs.CreateRun(r.Context(), logID)
	if errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "event log %d not found", logID)
	}
	if err != nil {
		return fmt.Errorf("creating run for log %d: %w", logID, err)
	}

	s.discoverer.Start(run.ID, logID)

	w.Header().Set("Location", fmt.Sprintf("/api/runs/%d", run.ID))
	s.writeJSON(w, http.StatusAccepted, run)
	return nil
}

// getRun handles GET /api/runs/{id}.
func (s *Server) getRun(w http.ResponseWriter, r *http.Request) error {
	run, err := s.findRun(r)
	if err != nil {
		return err
	}
	s.writeJSON(w, http.StatusOK, run)
	return nil
}

// requestSpec handles POST /api/runs/{id}/spec: it (re)queues writing the
// spec for a succeeded run. Discovery queues it automatically, so this is
// for retries.
func (s *Server) requestSpec(w http.ResponseWriter, r *http.Request) error {
	run, err := s.findRun(r)
	if err != nil {
		return err
	}
	if run.Status != store.RunSucceeded {
		return errorf(http.StatusConflict, "run %d has status %q; a spec can only be written for a succeeded run", run.ID, run.Status)
	}
	if s.specQueue == nil {
		return errorf(http.StatusServiceUnavailable, "spec writing is not configured on this server (set REDIS_URL)")
	}
	if err := s.specQueue.RequestSpec(r.Context(), run.ID); err != nil {
		return fmt.Errorf("queueing spec for run %d: %w", run.ID, err)
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{"run_id": run.ID, "status": "queued"})
	return nil
}

// findRun loads the run named by the {id} path value.
func (s *Server) findRun(r *http.Request) (store.Run, error) {
	id, err := pathID(r)
	if err != nil {
		return store.Run{}, err
	}
	run, err := s.runs.GetRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Run{}, errorf(http.StatusNotFound, "run %d not found", id)
	}
	if err != nil {
		return store.Run{}, fmt.Errorf("getting run %d: %w", id, err)
	}
	return run, nil
}

// serveResults handles the results endpoints. Every reply has the same
// shape: {"run_id": 3, "<key>": [...], "definitions": {...}}. The
// definitions travel with the numbers so clients (and the agent) can say
// what each one measures.
//
// It is a function rather than a method because Go methods can't have type
// parameters.
func serveResults[T any](s *Server, w http.ResponseWriter, r *http.Request, key string,
	load func(ctx context.Context, runID int64) ([]T, error),
) error {
	run, err := s.findRun(r)
	if err != nil {
		return err
	}
	if run.Status != store.RunSucceeded {
		return errorf(http.StatusConflict, "run %d has status %q; results are only available for succeeded runs", run.ID, run.Status)
	}

	items, err := load(r.Context(), run.ID)
	if err != nil {
		return fmt.Errorf("loading %s of run %d: %w", key, run.ID, err)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"run_id":      run.ID,
		key:           items,
		"definitions": discovery.StatDefinitions(),
	})
	return nil
}
