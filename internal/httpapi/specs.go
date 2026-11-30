package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/store"
)

// specView is everything the Spec page shows for one log.
type specView struct {
	RunID     *int64           `json:"run_id"`
	Spec      *store.Spec      `json:"spec"`     // the latest version, or null
	Versions  []store.Spec     `json:"versions"` // newest first
	Proposals []store.Proposal `json:"proposals"`
	Job       *store.SpecJob   `json:"job"` // spec writing status, or null
}

// getSpecView handles GET /api/logs/{id}/spec.
func (s *Server) getSpecView(w http.ResponseWriter, r *http.Request) error {
	logID, err := pathID(r)
	if err != nil {
		return err
	}
	if s.specDocs == nil {
		return errorf(http.StatusServiceUnavailable, "specs are not available on this server")
	}
	if _, err := s.logs.GetLog(r.Context(), logID); errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "event log %d not found", logID)
	} else if err != nil {
		return fmt.Errorf("getting event log %d: %w", logID, err)
	}

	view := specView{Versions: []store.Spec{}, Proposals: []store.Proposal{}}
	run, err := s.specDocs.LatestSucceededRun(r.Context(), logID)
	if errors.Is(err, store.ErrNotFound) {
		s.writeJSON(w, http.StatusOK, view) // no discovery yet, so no spec
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting latest run of log %d: %w", logID, err)
	}
	view.RunID = &run.ID

	if view.Versions, err = s.specDocs.SpecVersions(r.Context(), run.ID); err != nil {
		return fmt.Errorf("loading specs of run %d: %w", run.ID, err)
	}
	if len(view.Versions) > 0 {
		view.Spec = &view.Versions[0]
	}
	if view.Proposals, err = s.specDocs.ProposalsForRun(r.Context(), run.ID); err != nil {
		return fmt.Errorf("loading proposals of run %d: %w", run.ID, err)
	}
	job, err := s.specDocs.GetSpecJob(r.Context(), run.ID)
	switch {
	case err == nil:
		view.Job = &job
	case !errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("loading spec job of run %d: %w", run.ID, err)
	}

	s.writeJSON(w, http.StatusOK, view)
	return nil
}

// approveSpec handles POST /api/specs/{id}/approve: a person approves a
// draft version, which makes it searchable by the agent.
func (s *Server) approveSpec(w http.ResponseWriter, r *http.Request) error {
	specID, err := pathID(r)
	if err != nil {
		return err
	}
	actor, err := actorFrom(r)
	if err != nil {
		return err
	}
	if s.specDocs == nil {
		return errorf(http.StatusServiceUnavailable, "specs are not available on this server")
	}

	spec, err := s.specDocs.ApproveSpec(r.Context(), specID, actor)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errorf(http.StatusNotFound, "spec %d not found", specID)
	case errors.Is(err, store.ErrConflict):
		return errorf(http.StatusConflict, "spec %d is already approved", specID)
	case err != nil:
		return fmt.Errorf("approving spec %d: %w", specID, err)
	}
	s.writeJSON(w, http.StatusOK, spec)
	return nil
}

// approveProposal handles POST /api/specs/{id}/proposals/{pid}/approve.
// The proposal's section replacement becomes a new spec version, which is
// then queued for embedding.
func (s *Server) approveProposal(w http.ResponseWriter, r *http.Request) error {
	specID, proposalID, actor, err := s.proposalArgs(r)
	if err != nil {
		return err
	}

	created, err := s.specDocs.ApproveProposal(r.Context(), specID, proposalID, actor)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errorf(http.StatusNotFound, "proposal %d of spec %d not found", proposalID, specID)
	case errors.Is(err, store.ErrConflict):
		return errorf(http.StatusConflict, "proposal %d can't be approved: %v", proposalID, err)
	case err != nil:
		return fmt.Errorf("approving proposal %d: %w", proposalID, err)
	}

	if s.specQueue != nil {
		if err := s.specQueue.RequestEmbedding(r.Context(), created.ID); err != nil {
			// The new version is saved; it just isn't searchable yet.
			s.logger.ErrorContext(r.Context(), "queueing embedding for new spec version", "spec_id", created.ID, "err", err)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"spec": created})
	return nil
}

// rejectProposal handles POST /api/specs/{id}/proposals/{pid}/reject.
func (s *Server) rejectProposal(w http.ResponseWriter, r *http.Request) error {
	specID, proposalID, actor, err := s.proposalArgs(r)
	if err != nil {
		return err
	}

	p, err := s.specDocs.RejectProposal(r.Context(), specID, proposalID, actor)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errorf(http.StatusNotFound, "proposal %d of spec %d not found", proposalID, specID)
	case errors.Is(err, store.ErrConflict):
		return errorf(http.StatusConflict, "proposal %d was already decided", proposalID)
	case err != nil:
		return fmt.Errorf("rejecting proposal %d: %w", proposalID, err)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
	return nil
}

func (s *Server) proposalArgs(r *http.Request) (specID, proposalID int64, actor string, err error) {
	if specID, err = pathID(r); err != nil {
		return 0, 0, "", err
	}
	if proposalID, err = pathInt(r, "pid"); err != nil {
		return 0, 0, "", err
	}
	if actor, err = actorFrom(r); err != nil {
		return 0, 0, "", err
	}
	if s.specDocs == nil {
		return 0, 0, "", errorf(http.StatusServiceUnavailable, "specs are not available on this server")
	}
	return specID, proposalID, actor, nil
}

// runDemo handles POST /api/demo: it generates the synthetic invoice log
// (3,000 cases with known rules), ingests it, and starts discovery. The spec
// is queued automatically when discovery succeeds. The reply comes back
// before discovery finishes; the UI follows the pipeline stream.
func (s *Server) runDemo(w http.ResponseWriter, r *http.Request) error {
	cfg := generator.DefaultConfig()
	gen, err := generator.Generate(cfg)
	if err != nil {
		return fmt.Errorf("generating demo data: %w", err)
	}

	l, err := s.logs.CreateLog(r.Context(), fmt.Sprintf("Demo · %s invoices (seed %d)", thousands(int64(cfg.Cases)), cfg.Seed))
	if err != nil {
		return fmt.Errorf("creating demo log: %w", err)
	}
	inserted, err := s.ingester.Ingest(r.Context(), l.ID, gen.Events)
	if err != nil {
		return fmt.Errorf("ingesting demo events: %w", err)
	}
	run, err := s.runs.CreateRun(r.Context(), l.ID)
	if err != nil {
		return fmt.Errorf("creating demo run: %w", err)
	}
	s.discoverer.Start(run.ID, l.ID)

	s.writeJSON(w, http.StatusAccepted, map[string]any{
		"log_id": l.ID, "run_id": run.ID, "cases": gen.Truth.Cases, "events": inserted,
	})
	return nil
}
