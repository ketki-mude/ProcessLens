package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/httpapi"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/runner"
	"github.com/ketki-mude/processlens/internal/store"
)

// TestDiscoveryEndToEnd runs the whole pipeline with real parts: upload the
// generated 3,000-case log, start discovery over HTTP, follow its progress
// stream, then check every results endpoint against discovery run directly
// and the key rules (R1–R5) against the ground truth.
func TestDiscoveryEndToEnd(t *testing.T) {
	st := store.New(dbtest.New(t))
	broker := runner.NewBroker()
	discoveryRunner := runner.New(st, broker, discovery.InvoiceApprovalConfig(), slog.New(slog.DiscardHandler), 2, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := discoveryRunner.Shutdown(ctx); err != nil {
			t.Errorf("shutting down runner: %v", err)
		}
	})
	api := httptest.NewServer(httpapi.NewServer(httpapi.Deps{
		Logger: slog.New(slog.DiscardHandler), Logs: st, Ingester: ingest.NewService(st),
		Runs: st, Discoverer: discoveryRunner, Progress: broker,
	}).Handler())
	t.Cleanup(api.Close)

	gen, err := generator.Generate(generator.DefaultConfig())
	if err != nil {
		t.Fatalf("generating log: %v", err)
	}
	truth := gen.Truth
	var csvBody bytes.Buffer
	if err := eventlog.WriteCSV(&csvBody, generator.AttributeKeys(), gen.Events); err != nil {
		t.Fatalf("writing CSV: %v", err)
	}
	logID := createLog(t, api.URL, "integration test: discovery")
	post(t, fmt.Sprintf("%s/api/logs/%d/upload", api.URL, logID), "text/csv", csvBody.Bytes(), nil)

	// Start discovery and follow the stream until the run finishes.
	var started store.Run
	postExpecting(t, fmt.Sprintf("%s/api/logs/%d/discover", api.URL, logID), http.StatusAccepted, &started)
	events := readStream(t, fmt.Sprintf("%s/api/runs/%d/stream", api.URL, started.ID))
	if final := events[len(events)-1]; final.Status != store.RunSucceeded {
		t.Fatalf("run ended with %+v, want succeeded", final)
	}

	var run store.Run
	get(t, fmt.Sprintf("%s/api/runs/%d", api.URL, started.ID), &run)
	if run.Status != store.RunSucceeded || run.CaseCount != int64(truth.Cases) || run.EventCount != int64(truth.Events) {
		t.Errorf("run = %+v, want succeeded with %d cases and %d events", run, truth.Cases, truth.Events)
	}

	// Each endpoint must return exactly what discovery computes in memory.
	want, err := discovery.Discover(gen.Events, discovery.InvoiceApprovalConfig())
	if err != nil {
		t.Fatalf("Discover() error: %v", err)
	}
	sections := map[string]any{
		"edges": want.Edges, "variants": want.Variants, "steps": want.Steps,
		"findings": want.Findings, "patterns": want.Patterns,
	}
	results := map[string]map[string]json.RawMessage{}
	for key, wantValue := range sections {
		var body map[string]json.RawMessage
		get(t, fmt.Sprintf("%s/api/runs/%d/%s", api.URL, started.ID, key), &body)
		results[key] = body
		sameRawJSON(t, key, body[key], wantValue)
		sameRawJSON(t, key+" definitions", body["definitions"], discovery.StatDefinitions())
	}

	// The rules, as a client of the API sees them.
	var variants []discovery.Variant
	var steps []discovery.StepStat
	var findings []discovery.Finding
	decode(t, results["variants"]["variants"], &variants)
	decode(t, results["steps"]["steps"], &steps)
	decode(t, results["findings"]["findings"], &findings)

	if variants[0].Cases != truth.StandardPath.Cases {
		t.Errorf("R1: top variant has %d cases, want %d", variants[0].Cases, truth.StandardPath.Cases)
	}
	for _, s := range steps {
		if s.Activity != generator.ActManagerReview {
			continue
		}
		if s.RepeatOccurrences != truth.Rework.Cases {
			t.Errorf("R2: %d re-reviews, want %d", s.RepeatOccurrences, truth.Rework.Cases)
		}
		friday := s.WaitByWeekday["Friday"].AvgSeconds / 3600
		if wantFriday := truth.ReviewWait.EveryReview.MeanHours["Friday"]; math.Abs(friday-wantFriday) > 0.01 {
			t.Errorf("R4: Friday review wait %.2fh, want %.2fh", friday, wantFriday)
		}
	}
	for _, f := range findings {
		switch f.Kind {
		case "missing_finance_approval":
			if f.AffectedCases != truth.MissingFinance.Cases {
				t.Errorf("R3: %d cases over $10K without Finance, want %d", f.AffectedCases, truth.MissingFinance.Cases)
			}
		case "skipped_manager_review":
			if f.AffectedCases != truth.SkippedReview.Cases {
				t.Errorf("R5: %d cases skipped review, want %d", f.AffectedCases, truth.SkippedReview.Cases)
			}
		}
	}
}

// readStream follows an SSE progress stream until a final status arrives.
func readStream(t *testing.T, url string) []runner.Progress {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("opening stream: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("closing stream: %v", err)
		}
	}()
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || ct != "text/event-stream" {
		t.Fatalf("stream replied %d with Content-Type %q", resp.StatusCode, ct)
	}

	var events []runner.Progress
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		var p runner.Progress
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			t.Fatalf("decoding event %q: %v", data, err)
		}
		events = append(events, p)
		if p.Status.Done() {
			return events
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("reading stream: %v", err)
	}
	t.Fatalf("stream ended without a final status: %+v", events)
	return nil
}

// postExpecting sends an empty JSON POST and requires wantStatus.
func postExpecting(t *testing.T, url string, wantStatus int, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	do(t, req, wantStatus, out)
}

func sameRawJSON(t *testing.T, name string, got json.RawMessage, want any) {
	t.Helper()
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encoding expected %s: %v", name, err)
	}
	if !bytes.Equal(got, wantJSON) {
		t.Errorf("%s from the API differs from discovery:\n got  %.300s\n want %.300s", name, got, wantJSON)
	}
}

func decode(t *testing.T, raw json.RawMessage, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decoding %.100s: %v", raw, err)
	}
}
