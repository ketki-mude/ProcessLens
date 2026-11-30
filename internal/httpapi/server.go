// Package httpapi maps HTTP routes to handlers and holds shared HTTP helpers.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/runner"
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

// RunStore is the discovery-run storage the handlers need. *store.Store
// satisfies it.
type RunStore interface {
	CreateRun(ctx context.Context, logID int64) (store.Run, error)
	GetRun(ctx context.Context, id int64) (store.Run, error)
	LatestRun(ctx context.Context, logID int64) (store.Run, error)
	RunEdges(ctx context.Context, runID int64) ([]discovery.Edge, error)
	RunVariants(ctx context.Context, runID int64) ([]discovery.Variant, error)
	RunSteps(ctx context.Context, runID int64) ([]discovery.StepStat, error)
	RunFindings(ctx context.Context, runID int64) ([]discovery.Finding, error)
	RunPatterns(ctx context.Context, runID int64) ([]discovery.PatternResult, error)
}

// Discoverer starts discovery runs in the background. *runner.Runner
// satisfies it.
type Discoverer interface {
	Start(runID, logID int64)
}

// ProgressFeed lets stream handlers watch a run. *runner.Broker satisfies it.
type ProgressFeed interface {
	Subscribe(runID int64) (updates <-chan runner.Progress, unsubscribe func())
}

// Asker answers questions about a log. *agent.Agent satisfies it.
type Asker interface {
	Ask(ctx context.Context, q agent.Question) (agent.Answer, error)
}

// SpecRequester queues spec work for the Python worker. *jobs.Queue
// satisfies it.
type SpecRequester interface {
	RequestSpec(ctx context.Context, runID int64) error
	RequestEmbedding(ctx context.Context, specID int64) error
}

// SpecDocs reads specs and records people's decisions about them.
// *store.Store satisfies it.
type SpecDocs interface {
	LatestSucceededRun(ctx context.Context, logID int64) (store.Run, error)
	SpecVersions(ctx context.Context, runID int64) ([]store.Spec, error)
	SpecChunkCount(ctx context.Context, specID int64) (int, error)
	ProposalsForRun(ctx context.Context, runID int64) ([]store.Proposal, error)
	GetSpecJob(ctx context.Context, runID int64) (store.SpecJob, error)
	ApproveSpec(ctx context.Context, specID int64, actor string) (store.Spec, error)
	ApproveProposal(ctx context.Context, specID, proposalID int64, actor string) (store.Spec, error)
	RejectProposal(ctx context.Context, specID, proposalID int64, actor string) (store.Proposal, error)
}

// Deps are the Server's dependencies. A struct keeps NewServer readable as
// the list grows, and makes each dependency's role obvious at the call site.
type Deps struct {
	Logger     *slog.Logger
	Logs       LogStore
	Ingester   Ingester
	Runs       RunStore
	Discoverer Discoverer
	Progress   ProgressFeed
	// Agent may be left nil; POST /api/ask then replies 503. (Leave the
	// field unset rather than storing a nil *agent.Agent in it: an
	// interface holding a typed nil pointer is not equal to nil.)
	Agent Asker
	// SpecQueue may be left nil when Redis isn't configured; spec requests
	// then reply 503.
	SpecQueue SpecRequester
	// SpecDocs serves the Spec page. If nil, spec endpoints reply 503.
	SpecDocs SpecDocs
}

// Server holds the dependencies HTTP handlers need, instead of globals.
type Server struct {
	logger     *slog.Logger
	logs       LogStore
	ingester   Ingester
	runs       RunStore
	discoverer Discoverer
	progress   ProgressFeed
	agent      Asker
	specQueue  SpecRequester
	specDocs   SpecDocs

	streamsClosed chan struct{} // closed by CloseStreams
	closeOnce     sync.Once
}

// NewServer returns a Server with its dependencies.
func NewServer(d Deps) *Server {
	return &Server{
		logger:        d.Logger,
		logs:          d.Logs,
		ingester:      d.Ingester,
		runs:          d.Runs,
		discoverer:    d.Discoverer,
		progress:      d.Progress,
		agent:         d.Agent,
		specQueue:     d.SpecQueue,
		specDocs:      d.SpecDocs,
		streamsClosed: make(chan struct{}),
	}
}

// CloseStreams ends every open progress stream. http.Server.Shutdown waits
// for active requests, and streams would otherwise keep it waiting until its
// timeout, so register this with http.Server.RegisterOnShutdown.
func (s *Server) CloseStreams() {
	s.closeOnce.Do(func() { close(s.streamsClosed) })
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
	mux.HandleFunc("POST /api/logs/{id}/discover", s.handle(s.startDiscovery))
	mux.HandleFunc("GET /api/logs/{id}/pipeline", s.handle(s.getPipeline))
	mux.HandleFunc("GET /api/logs/{id}/pipeline/stream", s.handle(s.streamPipeline))
	mux.HandleFunc("GET /api/logs/{id}/spec", s.handle(s.getSpecView))
	mux.HandleFunc("POST /api/demo", s.handle(s.runDemo))

	mux.HandleFunc("POST /api/specs/{id}/approve", s.handle(s.approveSpec))
	mux.HandleFunc("POST /api/specs/{id}/proposals/{pid}/approve", s.handle(s.approveProposal))
	mux.HandleFunc("POST /api/specs/{id}/proposals/{pid}/reject", s.handle(s.rejectProposal))

	mux.HandleFunc("GET /api/runs/{id}", s.handle(s.getRun))
	mux.HandleFunc("GET /api/runs/{id}/stream", s.handle(s.streamRun))
	mux.HandleFunc("POST /api/runs/{id}/spec", s.handle(s.requestSpec))
	mux.HandleFunc("GET /api/runs/{id}/edges", s.handle(func(w http.ResponseWriter, r *http.Request) error {
		return serveResults(s, w, r, "edges", s.runs.RunEdges)
	}))
	mux.HandleFunc("GET /api/runs/{id}/variants", s.handle(func(w http.ResponseWriter, r *http.Request) error {
		return serveResults(s, w, r, "variants", s.runs.RunVariants)
	}))
	mux.HandleFunc("GET /api/runs/{id}/steps", s.handle(func(w http.ResponseWriter, r *http.Request) error {
		return serveResults(s, w, r, "steps", s.runs.RunSteps)
	}))
	mux.HandleFunc("GET /api/runs/{id}/findings", s.handle(func(w http.ResponseWriter, r *http.Request) error {
		return serveResults(s, w, r, "findings", s.runs.RunFindings)
	}))
	mux.HandleFunc("GET /api/runs/{id}/patterns", s.handle(func(w http.ResponseWriter, r *http.Request) error {
		return serveResults(s, w, r, "patterns", s.runs.RunPatterns)
	}))

	mux.HandleFunc("POST /api/ask", s.handle(s.ask))
	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
