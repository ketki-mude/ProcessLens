package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

func validEvent() eventlog.Event {
	return eventlog.Event{
		CaseID:     "INV-1",
		Activity:   "Invoice received",
		Timestamp:  time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC),
		Resource:   "system:ap-inbox",
		Attributes: map[string]string{"amount": "100.00"},
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		events  func() []eventlog.Event
		wantErr string // substring; empty means valid
	}{
		{"valid batch", func() []eventlog.Event { return []eventlog.Event{validEvent()} }, ""},
		{"empty batch", func() []eventlog.Event { return nil }, "no events to ingest"},
		{"too many events", func() []eventlog.Event { return make([]eventlog.Event, MaxEvents+1) }, "too many events"},
		{"missing case_id", withEvent(func(e *eventlog.Event) { e.CaseID = "  " }), "event 2: case_id is required"},
		{"missing activity", withEvent(func(e *eventlog.Event) { e.Activity = "" }), "event 2: activity is required"},
		{"missing timestamp", withEvent(func(e *eventlog.Event) { e.Timestamp = time.Time{} }), "event 2: timestamp is required"},
		{"resource is optional", withEvent(func(e *eventlog.Event) { e.Resource = "" }), ""},
		{"case_id too long", withEvent(func(e *eventlog.Event) { e.CaseID = strings.Repeat("x", 257) }), "longer than 256"},
		{"invalid UTF-8", withEvent(func(e *eventlog.Event) { e.Activity = "Paid\xff" }), "not valid UTF-8"},
		{"NUL byte", withEvent(func(e *eventlog.Event) { e.Resource = "a\x00b" }), "NUL byte"},
		{"empty attribute name", withEvent(func(e *eventlog.Event) { e.Attributes = map[string]string{"": "x"} }), "attribute name is required"},
		{"attribute value too long", withEvent(func(e *eventlog.Event) { e.Attributes = map[string]string{"note": strings.Repeat("x", 1025)} }), "attribute note is longer"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.events())

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			var vErr *ValidationError
			if !errors.As(err, &vErr) {
				t.Fatalf("Validate() error = %v, want a *ValidationError", err)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// withEvent returns a two-event batch whose second event is changed by modify.
func withEvent(modify func(e *eventlog.Event)) func() []eventlog.Event {
	return func() []eventlog.Event {
		bad := validEvent()
		modify(&bad)
		return []eventlog.Event{validEvent(), bad}
	}
}

// fakeStore records calls instead of touching a database.
type fakeStore struct {
	calls int
	err   error
}

func (f *fakeStore) InsertEvents(_ context.Context, _ int64, events []eventlog.Event) (int64, error) {
	f.calls++
	if f.err != nil {
		return 0, f.err
	}
	return int64(len(events)), nil
}

func TestServiceIngest(t *testing.T) {
	ctx := context.Background()

	t.Run("valid batch is stored", func(t *testing.T) {
		fs := &fakeStore{}
		n, err := NewService(fs).Ingest(ctx, 1, []eventlog.Event{validEvent(), validEvent()})
		if err != nil || n != 2 || fs.calls != 1 {
			t.Errorf("Ingest() = %d, %v with %d store calls; want 2, nil, 1 call", n, err, fs.calls)
		}
	})

	t.Run("invalid batch never reaches the store", func(t *testing.T) {
		fs := &fakeStore{}
		bad := validEvent()
		bad.CaseID = ""
		_, err := NewService(fs).Ingest(ctx, 1, []eventlog.Event{validEvent(), bad})

		var vErr *ValidationError
		if !errors.As(err, &vErr) {
			t.Errorf("Ingest() error = %v, want a *ValidationError", err)
		}
		if fs.calls != 0 {
			t.Errorf("store was called %d times, want 0", fs.calls)
		}
	})

	t.Run("store errors are wrapped, not hidden", func(t *testing.T) {
		errBoom := errors.New("boom")
		_, err := NewService(&fakeStore{err: errBoom}).Ingest(ctx, 1, []eventlog.Event{validEvent()})
		if !errors.Is(err, errBoom) {
			t.Errorf("Ingest() error = %v, want it to wrap %v", err, errBoom)
		}
	})
}
