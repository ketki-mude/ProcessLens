package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/runner"
	"github.com/ketki-mude/processlens/internal/store"
)

// fakeRunStore keeps runs in memory and serves fixed results.
type fakeRunStore struct {
	mu     sync.Mutex
	runs   map[int64]store.Run
	nextID int64
	// then[id], if set, becomes the run's status from its second GetRun
	// on, like a run that finishes while a client watches.
	then  map[int64]store.RunStatus
	reads map[int64]int
}

// newFakeRunStore holds run 1 (succeeded) and run 2 (running), both for log 2.
func newFakeRunStore() *fakeRunStore {
	return &fakeRunStore{
		runs: map[int64]store.Run{
			1: {ID: 1, LogID: 2, Status: store.RunSucceeded},
			2: {ID: 2, LogID: 2, Status: store.RunRunning},
		},
		nextID: 3,
		then:   map[int64]store.RunStatus{},
		reads:  map[int64]int{},
	}
}

func (f *fakeRunStore) CreateRun(_ context.Context, logID int64) (store.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := store.Run{ID: f.nextID, LogID: logID, Status: store.RunQueued}
	f.runs[r.ID] = r
	f.nextID++
	return r, nil
}

func (f *fakeRunStore) GetRun(_ context.Context, id int64) (store.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok {
		return store.Run{}, store.ErrNotFound
	}
	f.reads[id]++
	if status, ok := f.then[id]; ok && f.reads[id] > 1 {
		r.Status = status
	}
	return r, nil
}

func (f *fakeRunStore) LatestRun(_ context.Context, logID int64) (store.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var latest store.Run
	for _, r := range f.runs {
		if r.LogID == logID && r.ID > latest.ID {
			latest = r
		}
	}
	if latest.ID == 0 {
		return store.Run{}, store.ErrNotFound
	}
	return latest, nil
}

func (f *fakeRunStore) RunEdges(context.Context, int64) ([]discovery.Edge, error) {
	return []discovery.Edge{{From: "A", To: "B", Count: 1}}, nil
}

func (f *fakeRunStore) RunVariants(context.Context, int64) ([]discovery.Variant, error) {
	return []discovery.Variant{{Hash: "h", Activities: []string{"A", "B"}, Cases: 1, Share: 1}}, nil
}

func (f *fakeRunStore) RunSteps(context.Context, int64) ([]discovery.StepStat, error) {
	return []discovery.StepStat{{Activity: "A", Occurrences: 1, Cases: 1, WaitByWeekday: map[string]discovery.WeekdayWait{}}}, nil
}

func (f *fakeRunStore) RunFindings(context.Context, int64) ([]discovery.Finding, error) {
	return []discovery.Finding{{Kind: "k", SampleCaseIDs: []string{}}}, nil
}

func (f *fakeRunStore) RunPatterns(context.Context, int64) ([]discovery.PatternResult, error) {
	return []discovery.PatternResult{{Attribute: "amount", Activity: "A"}}, nil
}

// fakeDiscoverer records which runs were started.
type fakeDiscoverer struct {
	mu      sync.Mutex
	started [][2]int64 // {runID, logID}
}

func (f *fakeDiscoverer) Start(runID, logID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, [2]int64{runID, logID})
}

// fakeFeed hands every subscriber the same channel, which the test controls.
type fakeFeed struct {
	ch chan runner.Progress
}

func (f fakeFeed) Subscribe(int64) (<-chan runner.Progress, func()) {
	return f.ch, func() {}
}

// newRunTestServer wires fakes together. Log 1 is empty; log 2 has events.
func newRunTestServer(runs *fakeRunStore, d *fakeDiscoverer, feed ProgressFeed) *Server {
	logs := newFakeLogStore()
	logs.logs[2] = store.EventLog{ID: 2, Name: "with events", EventCount: 10, CaseCount: 2}
	logs.nextID = 3
	return NewServer(Deps{
		Logger: slog.New(slog.DiscardHandler), Logs: logs, Ingester: &fakeIngester{},
		Runs: runs, Discoverer: d, Progress: feed, SpecQueue: &fakeSpecs{},
	})
}

// fakeSpecs accepts every spec request.
type fakeSpecs struct{}

func (fakeSpecs) RequestSpec(context.Context, int64) error      { return nil }
func (fakeSpecs) RequestEmbedding(context.Context, int64) error { return nil }

func TestRunHandlers(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		path        string
		wantStatus  int
		wantBody    []string // substrings of the response body
		wantStarted bool     // the discoverer was asked to start run 3 for log 2
	}{
		{name: "start discovery", method: "POST", path: "/api/logs/2/discover",
			wantStatus: 202, wantBody: []string{`"id":3`, `"status":"queued"`}, wantStarted: true},
		{name: "start discovery on an empty log", method: "POST", path: "/api/logs/1/discover",
			wantStatus: 409, wantBody: []string{"has no events yet"}},
		{name: "start discovery on a missing log", method: "POST", path: "/api/logs/99/discover",
			wantStatus: 404, wantBody: []string{"event log 99 not found"}},
		{name: "start discovery with a bad id", method: "POST", path: "/api/logs/x/discover",
			wantStatus: 400, wantBody: []string{"positive integer"}},

		{name: "get a run", method: "GET", path: "/api/runs/1",
			wantStatus: 200, wantBody: []string{`"status":"succeeded"`}},
		{name: "get a missing run", method: "GET", path: "/api/runs/99",
			wantStatus: 404, wantBody: []string{"run 99 not found"}},

		{name: "steps with definitions", method: "GET", path: "/api/runs/1/steps",
			wantStatus: 200, wantBody: []string{`"run_id":1`, `"steps":[{"activity":"A"`, `"wait_before_step":"Time from the previous event`}},
		{name: "edges", method: "GET", path: "/api/runs/1/edges", wantStatus: 200, wantBody: []string{`"edges":[{"from":"A"`}},
		{name: "variants", method: "GET", path: "/api/runs/1/variants", wantStatus: 200, wantBody: []string{`"variants":[{"hash":"h"`}},
		{name: "findings", method: "GET", path: "/api/runs/1/findings", wantStatus: 200, wantBody: []string{`"findings":[{"kind":"k"`}},
		{name: "patterns", method: "GET", path: "/api/runs/1/patterns", wantStatus: 200, wantBody: []string{`"patterns":[{"attribute":"amount"`}},
		{name: "results of a run still running", method: "GET", path: "/api/runs/2/steps",
			wantStatus: 409, wantBody: []string{"only available for succeeded runs"}},
		{name: "results of a missing run", method: "GET", path: "/api/runs/99/findings",
			wantStatus: 404, wantBody: []string{"run 99 not found"}},

		{name: "request a spec", method: "POST", path: "/api/runs/1/spec",
			wantStatus: 202, wantBody: []string{`"status":"queued"`}},
		{name: "request a spec for a run still running", method: "POST", path: "/api/runs/2/spec",
			wantStatus: 409, wantBody: []string{"only be written for a succeeded run"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &fakeDiscoverer{}
			handler := newRunTestServer(newFakeRunStore(), d, fakeFeed{}).Handler()

			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			for _, want := range tt.wantBody {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("body = %s, want it to contain %s", rec.Body.String(), want)
				}
			}

			if tt.wantStarted {
				if len(d.started) != 1 || d.started[0] != [2]int64{3, 2} {
					t.Errorf("started runs = %v, want [[3 2]]", d.started)
				}
				if loc := rec.Header().Get("Location"); loc != "/api/runs/3" {
					t.Errorf("Location = %q, want /api/runs/3", loc)
				}
			} else if len(d.started) != 0 {
				t.Errorf("started runs = %v, want none", d.started)
			}
		})
	}
}

func TestStreamRun(t *testing.T) {
	stream := func(t *testing.T, srv *Server, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	t.Run("a finished run sends its final state and ends", func(t *testing.T) {
		srv := newRunTestServer(newFakeRunStore(), &fakeDiscoverer{}, fakeFeed{ch: make(chan runner.Progress)})
		rec := stream(t, srv, "/api/runs/1/stream")

		if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("Content-Type = %q, want text/event-stream", ct)
		}
		checkStatuses(t, sseEvents(t, rec.Body.String()), store.RunSucceeded)
	})

	t.Run("a running run streams updates until it is done", func(t *testing.T) {
		feed := fakeFeed{ch: make(chan runner.Progress, 2)}
		feed.ch <- runner.Progress{RunID: 2, Status: store.RunRunning, Stage: "saving results", Percent: 80}
		feed.ch <- runner.Progress{RunID: 2, Status: store.RunSucceeded, Stage: "done", Percent: 100}

		srv := newRunTestServer(newFakeRunStore(), &fakeDiscoverer{}, feed)
		events := sseEvents(t, stream(t, srv, "/api/runs/2/stream").Body.String())

		checkStatuses(t, events, store.RunRunning, store.RunRunning, store.RunSucceeded)
		if events[1].Stage != "saving results" {
			t.Errorf("second event stage = %q, want %q", events[1].Stage, "saving results")
		}
	})

	t.Run("a dropped final update is read from the database", func(t *testing.T) {
		runs := newFakeRunStore()
		runs.then[2] = store.RunSucceeded
		feed := fakeFeed{ch: make(chan runner.Progress)}
		close(feed.ch) // the broker closed the channel; the final update never arrived

		srv := newRunTestServer(runs, &fakeDiscoverer{}, feed)
		checkStatuses(t, sseEvents(t, stream(t, srv, "/api/runs/2/stream").Body.String()),
			store.RunRunning, store.RunSucceeded)
	})

	t.Run("a missing run is a JSON 404", func(t *testing.T) {
		srv := newRunTestServer(newFakeRunStore(), &fakeDiscoverer{}, fakeFeed{ch: make(chan runner.Progress)})
		rec := stream(t, srv, "/api/runs/99/stream")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "run 99 not found") {
			t.Errorf("got %d %s, want 404 with an error message", rec.Code, rec.Body.String())
		}
	})

	t.Run("server shutdown ends an open stream", func(t *testing.T) {
		srv := newRunTestServer(newFakeRunStore(), &fakeDiscoverer{}, fakeFeed{ch: make(chan runner.Progress)})
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/runs/2/stream", nil)

		done := make(chan struct{})
		go func() {
			srv.Handler().ServeHTTP(rec, req)
			close(done)
		}()
		srv.CloseStreams()

		select {
		case <-done: // only read rec after the handler has returned
			checkStatuses(t, sseEvents(t, rec.Body.String()), store.RunRunning)
		case <-time.After(2 * time.Second):
			t.Fatal("stream did not end after CloseStreams")
		}
	})
}

// sseEvents parses the data lines of an SSE body.
func sseEvents(t *testing.T, body string) []runner.Progress {
	t.Helper()
	var events []runner.Progress
	for line := range strings.SplitSeq(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var p runner.Progress
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			t.Fatalf("decoding event %q: %v", data, err)
		}
		events = append(events, p)
	}
	return events
}

func checkStatuses(t *testing.T, events []runner.Progress, want ...store.RunStatus) {
	t.Helper()
	var got []store.RunStatus
	for _, e := range events {
		got = append(got, e.Status)
	}
	if strings.Join(statusStrings(got), ",") != strings.Join(statusStrings(want), ",") {
		t.Errorf("event statuses = %v, want %v", got, want)
	}
}

func statusStrings(statuses []store.RunStatus) []string {
	out := make([]string, len(statuses))
	for i, s := range statuses {
		out[i] = string(s)
	}
	return out
}
