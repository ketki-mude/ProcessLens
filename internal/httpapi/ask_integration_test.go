package httpapi_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/agent/agenttest"
	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/httpapi"
)

// TestAskEndToEnd sends a question through the real HTTP handler, agent,
// tools and database; only the language model is scripted.
func TestAskEndToEnd(t *testing.T) {
	s := dbtest.SeedInvoiceLog(t)

	llm := agenttest.NewScriptedLLM(
		agenttest.Calls(agenttest.Call("get_process_summary", `{}`)),
		agenttest.Calls(agenttest.Call("get_step_stats", `{"activity":"Manager review"}`)),
		agenttest.Text("Manager review is the biggest delay, especially for invoices that arrive on Friday."),
	)
	a, err := agent.New(llm, agent.ProcessTools(s.Store, nil), s.Store, slog.New(slog.DiscardHandler), agent.DefaultConfig())
	if err != nil {
		t.Fatalf("agent.New() error: %v", err)
	}
	api := httptest.NewServer(httpapi.NewServer(httpapi.Deps{
		Logger: slog.New(slog.DiscardHandler), Logs: s.Store, Agent: a,
	}).Handler())
	t.Cleanup(api.Close)

	body, err := json.Marshal(map[string]any{"log_id": s.LogID, "question": "Where is the biggest delay?", "session_id": "e2e"})
	if err != nil {
		t.Fatalf("encoding request: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, api.URL+"/api/ask", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "finance-manager")

	var ans agent.Answer
	do(t, req, http.StatusOK, &ans)

	if !strings.Contains(ans.Answer, "Manager review") {
		t.Errorf("answer = %q", ans.Answer)
	}
	if len(ans.ToolCalls) != 2 || ans.ToolCalls[0].Name != "get_process_summary" || ans.ToolCalls[1].Name != "get_step_stats" {
		t.Fatalf("tool calls = %+v, want the summary then the step stats", ans.ToolCalls)
	}
	if !strings.HasPrefix(ans.ToolCalls[1].ResultSummary, "Manager review: avg wait") {
		t.Errorf("step stats summary = %q", ans.ToolCalls[1].ResultSummary)
	}
	if len(ans.Sources) != 1 || ans.Sources[0].Kind != "discovery_run" {
		t.Errorf("sources = %+v, want the discovery run once", ans.Sources)
	}

	// The real tool output reached the model: Friday's wait was in the result.
	reqs := llm.Requests()
	last := reqs[len(reqs)-1].Messages
	result := string(last[len(last)-1].ToolResults[0].Content)
	if !strings.Contains(result, `"Friday"`) || !strings.Contains(result, `"repeat_occurrences":575`) {
		t.Errorf("tool result sent to the model lacks the expected numbers: %.300s", result)
	}

	// Every call and the answer are in the audit log, labeled with the actor.
	var calls, answers int
	if err := s.Pool.QueryRow(t.Context(), `
		SELECT count(*) FILTER (WHERE action = 'agent.tool_call'),
		       count(*) FILTER (WHERE action = 'agent.answer')
		FROM audit_log WHERE actor = 'finance-manager'`).Scan(&calls, &answers); err != nil {
		t.Fatalf("reading audit log: %v", err)
	}
	if calls != 2 || answers != 1 {
		t.Errorf("audit log has %d tool calls and %d answers, want 2 and 1", calls, answers)
	}
}
