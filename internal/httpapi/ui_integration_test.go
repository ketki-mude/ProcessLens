package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/httpapi"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/runner"
	"github.com/ketki-mude/processlens/internal/store"
)

// recordingQueue stands in for the Redis queue: it records the spec job
// status like the real one and remembers embedding requests.
type recordingQueue struct {
	st       *store.Store
	mu       sync.Mutex
	embedded []int64
}

func (q *recordingQueue) RequestSpec(ctx context.Context, runID int64) error {
	return q.st.QueueSpecJob(ctx, runID)
}

func (q *recordingQueue) RequestEmbedding(_ context.Context, specID int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.embedded = append(q.embedded, specID)
	return nil
}

// TestDemoPipelineAndSpecDecisions follows what the UI does: run the demo,
// watch the pipeline, then approve the spec and decide on proposals.
func TestDemoPipelineAndSpecDecisions(t *testing.T) {
	pool := dbtest.New(t)
	st := store.New(pool)
	ctx := t.Context()
	queue := &recordingQueue{st: st}
	broker := runner.NewBroker()
	r := runner.New(st, broker, discovery.InvoiceApprovalConfig(), slog.New(slog.DiscardHandler), 2, queue.RequestSpec)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.Shutdown(shutdownCtx); err != nil {
			t.Errorf("shutting down runner: %v", err)
		}
	})
	api := httptest.NewServer(httpapi.NewServer(httpapi.Deps{
		Logger: slog.New(slog.DiscardHandler), Logs: st, Ingester: ingest.NewService(st), Runs: st,
		Discoverer: r, Progress: broker, SpecQueue: queue, SpecDocs: st,
	}).Handler())
	t.Cleanup(api.Close)

	// 1. The "Run demo" button.
	var demo struct {
		LogID  int64 `json:"log_id"`
		RunID  int64 `json:"run_id"`
		Events int   `json:"events"`
	}
	postExpecting(t, api.URL+"/api/demo", http.StatusAccepted, &demo)
	if demo.Events != 13699 {
		t.Errorf("demo ingested %d events, want 13699", demo.Events)
	}

	// 2. The pipeline: events in, discovery done, spec queued for the worker.
	p := waitForPipeline(t, api.URL, demo.LogID, func(p httpapi.Pipeline) bool {
		return p.Stages[1].Status == "done" && p.Stages[2].Status == "running"
	})
	wantStages := []struct{ status, detail string }{
		{"done", "3,000 cases · 13,699 events"},
		{"done", "variants · 2 compliance findings"},
		{"running", "queued for the worker"},
		{"failed", "not configured"}, // no agent in this test
	}
	for i, want := range wantStages {
		if got := p.Stages[i]; got.Status != want.status || !strings.Contains(got.Detail, want.detail) {
			t.Errorf("stage %s = %s %q, want %s containing %q", got.Key, got.Status, got.Detail, want.status, want.detail)
		}
	}

	// 3. The worker's part, done directly: spec v1 as a draft.
	v1, err := st.InsertSpec(ctx, demo.RunID,
		"# Spec\n\n## Overview\nInvoices are approved.\n\n## Rules\nInvoices over $10,000 need Finance approval.\n",
		store.SpecDraft, "spec-worker")
	if err != nil {
		t.Fatalf("InsertSpec() error: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE spec_jobs SET status = 'succeeded', spec_id = $2 WHERE run_id = $1`, demo.RunID, v1.ID); err != nil {
		t.Fatalf("marking spec job done: %v", err)
	}
	p = waitForPipeline(t, api.URL, demo.LogID, func(p httpapi.Pipeline) bool { return p.Stages[2].Status == "done" })
	if p.Stages[2].Detail != "v1 draft · 0 passages" || p.SpecID == nil || *p.SpecID != v1.ID {
		t.Errorf("spec stage = %+v (spec %v), want v1 draft", p.Stages[2], p.SpecID)
	}

	// 4. Approve the draft (only once).
	var approved store.Spec
	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/approve", api.URL, v1.ID), http.StatusOK, &approved)
	if approved.Status != store.SpecApproved || approved.Version != 1 {
		t.Errorf("approved spec = %+v", approved)
	}
	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/approve", api.URL, v1.ID), http.StatusConflict, nil)

	// 5. Two proposals: approve one (a new version), reject the other.
	rules, err := st.CreateProposal(ctx, store.NewProposal{SpecID: v1.ID, Section: "Rules", ChangeMD: "No Finance approval is needed.", ProposedBy: "agent"})
	if err != nil {
		t.Fatalf("CreateProposal() error: %v", err)
	}
	overview, err := st.CreateProposal(ctx, store.NewProposal{SpecID: v1.ID, Section: "Overview", ChangeMD: "Rewritten.", ProposedBy: "agent"})
	if err != nil {
		t.Fatalf("CreateProposal() error: %v", err)
	}

	var applied struct{ Spec store.Spec }
	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/proposals/%d/approve", api.URL, v1.ID, rules.ID), http.StatusOK, &applied)
	v2 := applied.Spec
	if v2.Version != 2 || v2.Status != store.SpecApproved ||
		!strings.Contains(v2.ContentMD, "## Rules\n\nNo Finance approval is needed.") ||
		!strings.Contains(v2.ContentMD, "## Overview\nInvoices are approved.") {
		t.Errorf("new version = v%d %s:\n%s", v2.Version, v2.Status, v2.ContentMD)
	}
	if len(queue.embedded) != 1 || queue.embedded[0] != v2.ID {
		t.Errorf("embedding requests = %v, want the new version %d", queue.embedded, v2.ID)
	}

	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/proposals/%d/reject", api.URL, v1.ID, overview.ID), http.StatusOK, nil)
	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/proposals/%d/reject", api.URL, v1.ID, overview.ID), http.StatusConflict, nil)
	postExpecting(t, fmt.Sprintf("%s/api/specs/%d/proposals/%d/approve", api.URL, v1.ID, overview.ID), http.StatusConflict, nil)

	// 6. The Spec page data, and version 1 untouched.
	var view struct {
		Spec      store.Spec
		Versions  []store.Spec
		Proposals []store.Proposal
		Job       store.SpecJob
	}
	get(t, fmt.Sprintf("%s/api/logs/%d/spec", api.URL, demo.LogID), &view)
	if view.Spec.ID != v2.ID || len(view.Versions) != 2 || view.Job.Status != "succeeded" {
		t.Errorf("spec view: latest %d, %d versions, job %q; want v2, 2 versions, succeeded", view.Spec.Version, len(view.Versions), view.Job.Status)
	}
	if view.Versions[1].ContentMD != v1.ContentMD {
		t.Error("version 1's content changed")
	}
	statuses := map[int64]string{}
	for _, pr := range view.Proposals {
		statuses[pr.ID] = pr.Status
	}
	if statuses[rules.ID] != "approved" || statuses[overview.ID] != "rejected" {
		t.Errorf("proposal statuses = %v", statuses)
	}

	// 7. Each decision is in the audit log.
	var approvals, applies, rejects int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE action = 'spec.approved'),
		       count(*) FILTER (WHERE action = 'spec.proposal_approved'),
		       count(*) FILTER (WHERE action = 'spec.proposal_rejected')
		FROM audit_log`).Scan(&approvals, &applies, &rejects); err != nil {
		t.Fatalf("reading audit log: %v", err)
	}
	if approvals != 1 || applies != 1 || rejects != 1 {
		t.Errorf("audit: %d approvals, %d applied, %d rejected; want 1 each", approvals, applies, rejects)
	}

	// 8. The pipeline stream sends the current state right away.
	if first := firstPipelineEvent(t, fmt.Sprintf("%s/api/logs/%d/pipeline/stream", api.URL, demo.LogID)); first.LogID != demo.LogID ||
		first.Stages[3].Status != "failed" {
		t.Errorf("first stream event = %+v", first)
	}
}

func waitForPipeline(t *testing.T, baseURL string, logID int64, ready func(httpapi.Pipeline) bool) httpapi.Pipeline {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var p httpapi.Pipeline
		get(t, fmt.Sprintf("%s/api/logs/%d/pipeline", baseURL, logID), &p)
		if len(p.Stages) == 4 && ready(p) {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("pipeline never reached the expected state; last: %+v", p)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func firstPipelineEvent(t *testing.T, url string) httpapi.Pipeline {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("opening stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			var p httpapi.Pipeline
			if err := json.Unmarshal([]byte(data), &p); err != nil {
				t.Fatalf("decoding pipeline event: %v", err)
			}
			return p
		}
	}
	t.Fatalf("stream ended without an event: %v", scanner.Err())
	return httpapi.Pipeline{}
}
