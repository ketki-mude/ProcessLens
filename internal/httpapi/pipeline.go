package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/ketki-mude/processlens/internal/store"
)

// pipelinePoll is how often the pipeline stream re-reads the state. The
// spec stage is updated by the Python worker in the database, so polling
// is the simplest way to see its changes.
const pipelinePoll = time.Second

// Stage statuses shown in the UI's pipeline bar.
const (
	stageWaiting = "waiting"
	stageRunning = "running"
	stageDone    = "done"
	stageFailed  = "failed"
)

// PipelineStage is one step of the pipeline bar.
type PipelineStage struct {
	Key    string `json:"key"` // ingest, discovery, spec or agent
	Label  string `json:"label"`
	Status string `json:"status"` // waiting, running, done or failed
	Detail string `json:"detail"` // key numbers or what is happening
}

// Pipeline is the state of one log's journey from events to a ready agent.
type Pipeline struct {
	LogID   int64           `json:"log_id"`
	LogName string          `json:"log_name"`
	RunID   *int64          `json:"run_id"`  // latest discovery run, if any
	SpecID  *int64          `json:"spec_id"` // latest spec version, if any
	Stages  []PipelineStage `json:"stages"`
}

// getPipeline handles GET /api/logs/{id}/pipeline.
func (s *Server) getPipeline(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	p, err := s.pipeline(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, http.StatusOK, p)
	return nil
}

// streamPipeline handles GET /api/logs/{id}/pipeline/stream: the pipeline
// as Server-Sent Events, sent whenever it changes.
func (s *Server) streamPipeline(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	first, err := s.pipeline(r.Context(), id)
	if err != nil {
		return err // 404 or 500 as JSON, before the stream starts
	}

	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("clearing write deadline: %w", err)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	poll := time.NewTicker(pipelinePoll)
	defer poll.Stop()
	heartbeat := time.NewTicker(sseHeartbeat)
	defer heartbeat.Stop()

	var last []byte
	current := first
	for {
		data, err := json.Marshal(current)
		if err != nil {
			s.logger.ErrorContext(r.Context(), "encoding pipeline", "err", err)
			return nil
		}
		if !bytes.Equal(data, last) {
			if _, err := fmt.Fprintf(w, "event: pipeline\ndata: %s\n\n", data); err != nil {
				return nil // the client went away
			}
			if err := rc.Flush(); err != nil {
				return nil
			}
			last = data
		}

		select {
		case <-poll.C:
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return nil
			}
			if err := rc.Flush(); err != nil {
				return nil
			}
			continue
		case <-r.Context().Done():
			return nil
		case <-s.streamsClosed:
			return nil
		}

		if current, err = s.pipeline(r.Context(), id); err != nil {
			s.logger.ErrorContext(r.Context(), "reading pipeline", "log_id", id, "err", err)
			return nil
		}
	}
}

// pipeline works out the four stages from what is stored.
func (s *Server) pipeline(ctx context.Context, logID int64) (Pipeline, error) {
	l, err := s.logs.GetLog(ctx, logID)
	if errors.Is(err, store.ErrNotFound) {
		return Pipeline{}, errorf(http.StatusNotFound, "event log %d not found", logID)
	}
	if err != nil {
		return Pipeline{}, fmt.Errorf("getting event log %d: %w", logID, err)
	}
	p := Pipeline{LogID: l.ID, LogName: l.Name}

	ingest := PipelineStage{Key: "ingest", Label: "Events ingested", Status: stageWaiting, Detail: "no events yet"}
	if l.EventCount > 0 {
		ingest.Status = stageDone
		ingest.Detail = fmt.Sprintf("%s cases · %s events", thousands(l.CaseCount), thousands(l.EventCount))
	}

	disc := PipelineStage{Key: "discovery", Label: "Process discovered", Status: stageWaiting, Detail: "not started"}
	var succeeded *store.Run
	run, err := s.runs.LatestRun(ctx, logID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return Pipeline{}, fmt.Errorf("getting latest run of log %d: %w", logID, err)
	default:
		p.RunID = &run.ID
		switch run.Status {
		case store.RunQueued:
			disc.Status, disc.Detail = stageRunning, "waiting to start"
		case store.RunRunning:
			disc.Status, disc.Detail = stageRunning, "analyzing events"
		case store.RunFailed:
			disc.Status, disc.Detail = stageFailed, run.Error
		case store.RunSucceeded:
			succeeded = &run
			if disc.Detail, err = s.discoveryDetail(ctx, run.ID); err != nil {
				return Pipeline{}, err
			}
			disc.Status = stageDone
		}
	}

	spec, approved, err := s.specStage(ctx, succeeded, &p)
	if err != nil {
		return Pipeline{}, err
	}

	agentStage := PipelineStage{Key: "agent", Label: "Agent ready", Status: stageWaiting, Detail: "needs discovery results"}
	switch {
	case s.agent == nil:
		agentStage.Status, agentStage.Detail = stageFailed, "not configured (set GEMINI_API_KEY)"
	case succeeded != nil && approved:
		agentStage.Status, agentStage.Detail = stageDone, "6 tools · spec search on"
	case succeeded != nil:
		agentStage.Status, agentStage.Detail = stageDone, "6 tools · spec search after approval"
	}

	p.Stages = []PipelineStage{ingest, disc, spec, agentStage}
	return p, nil
}

func (s *Server) discoveryDetail(ctx context.Context, runID int64) (string, error) {
	variants, err := s.runs.RunVariants(ctx, runID)
	if err != nil {
		return "", fmt.Errorf("loading variants of run %d: %w", runID, err)
	}
	findings, err := s.runs.RunFindings(ctx, runID)
	if err != nil {
		return "", fmt.Errorf("loading findings of run %d: %w", runID, err)
	}
	issues := 0
	for _, f := range findings {
		if f.AffectedCases > 0 {
			issues++
		}
	}
	return fmt.Sprintf("%d variants · %d compliance findings", len(variants), issues), nil
}

// specStage reports the spec job of the latest succeeded run, and whether
// an approved spec version exists (which turns on spec search).
func (s *Server) specStage(ctx context.Context, run *store.Run, p *Pipeline) (PipelineStage, bool, error) {
	stage := PipelineStage{Key: "spec", Label: "Spec written", Status: stageWaiting, Detail: "waiting for discovery"}
	switch {
	case s.specDocs == nil || s.specQueue == nil:
		stage.Detail = "not configured (needs Redis and the worker)"
		return stage, false, nil
	case run == nil:
		return stage, false, nil
	}

	versions, err := s.specDocs.SpecVersions(ctx, run.ID)
	if err != nil {
		return stage, false, fmt.Errorf("loading specs of run %d: %w", run.ID, err)
	}
	approved := false
	for _, v := range versions {
		if v.Status == store.SpecApproved {
			approved = true
		}
	}

	job, err := s.specDocs.GetSpecJob(ctx, run.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		stage.Detail = "not queued"
	case err != nil:
		return stage, false, fmt.Errorf("loading spec job of run %d: %w", run.ID, err)
	case job.Status == "queued":
		stage.Status, stage.Detail = stageRunning, "queued for the worker"
	case job.Status == "running":
		stage.Status, stage.Detail = stageRunning, "writing with Gemini"
	case job.Status == "failed":
		stage.Status, stage.Detail = stageFailed, job.Error
	}

	if len(versions) > 0 && (err != nil || job.Status == "succeeded") {
		latest := versions[0]
		p.SpecID = &latest.ID
		chunks, err := s.specDocs.SpecChunkCount(ctx, latest.ID)
		if err != nil {
			return stage, false, fmt.Errorf("counting chunks of spec %d: %w", latest.ID, err)
		}
		stage.Status = stageDone
		stage.Detail = fmt.Sprintf("v%d %s · %d passages", latest.Version, latest.Status, chunks)
	}
	return stage, approved, nil
}

// thousands formats 13699 as "13,699".
func thousands(n int64) string {
	digits := strconv.FormatInt(n, 10)
	var b bytes.Buffer
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return b.String()
}
