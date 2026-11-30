package store_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/store"
)

func TestRunLifecycleAndResults(t *testing.T) {
	st := store.New(dbtest.New(t))
	ctx := t.Context()

	l, err := st.CreateLog(ctx, "runs test")
	if err != nil {
		t.Fatalf("CreateLog() error: %v", err)
	}
	run, err := st.CreateRun(ctx, l.ID)
	if err != nil {
		t.Fatalf("CreateRun() error: %v", err)
	}
	if run.Status != store.RunQueued || run.FinishedAt != nil {
		t.Fatalf("new run = %+v, want queued and not finished", run)
	}

	// A run must be running before results can be saved.
	gen, err := generator.Generate(generator.DefaultConfig())
	if err != nil {
		t.Fatalf("generating log: %v", err)
	}
	result, err := discovery.Discover(gen.Events, discovery.InvoiceApprovalConfig())
	if err != nil {
		t.Fatalf("Discover() error: %v", err)
	}
	if err := st.SaveRunResult(ctx, run.ID, result); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SaveRunResult(queued run) error = %v, want ErrNotFound", err)
	}

	if err := st.MarkRunRunning(ctx, run.ID); err != nil {
		t.Fatalf("MarkRunRunning() error: %v", err)
	}
	if err := st.SaveRunResult(ctx, run.ID, result); err != nil {
		t.Fatalf("SaveRunResult() error: %v", err)
	}

	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun() error: %v", err)
	}
	if got.Status != store.RunSucceeded || got.FinishedAt == nil ||
		got.CaseCount != int64(result.Cases) || got.EventCount != int64(result.Events) {
		t.Errorf("finished run = %+v, want succeeded with %d cases and %d events", got, result.Cases, result.Events)
	}

	// Every part of the result reads back exactly as discovery produced it.
	// Comparing JSON also checks that empty lists come back as [] and not null.
	edges, err := st.RunEdges(ctx, run.ID)
	sameJSON(t, "edges", edges, err, result.Edges)
	variants, err := st.RunVariants(ctx, run.ID)
	sameJSON(t, "variants", variants, err, result.Variants)
	steps, err := st.RunSteps(ctx, run.ID)
	sameJSON(t, "steps", steps, err, result.Steps)
	findings, err := st.RunFindings(ctx, run.ID)
	sameJSON(t, "findings", findings, err, result.Findings)
	patterns, err := st.RunPatterns(ctx, run.ID)
	sameJSON(t, "patterns", patterns, err, result.Patterns)

	// A finished run can't be marked failed afterwards.
	if err := st.MarkRunFailed(ctx, run.ID, "too late"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("MarkRunFailed(succeeded run) error = %v, want ErrNotFound", err)
	}
}

func TestRunFailures(t *testing.T) {
	st := store.New(dbtest.New(t))
	ctx := t.Context()

	if _, err := st.CreateRun(ctx, -1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CreateRun(missing log) error = %v, want ErrNotFound", err)
	}
	if _, err := st.GetRun(ctx, -1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetRun(missing) error = %v, want ErrNotFound", err)
	}

	l, err := st.CreateLog(ctx, "failed runs test")
	if err != nil {
		t.Fatalf("CreateLog() error: %v", err)
	}
	failed, err := st.CreateRun(ctx, l.ID)
	if err != nil {
		t.Fatalf("CreateRun() error: %v", err)
	}
	if err := st.MarkRunFailed(ctx, failed.ID, "something broke"); err != nil {
		t.Fatalf("MarkRunFailed() error: %v", err)
	}
	got, err := st.GetRun(ctx, failed.ID)
	if err != nil {
		t.Fatalf("GetRun() error: %v", err)
	}
	if got.Status != store.RunFailed || got.Error != "something broke" || got.FinishedAt == nil {
		t.Errorf("failed run = %+v, want failed with the reason and a finish time", got)
	}

	// A run left running (as after a crash) is failed by FailStaleRuns.
	stale, err := st.CreateRun(ctx, l.ID)
	if err != nil {
		t.Fatalf("CreateRun() error: %v", err)
	}
	if err := st.MarkRunRunning(ctx, stale.ID); err != nil {
		t.Fatalf("MarkRunRunning() error: %v", err)
	}
	n, err := st.FailStaleRuns(ctx)
	if err != nil {
		t.Fatalf("FailStaleRuns() error: %v", err)
	}
	if n < 1 {
		t.Errorf("FailStaleRuns() = %d, want at least 1", n)
	}
	got, err = st.GetRun(ctx, stale.ID)
	if err != nil {
		t.Fatalf("GetRun() error: %v", err)
	}
	if got.Status != store.RunFailed || got.Error == "" {
		t.Errorf("stale run = %+v, want failed with an explanation", got)
	}
}

func sameJSON(t *testing.T, name string, got any, err error, want any) {
	t.Helper()
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encoding %s: %v", name, err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encoding expected %s: %v", name, err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("%s read back differently:\n got  %s\n want %s", name, gotJSON, wantJSON)
	}
}
