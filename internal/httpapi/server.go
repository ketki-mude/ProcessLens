// Package httpapi maps HTTP routes to handlers and holds shared HTTP helpers.
package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// Server holds the dependencies HTTP handlers need. Later phases add the
// database store, job queue and agent here, instead of using globals.
type Server struct {
	logger *slog.Logger
}

// NewServer returns a Server that logs with logger.
func NewServer(logger *slog.Logger) *Server {
	return &Server{logger: logger}
}

// Handler returns the root http.Handler with every route registered.
// Patterns use the Go 1.22+ "METHOD /path" syntax: a request with the right
// path but the wrong method gets 405 Method Not Allowed automatically.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// writeJSON sends v as a JSON response with the given status code.
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// The status line is already sent, so the client can't be told. Log it.
		s.logger.Error("writing json response", "err", err)
	}
}
