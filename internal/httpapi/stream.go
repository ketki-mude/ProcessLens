package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ketki-mude/processlens/internal/runner"
	"github.com/ketki-mude/processlens/internal/store"
)

// sseHeartbeat is how often an idle stream sends a comment line, so proxies
// and browsers don't close it as inactive.
const sseHeartbeat = 15 * time.Second

// streamRun handles GET /api/runs/{id}/stream: the run's progress as
// Server-Sent Events. The first event is the run's current state; the
// stream ends after the run succeeds or fails.
func (s *Server) streamRun(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}

	// Subscribe BEFORE reading the current state. Any update that happens
	// after the snapshot is then guaranteed to arrive on the channel; done
	// the other way round, a run finishing in between would be missed and
	// the client would wait forever.
	updates, unsubscribe := s.progress.Subscribe(id)
	defer unsubscribe()

	run, err := s.findRun(r)
	if err != nil {
		return err
	}

	rc := http.NewResponseController(w)
	// The server's WriteTimeout would cut long streams; lift it for this
	// response. (httptest recorders don't support deadlines; that's fine.)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("clearing write deadline: %w", err)
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // ask reverse proxies not to buffer the stream
	w.WriteHeader(http.StatusOK)

	// From here on the status line is sent, so errors can't become JSON
	// replies. A failed write means the client went away: just stop.
	send := func(p runner.Progress) bool {
		if err := writeEvent(w, rc, p); err != nil {
			s.logger.DebugContext(r.Context(), "progress stream closed by client", "run_id", id, "err", err)
			return false
		}
		return true
	}

	if !send(progressFromRun(run)) || run.Status.Done() {
		return nil
	}

	heartbeat := time.NewTicker(sseHeartbeat)
	defer heartbeat.Stop()

	for {
		select {
		case p, ok := <-updates:
			if !ok {
				// The run finished but its final update may have been dropped
				// (slow client), so report the final state from the database.
				final, err := s.runs.GetRun(r.Context(), id)
				if err != nil {
					s.logger.ErrorContext(r.Context(), "reading final run state", "run_id", id, "err", err)
					return nil
				}
				send(progressFromRun(final))
				return nil
			}
			if !send(p) || p.Status.Done() {
				return nil
			}

		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return nil
			}
			if err := rc.Flush(); err != nil {
				return nil
			}

		case <-r.Context().Done(): // the client disconnected
			return nil

		case <-s.streamsClosed: // the server is shutting down
			return nil
		}
	}
}

// writeEvent writes one SSE event and flushes it to the client right away.
func writeEvent(w io.Writer, rc *http.ResponseController, p runner.Progress) error {
	data, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encoding progress: %w", err)
	}
	if _, err := fmt.Fprintf(w, "event: progress\ndata: %s\n\n", data); err != nil {
		return fmt.Errorf("writing event: %w", err)
	}
	if err := rc.Flush(); err != nil {
		return fmt.Errorf("flushing event: %w", err)
	}
	return nil
}

// progressFromRun describes a stored run as a progress update.
func progressFromRun(run store.Run) runner.Progress {
	p := runner.Progress{RunID: run.ID, Status: run.Status, Error: run.Error}
	switch run.Status {
	case store.RunQueued:
		p.Stage = "waiting to start"
	case store.RunRunning:
		p.Stage = "running"
	case store.RunSucceeded:
		p.Stage, p.Percent = "done", 100
	case store.RunFailed:
		p.Stage, p.Percent = "failed", 100
	}
	return p
}
