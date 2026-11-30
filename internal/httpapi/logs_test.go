package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
	"github.com/ketki-mude/processlens/internal/ingest"
	"github.com/ketki-mude/processlens/internal/store"
)

// fakeLogStore keeps logs in memory. When err is set, every method fails.
type fakeLogStore struct {
	logs   map[int64]store.EventLog
	nextID int64
	err    error
}

// newFakeLogStore returns a store that already holds log 1.
func newFakeLogStore() *fakeLogStore {
	created := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	return &fakeLogStore{
		logs:   map[int64]store.EventLog{1: {ID: 1, Name: "existing", CreatedAt: created}},
		nextID: 2,
	}
}

func (f *fakeLogStore) CreateLog(_ context.Context, name string) (store.EventLog, error) {
	if f.err != nil {
		return store.EventLog{}, f.err
	}
	l := store.EventLog{ID: f.nextID, Name: name, CreatedAt: time.Now()}
	f.logs[l.ID] = l
	f.nextID++
	return l, nil
}

func (f *fakeLogStore) GetLog(_ context.Context, id int64) (store.EventLog, error) {
	if f.err != nil {
		return store.EventLog{}, f.err
	}
	l, ok := f.logs[id]
	if !ok {
		return store.EventLog{}, store.ErrNotFound
	}
	return l, nil
}

func (f *fakeLogStore) ListLogs(_ context.Context) ([]store.EventLog, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []store.EventLog
	for _, l := range f.logs {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b store.EventLog) int { return int(b.ID - a.ID) })
	return out, nil
}

// fakeIngester accepts every batch unless err is set.
type fakeIngester struct {
	err error
}

func (f *fakeIngester) Ingest(_ context.Context, _ int64, events []eventlog.Event) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	return int64(len(events)), nil
}

func TestLogHandlers(t *testing.T) {
	const (
		jsonType = "application/json"
		csvType  = "text/csv"
	)
	errDatabaseDown := errors.New("database down")
	oneEvent := `{"events":[{"case_id":"INV-1","activity":"Paid","timestamp":"2026-01-05T09:00:00Z"}]}`
	twoRowCSV := "case_id,activity,timestamp,resource,amount\n" +
		"INV-1,Invoice received,2026-01-05T09:00:00Z,system,10.00\n" +
		"INV-1,Paid,2026-01-06T09:00:00Z,system,10.00\n"

	tests := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		storeErr    error // makes every LogStore call fail
		ingestErr   error // makes Ingest fail
		wantStatus  int
		wantBody    string // substring of the response body
	}{
		// POST /api/logs
		{name: "create log", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"Invoices Q1"}`, wantStatus: 201, wantBody: `"name":"Invoices Q1"`},
		{name: "create log trims the name", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"  Q2  "}`, wantStatus: 201, wantBody: `"name":"Q2"`},
		{name: "create log without a name", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"   "}`, wantStatus: 400, wantBody: "name is required"},
		{name: "create log with a name that is too long", method: "POST", path: "/api/logs", contentType: jsonType,
			body: fmt.Sprintf(`{"name":%q}`, strings.Repeat("x", 201)), wantStatus: 400, wantBody: "at most 200"},
		{name: "create log with an unknown field", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"a","color":"red"}`, wantStatus: 400, wantBody: "unknown field"},
		{name: "create log with malformed JSON", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":`, wantStatus: 400, wantBody: "invalid JSON"},
		{name: "create log with two JSON objects", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"a"}{"name":"b"}`, wantStatus: 400, wantBody: "single JSON object"},
		{name: "create log without JSON content type", method: "POST", path: "/api/logs", contentType: "text/plain",
			body: `{"name":"a"}`, wantStatus: 415, wantBody: "Content-Type must be application/json"},
		{name: "create log when the database fails", method: "POST", path: "/api/logs", contentType: jsonType,
			body: `{"name":"a"}`, storeErr: errDatabaseDown, wantStatus: 500, wantBody: `"error":"internal server error"`},

		// GET /api/logs and /api/logs/{id}
		{name: "list logs", method: "GET", path: "/api/logs", wantStatus: 200, wantBody: `"logs":[{"id":1`},
		{name: "get a log", method: "GET", path: "/api/logs/1", wantStatus: 200, wantBody: `"name":"existing"`},
		{name: "get a missing log", method: "GET", path: "/api/logs/99", wantStatus: 404, wantBody: "event log 99 not found"},
		{name: "get a log with a bad id", method: "GET", path: "/api/logs/abc", wantStatus: 400, wantBody: "positive integer"},
		{name: "get a log with id zero", method: "GET", path: "/api/logs/0", wantStatus: 400, wantBody: "positive integer"},

		// POST /api/logs/{id}/events
		{name: "ingest a JSON batch", method: "POST", path: "/api/logs/1/events", contentType: jsonType,
			body: oneEvent, wantStatus: 201, wantBody: `{"log_id":1,"inserted":1}`},
		{name: "ingest into a missing log", method: "POST", path: "/api/logs/1/events", contentType: jsonType,
			body: oneEvent, ingestErr: fmt.Errorf("storing events: %w", store.ErrNotFound),
			wantStatus: 404, wantBody: "event log 1 not found"},
		{name: "ingest invalid events", method: "POST", path: "/api/logs/1/events", contentType: jsonType,
			body: oneEvent, ingestErr: &ingest.ValidationError{Index: 0, Message: "case_id is required"},
			wantStatus: 400, wantBody: "event 1: case_id is required"},
		{name: "ingest an event with a bad timestamp", method: "POST", path: "/api/logs/1/events", contentType: jsonType,
			body: `{"events":[{"case_id":"A","activity":"x","timestamp":"yesterday"}]}`, wantStatus: 400, wantBody: "invalid JSON"},
		{name: "ingest a body over the size limit", method: "POST", path: "/api/logs/1/events", contentType: jsonType,
			body: strings.Repeat(" ", maxEventsBody+1), wantStatus: 413, wantBody: "larger than"},

		// POST /api/logs/{id}/upload
		{name: "upload a CSV", method: "POST", path: "/api/logs/1/upload", contentType: csvType,
			body: twoRowCSV, wantStatus: 201, wantBody: `"inserted":2`},
		{name: "upload a CSV with a charset parameter", method: "POST", path: "/api/logs/1/upload", contentType: "text/csv; charset=utf-8",
			body: twoRowCSV, wantStatus: 201, wantBody: `"inserted":2`},
		{name: "upload with the wrong content type", method: "POST", path: "/api/logs/1/upload", contentType: jsonType,
			body: twoRowCSV, wantStatus: 415, wantBody: "Content-Type must be text/csv"},
		{name: "upload a CSV with a bad header", method: "POST", path: "/api/logs/1/upload", contentType: csvType,
			body: "id,step\n1,x\n", wantStatus: 400, wantBody: "invalid CSV: header must start with"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := newFakeLogStore()
			logs.err = tt.storeErr
			handler := NewServer(Deps{Logger: slog.New(slog.DiscardHandler), Logs: logs, Ingester: &fakeIngester{err: tt.ingestErr}}).Handler()

			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, strings.NewReader(tt.body))
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body = %s, want it to contain %s", rec.Body.String(), tt.wantBody)
			}
		})
	}
}
