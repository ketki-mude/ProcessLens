package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/store"
)

// Request limits.
const (
	maxSmallBody  = 1 << 20  // 1 MiB: create-log requests
	maxEventsBody = 16 << 20 // 16 MiB: JSON event batches
	maxCSVBody    = 32 << 20 // 32 MiB: CSV uploads
	maxLogNameLen = 200      // characters
)

type createLogRequest struct {
	Name string `json:"name"`
}

type listLogsResponse struct {
	Logs []store.EventLog `json:"logs"`
}

type ingestEventsRequest struct {
	Events []eventlog.Event `json:"events"`
}

type ingestResponse struct {
	LogID    int64 `json:"log_id"`
	Inserted int64 `json:"inserted"`
}

// createLog handles POST /api/logs.
func (s *Server) createLog(w http.ResponseWriter, r *http.Request) error {
	var req createLogRequest
	if err := decodeJSON(w, r, maxSmallBody, &req); err != nil {
		return err
	}

	name := strings.TrimSpace(req.Name)
	switch {
	case name == "":
		return errorf(http.StatusBadRequest, "name is required")
	case utf8.RuneCountInString(name) > maxLogNameLen:
		return errorf(http.StatusBadRequest, "name must be at most %d characters", maxLogNameLen)
	case strings.ContainsRune(name, 0):
		return errorf(http.StatusBadRequest, "name must not contain NUL characters")
	}

	l, err := s.logs.CreateLog(r.Context(), name)
	if err != nil {
		return fmt.Errorf("creating event log: %w", err)
	}
	s.writeJSON(w, http.StatusCreated, l)
	return nil
}

// listLogs handles GET /api/logs.
func (s *Server) listLogs(w http.ResponseWriter, r *http.Request) error {
	logs, err := s.logs.ListLogs(r.Context())
	if err != nil {
		return fmt.Errorf("listing event logs: %w", err)
	}
	if logs == nil {
		logs = []store.EventLog{} // encode as [] rather than null
	}
	s.writeJSON(w, http.StatusOK, listLogsResponse{Logs: logs})
	return nil
}

// getLog handles GET /api/logs/{id}.
func (s *Server) getLog(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}

	l, err := s.logs.GetLog(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "event log %d not found", id)
	}
	if err != nil {
		return fmt.Errorf("getting event log %d: %w", id, err)
	}
	s.writeJSON(w, http.StatusOK, l)
	return nil
}

// ingestEvents handles POST /api/logs/{id}/events with a JSON batch.
func (s *Server) ingestEvents(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}

	var req ingestEventsRequest
	if err := decodeJSON(w, r, maxEventsBody, &req); err != nil {
		return err
	}
	return s.ingest(w, r, id, req.Events)
}

// uploadCSV handles POST /api/logs/{id}/upload with a raw CSV body.
func (s *Server) uploadCSV(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := requireContentType(r, "text/csv"); err != nil {
		return err
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxCSVBody)
	events, err := eventlog.ReadCSV(r.Body)
	if err != nil {
		if tooLarge := tooLargeError(err); tooLarge != nil {
			return tooLarge
		}
		return errorf(http.StatusBadRequest, "invalid CSV: %v", err)
	}
	return s.ingest(w, r, id, events)
}

// ingest stores a parsed batch and maps the outcome to a response. JSON and
// CSV uploads share it, so both get the same validation and error replies.
func (s *Server) ingest(w http.ResponseWriter, r *http.Request, logID int64, events []eventlog.Event) error {
	n, err := s.ingester.Ingest(r.Context(), logID, events)

	var invalid *ingest.ValidationError
	switch {
	case errors.As(err, &invalid):
		return errorf(http.StatusBadRequest, "%s", invalid.Error())
	case errors.Is(err, store.ErrNotFound):
		return errorf(http.StatusNotFound, "event log %d not found", logID)
	case err != nil:
		return fmt.Errorf("ingesting events into log %d: %w", logID, err)
	}

	s.writeJSON(w, http.StatusCreated, ingestResponse{LogID: logID, Inserted: n})
	return nil
}
