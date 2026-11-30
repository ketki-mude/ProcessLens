package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/store"
)

func TestLogsAndEvents(t *testing.T) {
	st := store.New(dbtest.New(t))
	ctx := t.Context()

	created, err := st.CreateLog(ctx, "store test")
	if err != nil {
		t.Fatalf("CreateLog() error: %v", err)
	}
	if created.ID == 0 || created.Name != "store test" || created.CreatedAt.IsZero() {
		t.Fatalf("CreateLog() = %+v, want an ID, the name and a creation time", created)
	}

	ts := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	events := []eventlog.Event{
		{CaseID: "B", Activity: "Start", Timestamp: ts, Resource: "ana", Attributes: map[string]string{"amount": "5.00"}},
		{CaseID: "A", Activity: "End", Timestamp: ts.Add(2 * time.Hour)},
		{CaseID: "A", Activity: "Start", Timestamp: ts.Add(time.Hour)},
	}
	n, err := st.InsertEvents(ctx, created.ID, events)
	if err != nil {
		t.Fatalf("InsertEvents() error: %v", err)
	}
	if n != 3 {
		t.Errorf("InsertEvents() inserted %d, want 3", n)
	}

	got, err := st.GetLog(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetLog() error: %v", err)
	}
	if got.EventCount != 3 || got.CaseCount != 2 {
		t.Errorf("GetLog() counts = %d events, %d cases; want 3, 2", got.EventCount, got.CaseCount)
	}
	if got.CreatedAt.Location() != time.UTC {
		t.Errorf("GetLog() created_at is in %v, want UTC", got.CreatedAt.Location())
	}

	stored, err := st.Events(ctx, created.ID)
	if err != nil {
		t.Fatalf("Events() error: %v", err)
	}
	// Ordered by case, then time.
	wantOrder := []string{"A/Start", "A/End", "B/Start"}
	if len(stored) != len(wantOrder) {
		t.Fatalf("Events() returned %d events, want %d", len(stored), len(wantOrder))
	}
	for i, e := range stored {
		if key := e.CaseID + "/" + e.Activity; key != wantOrder[i] {
			t.Errorf("event %d = %s, want %s", i, key, wantOrder[i])
		}
	}
	if stored[2].Attributes["amount"] != "5.00" || stored[2].Resource != "ana" {
		t.Errorf("case B event = %+v, want resource ana and amount 5.00", stored[2])
	}
	if len(stored[0].Attributes) != 0 {
		t.Errorf("event without attributes came back with %v, want none", stored[0].Attributes)
	}
	if !stored[2].Timestamp.Equal(ts) || stored[2].Timestamp.Location() != time.UTC {
		t.Errorf("timestamp = %v, want %v in UTC", stored[2].Timestamp, ts)
	}

	logs, err := st.ListLogs(ctx)
	if err != nil {
		t.Fatalf("ListLogs() error: %v", err)
	}
	if len(logs) == 0 || logs[0].ID < created.ID {
		t.Errorf("ListLogs() should list newest first and include log %d", created.ID)
	}
}

func TestMissingLog(t *testing.T) {
	st := store.New(dbtest.New(t))
	ctx := t.Context()
	const missingID = -1

	if _, err := st.GetLog(ctx, missingID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetLog(missing) error = %v, want ErrNotFound", err)
	}

	events := []eventlog.Event{{CaseID: "A", Activity: "Start", Timestamp: time.Now()}}
	if _, err := st.InsertEvents(ctx, missingID, events); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("InsertEvents(missing log) error = %v, want ErrNotFound", err)
	}
}
