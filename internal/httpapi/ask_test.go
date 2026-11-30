package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ketki-mude/processlens/internal/agent"
)

// fakeAsker returns a fixed answer (or error) and remembers the question.
type fakeAsker struct {
	err error
	got agent.Question
}

func (f *fakeAsker) Ask(_ context.Context, q agent.Question) (agent.Answer, error) {
	f.got = q
	if f.err != nil {
		return agent.Answer{}, f.err
	}
	return agent.Answer{
		Answer:    "Manager review is the slowest step.",
		ToolCalls: []agent.ToolCallRecord{{Name: "get_step_stats", Args: []byte(`{"activity":"Manager review"}`), Status: agent.StatusOK, ResultSummary: "summary"}},
		Sources:   []agent.Source{{Kind: "discovery_run", ID: "1"}},
	}, nil
}

func TestAskHandler(t *testing.T) {
	valid := `{"log_id":1,"question":"  Where is the biggest delay?  ","session_id":"s-1"}`

	tests := []struct {
		name       string
		body       string
		actor      string
		askerErr   error
		noAgent    bool
		wantStatus int
		wantBody   string
	}{
		{name: "answer with its decision trail", body: valid, actor: "ana",
			wantStatus: 200, wantBody: `"tool_calls":[{"name":"get_step_stats","args":{"activity":"Manager review"},"status":"ok"`},
		{name: "agent not configured", body: valid, noAgent: true,
			wantStatus: 503, wantBody: "not configured"},
		{name: "missing log_id", body: `{"question":"q"}`, wantStatus: 400, wantBody: "log_id must be a positive integer"},
		{name: "empty question", body: `{"log_id":1,"question":"   "}`, wantStatus: 400, wantBody: "question is required"},
		{name: "question too long", body: fmt.Sprintf(`{"log_id":1,"question":%q}`, strings.Repeat("x", 2001)),
			wantStatus: 400, wantBody: "at most 2000"},
		{name: "bad session id", body: `{"log_id":1,"question":"q","session_id":"a b"}`, wantStatus: 400, wantBody: "session_id"},
		{name: "unknown field", body: `{"log_id":1,"question":"q","model":"x"}`, wantStatus: 400, wantBody: "unknown field"},
		{name: "control character in X-Actor", body: valid, actor: "ana\x01", wantStatus: 400, wantBody: "X-Actor"},
		{name: "unknown log", body: `{"log_id":99,"question":"q"}`, wantStatus: 404, wantBody: "event log 99 not found"},
		{name: "agent timeout", body: valid, askerErr: fmt.Errorf("%w: slow", agent.ErrTimeout),
			wantStatus: 504, wantBody: "time limit"},
		{name: "model failure", body: valid, askerErr: fmt.Errorf("%w: quota", agent.ErrModel),
			wantStatus: 502, wantBody: "language model failed"},
		{name: "other failure", body: valid, askerErr: errors.New("boom"),
			wantStatus: 500, wantBody: "internal server error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asker := &fakeAsker{err: tt.askerErr}
			deps := Deps{Logger: slog.New(slog.DiscardHandler), Logs: newFakeLogStore(), Ingester: &fakeIngester{}}
			if !tt.noAgent {
				deps.Agent = asker
			}
			handler := NewServer(deps).Handler()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/ask", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if tt.actor != "" {
				req.Header.Set("X-Actor", tt.actor)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body = %s, want it to contain %s", rec.Body.String(), tt.wantBody)
			}
		})
	}

	t.Run("the question reaches the agent trimmed, with the actor", func(t *testing.T) {
		asker := &fakeAsker{}
		handler := NewServer(Deps{Logger: slog.New(slog.DiscardHandler), Logs: newFakeLogStore(), Ingester: &fakeIngester{}, Agent: asker}).Handler()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/ask", strings.NewReader(valid))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(httptest.NewRecorder(), req)

		want := agent.Question{LogID: 1, Text: "Where is the biggest delay?", SessionID: "s-1", Actor: "anonymous"}
		if asker.got != want {
			t.Errorf("agent got %+v, want %+v", asker.got, want)
		}
	})
}
