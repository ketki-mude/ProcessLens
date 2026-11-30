// Package httpapi maps HTTP routes to handlers and holds shared HTTP helpers.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/store"
)

// LogStore is the event-log storage the handlers need. *store.Store
// satisfies it; unit tests use a fake.
type LogStore interface {
	CreateLog(ctx context.Context, name string) (store.EventLog, error)
	GetLog(ctx context.Context, id int64) (store.EventLog, error)
	ListLogs(ctx context.Context) ([]store.EventLog, error)
}

// Ingester validates and stores events. *ingest.Service satisfies it.
type Ingester interface {
	Ingest(ctx context.Context, logID int64, events []eventlog.Event) (int64, error)
}

// Server holds the dependencies HTTP handlers need, instead of globals.
type Server struct {
	logger   *slog.Logger
	logs     LogStore
	ingester Ingester
}

// NewServer returns a Server with its dependencies.
func NewServer(logger *slog.Logger, logs LogStore, ingester Ingester) *Server {
	return &Server{logger: logger, logs: logs, ingester: ingester}
}

// Handler returns the root http.Handler with every route registered.
// Patterns use the Go 1.22+ "METHOD /path/{param}" syntax: a request with
// the right path but the wrong method gets 405 Method Not Allowed.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	mux.HandleFunc("GET /api/logs", s.handle(s.listLogs))
	mux.HandleFunc("POST /api/logs", s.handle(s.createLog))
	mux.HandleFunc("GET /api/logs/{id}", s.handle(s.getLog))
	mux.HandleFunc("POST /api/logs/{id}/events", s.handle(s.ingestEvents))
	mux.HandleFunc("POST /api/logs/{id}/upload", s.handle(s.uploadCSV))
	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
