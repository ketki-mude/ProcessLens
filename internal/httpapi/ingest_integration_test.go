package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/httpapi"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/store"
)

// TestIngestGeneratedLog generates the default 3,000-case log, sends it
// through the real HTTP API into PostgreSQL (as CSV and as JSON batches),
// and checks that every stored event matches what was generated.
func TestIngestGeneratedLog(t *testing.T) {
	st := store.New(dbtest.New(t))
	api := httptest.NewServer(httpapi.NewServer(httpapi.Deps{Logger: slog.New(slog.DiscardHandler), Logs: st, Ingester: ingest.NewService(st)}).Handler())
	t.Cleanup(api.Close)

	gen, err := generator.Generate(generator.DefaultConfig())
	if err != nil {
		t.Fatalf("generating log: %v", err)
	}
	if gen.Truth.Cases != 3000 {
		t.Fatalf("generated %d cases, want 3000", gen.Truth.Cases)
	}

	t.Run("CSV upload", func(t *testing.T) {
		var body bytes.Buffer
		if err := eventlog.WriteCSV(&body, generator.AttributeKeys(), gen.Events); err != nil {
			t.Fatalf("writing CSV: %v", err)
		}

		logID := createLog(t, api.URL, "integration test: CSV upload")
		var got struct{ Inserted int64 }
		post(t, fmt.Sprintf("%s/api/logs/%d/upload", api.URL, logID), "text/csv", body.Bytes(), &got)
		if got.Inserted != int64(len(gen.Events)) {
			t.Errorf("inserted %d events, want %d", got.Inserted, len(gen.Events))
		}

		checkStoredLog(t, api.URL, st, logID, gen)
	})

	t.Run("JSON batches", func(t *testing.T) {
		logID := createLog(t, api.URL, "integration test: JSON batches")
		const batchSize = 1000
		for start := 0; start < len(gen.Events); start += batchSize {
			end := min(start+batchSize, len(gen.Events))
			body, err := json.Marshal(map[string]any{"events": gen.Events[start:end]})
			if err != nil {
				t.Fatalf("encoding batch: %v", err)
			}
			post(t, fmt.Sprintf("%s/api/logs/%d/events", api.URL, logID), "application/json", body, nil)
		}

		checkStoredLog(t, api.URL, st, logID, gen)
	})
}

// checkStoredLog compares the log's counts (via the API) and every stored
// event (via the store) with the generated data.
func checkStoredLog(t *testing.T, baseURL string, st *store.Store, logID int64, gen generator.Result) {
	t.Helper()

	var l store.EventLog
	get(t, fmt.Sprintf("%s/api/logs/%d", baseURL, logID), &l)
	if l.CaseCount != int64(gen.Truth.Cases) || l.EventCount != int64(gen.Truth.Events) {
		t.Errorf("log %d has %d cases and %d events, want %d and %d",
			logID, l.CaseCount, l.EventCount, gen.Truth.Cases, gen.Truth.Events)
	}

	stored, err := st.Events(t.Context(), logID)
	if err != nil {
		t.Fatalf("reading stored events: %v", err)
	}
	if len(stored) != len(gen.Events) {
		t.Fatalf("stored %d events, want %d", len(stored), len(gen.Events))
	}
	// Generated events are already ordered by case ID, then time, which is
	// the order Store.Events returns.
	for i, got := range stored {
		want := gen.Events[i]
		if got.CaseID != want.CaseID || got.Activity != want.Activity || got.Resource != want.Resource ||
			!got.Timestamp.Equal(want.Timestamp) || !maps.Equal(got.Attributes, want.Attributes) {
			t.Fatalf("stored event %d differs:\n got  %+v\n want %+v", i, got, want)
		}
	}
}

func createLog(t *testing.T, baseURL, name string) int64 {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatalf("encoding request: %v", err)
	}
	var l store.EventLog
	post(t, baseURL+"/api/logs", "application/json", body, &l)
	return l.ID
}

// post sends body and requires a 201 Created reply, decoded into out if not nil.
func post(t *testing.T, url, contentType string, body []byte, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Content-Type", contentType)
	do(t, req, http.StatusCreated, out)
}

// get requires a 200 OK reply, decoded into out.
func get(t *testing.T, url string, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	do(t, req, http.StatusOK, out)
}

func do(t *testing.T, req *http.Request, wantStatus int, out any) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("closing response body: %v", err)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: status %d, want %d (body: %s)", req.Method, req.URL.Path, resp.StatusCode, wantStatus, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("decoding response %s: %v", body, err)
		}
	}
}
