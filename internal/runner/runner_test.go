package runner

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/store"
)

// fakeStore records what the runner asks of it.
type fakeStore struct {
	mu        sync.Mutex
	events    []eventlog.Event
	eventsErr error
	block     bool // Events waits until its context is cancelled

	running  []int64
	saved    map[int64]discovery.Result
	failures map[int64]string
}

func newFakeStore(events []eventlog.Event) *fakeStore {
	return &fakeStore{events: events, saved: map[int64]discovery.Result{}, failures: map[int64]string{}}
}

func (f *fakeStore) Events(ctx context.Context, _ int64) ([]eventlog.Event, error) {
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.events, f.eventsErr
}

func (f *fakeStore) MarkRunRunning(_ context.Context, runID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = append(f.running, runID)
	return nil
}

func (f *fakeStore) SaveRunResult(_ context.Context, runID int64, r discovery.Result) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved[runID] = r
	return nil
}

func (f *fakeStore) MarkRunFailed(_ context.Context, runID int64, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[runID] = reason
	return nil
}

func twoEventLog() []eventlog.Event {
	ts := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	return []eventlog.Event{
		{CaseID: "A", Activity: "Start", Timestamp: ts},
		{CaseID: "A", Activity: "End", Timestamp: ts.Add(time.Hour)},
	}
}

func newTestRunner(st Store, b *Broker) *Runner {
	return New(st, b, discovery.Config{}, slog.New(slog.DiscardHandler), 2, nil)
}

// collect reads updates until the broker closes the channel, or fails the
// test after a timeout.
func collect(t *testing.T, updates <-chan Progress) []Progress {
	t.Helper()
	var got []Progress
	timeout := time.After(5 * time.Second)
	for {
		select {
		case p, ok := <-updates:
			if !ok {
				return got
			}
			got = append(got, p)
		case <-timeout:
			t.Fatalf("timed out waiting for the run to finish; got %+v", got)
		}
	}
}

func TestRunnerSuccess(t *testing.T) {
	st := newFakeStore(twoEventLog())
	b := NewBroker()
	updates, unsubscribe := b.Subscribe(7)
	defer unsubscribe()

	newTestRunner(st, b).Start(7, 1)
	got := collect(t, updates)

	var stages []string
	for _, p := range got {
		stages = append(stages, p.Stage)
	}
	want := "loading events | analyzing 2 events | saving results | done"
	if strings.Join(stages, " | ") != want {
		t.Errorf("stages = %v, want %s", stages, want)
	}
	if last := got[len(got)-1]; last.Status != store.RunSucceeded || last.Percent != 100 {
		t.Errorf("final update = %+v, want succeeded at 100%%", last)
	}
	if r, ok := st.saved[7]; !ok || r.Cases != 1 || r.Events != 2 {
		t.Errorf("saved result = %+v (saved: %v), want 1 case and 2 events", r, ok)
	}
	if len(st.failures) != 0 {
		t.Errorf("failures = %v, want none", st.failures)
	}
}

func TestRunnerCallsAfterSuccess(t *testing.T) {
	var mu sync.Mutex
	var called []int64
	hook := func(_ context.Context, runID int64) error {
		mu.Lock()
		defer mu.Unlock()
		called = append(called, runID)
		return errors.New("queue unavailable") // logged; the run stays succeeded
	}

	for _, tt := range []struct {
		name      string
		eventsErr error
		want      []int64
	}{
		{"after a successful run", nil, []int64{5}},
		{"not after a failed run", errors.New("boom"), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called = nil
			st := newFakeStore(twoEventLog())
			st.eventsErr = tt.eventsErr
			b := NewBroker()
			updates, unsubscribe := b.Subscribe(5)
			defer unsubscribe()

			r := New(st, b, discovery.Config{}, slog.New(slog.DiscardHandler), 2, hook)
			r.Start(5, 1)
			collect(t, updates)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := r.Shutdown(ctx); err != nil { // waits for the hook to finish
				t.Fatalf("Shutdown() error: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(called) != len(tt.want) || (len(called) == 1 && called[0] != tt.want[0]) {
				t.Errorf("hook called with %v, want %v", called, tt.want)
			}
		})
	}
}

func TestRunnerFailure(t *testing.T) {
	st := newFakeStore(nil)
	st.eventsErr = errors.New("database unavailable")
	b := NewBroker()
	updates, unsubscribe := b.Subscribe(8)
	defer unsubscribe()

	newTestRunner(st, b).Start(8, 1)
	got := collect(t, updates)

	last := got[len(got)-1]
	if last.Status != store.RunFailed || !strings.Contains(last.Error, "database unavailable") {
		t.Errorf("final update = %+v, want failed mentioning the cause", last)
	}
	if reason := st.failures[8]; !strings.Contains(reason, "loading events: database unavailable") {
		t.Errorf("recorded failure = %q, want it to say what failed", reason)
	}
	if _, saved := st.saved[8]; saved {
		t.Error("a failed run saved results")
	}
}

func TestRunnerShutdownCancelsRuns(t *testing.T) {
	st := newFakeStore(nil)
	st.block = true // Events waits for cancellation, like a slow query
	b := NewBroker()
	updates, unsubscribe := b.Subscribe(9)
	defer unsubscribe()

	r := newTestRunner(st, b)
	r.Start(9, 1)

	// Wait until the run is loading events, then shut down.
	for p := range updates {
		if p.Stage == "loading events" {
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error: %v", err)
	}

	if reason := st.failures[9]; !strings.Contains(reason, "context canceled") {
		t.Errorf("recorded failure = %q, want the run to be cancelled", reason)
	}
}

func TestBroker(t *testing.T) {
	t.Run("final update closes subscriptions", func(t *testing.T) {
		b := NewBroker()
		updates, unsubscribe := b.Subscribe(1)
		defer unsubscribe() // safe even though the channel is already closed

		b.Publish(Progress{RunID: 1, Status: store.RunRunning, Stage: "working"})
		b.Publish(Progress{RunID: 2, Status: store.RunRunning, Stage: "another run"})
		b.Publish(Progress{RunID: 1, Status: store.RunSucceeded, Stage: "done"})

		got := collect(t, updates)
		if len(got) != 2 || got[0].Stage != "working" || got[1].Stage != "done" {
			t.Errorf("updates = %+v, want only run 1's two updates", got)
		}
	})

	t.Run("unsubscribe closes the channel", func(t *testing.T) {
		b := NewBroker()
		updates, unsubscribe := b.Subscribe(1)
		unsubscribe()
		b.Publish(Progress{RunID: 1, Status: store.RunRunning}) // must not panic
		if _, ok := <-updates; ok {
			t.Error("channel still open after unsubscribe")
		}
	})

	t.Run("a slow subscriber never blocks publishing", func(t *testing.T) {
		b := NewBroker()
		_, unsubscribe := b.Subscribe(1) // never read from
		defer unsubscribe()

		done := make(chan struct{})
		go func() {
			for range subscriberBuffer * 3 {
				b.Publish(Progress{RunID: 1, Status: store.RunRunning})
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Publish blocked on a slow subscriber")
		}
	})
}
