package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// fakeAPI imitates the two ingest endpoints and records what it received.
type fakeAPI struct {
	mu        sync.Mutex
	logNames  []string
	batches   int
	events    int
	failBatch bool // reply 400 to event batches
}

func (f *fakeAPI) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/logs", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding create-log request: %v", err)
		}
		f.mu.Lock()
		f.logNames = append(f.logNames, req.Name)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":7,"name":"x"}`))
	})
	mux.HandleFunc("POST /api/logs/7/events", func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		if f.failBatch {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"event 1: case_id is required"}`))
			return
		}
		var req struct{ Events []eventlog.Event }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding events request: %v", err)
		}
		f.mu.Lock()
		f.batches++
		f.events += len(req.Events)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"log_id":7,"inserted":1}`))
	})
	return mux
}

func makeEvents(n int) []eventlog.Event {
	ts := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	events := make([]eventlog.Event, n)
	for i := range events {
		events[i] = eventlog.Event{CaseID: "INV-1", Activity: "Paid", Timestamp: ts}
	}
	return events
}

func TestPostEvents(t *testing.T) {
	api := &fakeAPI{}
	srv := httptest.NewServer(api.handler(t))
	t.Cleanup(srv.Close)

	logID, err := postEvents(t.Context(), srv.Client(), srv.URL, "test log", makeEvents(2500))
	if err != nil {
		t.Fatalf("postEvents() error: %v", err)
	}

	if logID != 7 {
		t.Errorf("log ID = %d, want 7", logID)
	}
	if len(api.logNames) != 1 || api.logNames[0] != "test log" {
		t.Errorf("created logs = %v, want exactly one named %q", api.logNames, "test log")
	}
	if api.batches != 3 || api.events != 2500 {
		t.Errorf("received %d events in %d batches, want 2500 in 3", api.events, api.batches)
	}
}

func TestPostEventsReportsAPIError(t *testing.T) {
	api := &fakeAPI{failBatch: true}
	srv := httptest.NewServer(api.handler(t))
	t.Cleanup(srv.Close)

	_, err := postEvents(t.Context(), srv.Client(), srv.URL, "test log", makeEvents(10))
	if err == nil {
		t.Fatal("postEvents() error = nil, want an error")
	}
	for _, want := range []string{"400", "case_id is required", "events 1-10"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}
