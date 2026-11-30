package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/agent/agenttest"
	"github.com/ketki-mude/processlens/internal/store"
)

// fakeAudit records audit entries; err makes every append fail.
type fakeAudit struct {
	mu      sync.Mutex
	entries []store.AuditEntry
	err     error
}

func (f *fakeAudit) AppendAudit(_ context.Context, e store.AuditEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.entries = append(f.entries, e)
	return nil
}

func (f *fakeAudit) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.entries {
		out = append(out, e.Action)
	}
	return out
}

// echoTool returns its "text" argument and the log ID the server bound,
// and counts how often it ran.
type echoTool struct {
	mu   sync.Mutex
	runs int
	err  error // returned as a real (non-argument) failure
}

func (e *echoTool) tool() agent.Tool {
	return agent.Tool{
		Spec: agent.ToolSpec{Name: "echo", Description: "Echoes text."},
		Run: func(_ context.Context, env agent.ToolEnv, args json.RawMessage) (agent.ToolOutput, error) {
			var a struct {
				Text *string `json:"text"`
			}
			if err := json.Unmarshal(args, &a); err != nil || a.Text == nil {
				return agent.ToolOutput{}, &agent.ArgError{Message: "text must be a string"}
			}
			e.mu.Lock()
			e.runs++
			e.mu.Unlock()
			if e.err != nil {
				return agent.ToolOutput{}, e.err
			}
			return agent.ToolOutput{
				Result:  map[string]any{"echo": *a.Text, "log_id": env.LogID},
				Summary: "echoed " + *a.Text,
				Sources: []agent.Source{{Kind: "test", ID: "1"}},
			}, nil
		},
	}
}

func (e *echoTool) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runs
}

func newAgent(t *testing.T, llm agent.LLM, audit agent.AuditLog, cfg agent.Config, tools ...agent.Tool) *agent.Agent {
	t.Helper()
	a, err := agent.New(llm, tools, audit, slog.New(slog.DiscardHandler), cfg)
	if err != nil {
		t.Fatalf("agent.New() error: %v", err)
	}
	return a
}

var question = agent.Question{LogID: 42, Text: "What happens?", SessionID: "s1", Actor: "tester"}

func TestAskRunsToolsAndAnswers(t *testing.T) {
	llm := agenttest.NewScriptedLLM(
		agenttest.Calls(agenttest.Call("echo", `{"text":"hi"}`)),
		agenttest.Text("The answer is hi."),
	)
	audit := &fakeAudit{}
	echo := &echoTool{}

	ans, err := newAgent(t, llm, audit, agent.DefaultConfig(), echo.tool()).Ask(t.Context(), question)
	if err != nil {
		t.Fatalf("Ask() error: %v", err)
	}

	if ans.Answer != "The answer is hi." {
		t.Errorf("answer = %q", ans.Answer)
	}
	if len(ans.ToolCalls) != 1 || ans.ToolCalls[0].Status != agent.StatusOK || ans.ToolCalls[0].ResultSummary != "echoed hi" {
		t.Errorf("tool calls = %+v, want one ok call summarized as %q", ans.ToolCalls, "echoed hi")
	}
	if len(ans.Sources) != 1 || ans.Sources[0] != (agent.Source{Kind: "test", ID: "1"}) {
		t.Errorf("sources = %+v", ans.Sources)
	}
	if got := strings.Join(audit.actions(), ","); got != "agent.tool_call,agent.answer" {
		t.Errorf("audit actions = %s, want agent.tool_call,agent.answer", got)
	}
	if audit.entries[0].Actor != "tester" {
		t.Errorf("audit actor = %q, want tester", audit.entries[0].Actor)
	}

	// The second request carries the tool result back to the model, and the
	// log ID inside it came from the question, not the model.
	reqs := llm.Requests()
	if len(reqs) != 2 {
		t.Fatalf("model was called %d times, want 2", len(reqs))
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if last.Role != agent.RoleTool || len(last.ToolResults) != 1 ||
		string(last.ToolResults[0].Content) != `{"echo":"hi","log_id":42}` {
		t.Errorf("last message = %+v, want the echo result for log 42", last)
	}
	if len(reqs[0].Tools) != 1 || reqs[0].System == "" {
		t.Errorf("first request should offer the tool and carry the system prompt: %+v", reqs[0])
	}
}

func TestAskRejectsInvalidArguments(t *testing.T) {
	llm := agenttest.NewScriptedLLM(
		agenttest.Calls(agenttest.Call("echo", `{"text":5}`)),
		agenttest.Text("Sorry."),
	)
	audit := &fakeAudit{}
	echo := &echoTool{}

	ans, err := newAgent(t, llm, audit, agent.DefaultConfig(), echo.tool()).Ask(t.Context(), question)
	if err != nil {
		t.Fatalf("Ask() error: %v", err)
	}

	if len(ans.ToolCalls) != 1 || ans.ToolCalls[0].Status != agent.StatusInvalidArgs {
		t.Fatalf("tool calls = %+v, want one invalid_arguments call", ans.ToolCalls)
	}
	result := lastToolResult(t, llm)
	if !strings.Contains(string(result), "text must be a string") {
		t.Errorf("model got %s, want the validation message", result)
	}
	if echo.count() != 0 {
		t.Errorf("tool body ran %d times, want 0", echo.count())
	}
	if got := audit.entries[0].Details.(map[string]any)["status"]; got != agent.StatusInvalidArgs {
		t.Errorf("audited status = %v, want invalid_arguments", got)
	}
}

func TestAskRejectsUnknownTools(t *testing.T) {
	llm := agenttest.NewScriptedLLM(
		agenttest.Calls(agenttest.Call("drop_all_tables", `{}`)),
		agenttest.Text("I can't do that."),
	)
	audit := &fakeAudit{}

	ans, err := newAgent(t, llm, audit, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
	if err != nil {
		t.Fatalf("Ask() error: %v", err)
	}

	if len(ans.ToolCalls) != 1 || ans.ToolCalls[0].Status != agent.StatusUnknownTool {
		t.Fatalf("tool calls = %+v, want one unknown_tool call", ans.ToolCalls)
	}
	if result := lastToolResult(t, llm); !strings.Contains(string(result), `unknown tool \"drop_all_tables\"`) {
		t.Errorf("model got %s, want an unknown-tool error", result)
	}
	if got := strings.Join(audit.actions(), ","); got != "agent.tool_call,agent.answer" {
		t.Errorf("rejected call was not audited: %s", got)
	}
}

func TestAskEnforcesToolCallLimit(t *testing.T) {
	four := agenttest.Calls(
		agenttest.Call("echo", `{"text":"1"}`), agenttest.Call("echo", `{"text":"2"}`),
		agenttest.Call("echo", `{"text":"3"}`), agenttest.Call("echo", `{"text":"4"}`),
	)

	t.Run("calls beyond the limit are not run and the model must answer", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(four, four, agenttest.Text("Final answer."))
		echo := &echoTool{}

		ans, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), echo.tool()).Ask(t.Context(), question)
		if err != nil {
			t.Fatalf("Ask() error: %v", err)
		}

		if echo.count() != 6 {
			t.Errorf("tool ran %d times, want 6", echo.count())
		}
		var limited int
		for _, c := range ans.ToolCalls {
			if c.Status == agent.StatusLimitReached {
				limited++
			}
		}
		if len(ans.ToolCalls) != 8 || limited != 2 {
			t.Errorf("records = %d with %d limit_reached, want 8 with 2", len(ans.ToolCalls), limited)
		}
		reqs := llm.Requests()
		final := reqs[len(reqs)-1]
		if len(final.Tools) != 0 || !strings.Contains(final.System, "tool-call limit") {
			t.Errorf("final request offers %d tools; system prompt mentions the limit: %v",
				len(final.Tools), strings.Contains(final.System, "tool-call limit"))
		}
		if ans.Answer != "Final answer." {
			t.Errorf("answer = %q", ans.Answer)
		}
	})

	t.Run("a model that keeps asking gets a fixed answer", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(four, four, four)

		ans, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
		if err != nil {
			t.Fatalf("Ask() error: %v", err)
		}
		if !strings.Contains(ans.Answer, "limit") {
			t.Errorf("answer = %q, want the fixed limit message", ans.Answer)
		}
	})
}

func TestAskTimeout(t *testing.T) {
	llm := agenttest.NewScriptedLLM()
	llm.Block = true
	cfg := agent.Config{MaxToolCalls: 6, Timeout: 50 * time.Millisecond}

	start := time.Now()
	_, err := newAgent(t, llm, &fakeAudit{}, cfg, (&echoTool{}).tool()).Ask(t.Context(), question)

	if !errors.Is(err, agent.ErrTimeout) {
		t.Errorf("Ask() error = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Ask() took %v; the timeout should stop it after about 50ms", elapsed)
	}
}

func TestAskRequiresToolUse(t *testing.T) {
	t.Run("an answer without any tool call is replaced", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(
			agenttest.Text("Invoices take 3 days."), // made up
			agenttest.Text("Really, 3 days."),       // still made up after the reminder
		)
		ans, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
		if err != nil {
			t.Fatalf("Ask() error: %v", err)
		}
		if strings.Contains(ans.Answer, "3 days") || !strings.Contains(ans.Answer, "couldn't find") {
			t.Errorf("answer = %q, want the fixed not-found answer", ans.Answer)
		}
		reqs := llm.Requests()
		reminder := reqs[1].Messages[len(reqs[1].Messages)-1]
		if reminder.Role != agent.RoleUser || !strings.Contains(reminder.Text, "without calling any tool") {
			t.Errorf("second request should end with the reminder, got %+v", reminder)
		}
	})

	t.Run("after the reminder the model uses a tool", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(
			agenttest.Text("Guessing."),
			agenttest.Calls(agenttest.Call("echo", `{"text":"data"}`)),
			agenttest.Text("Based on the data."),
		)
		ans, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
		if err != nil {
			t.Fatalf("Ask() error: %v", err)
		}
		if ans.Answer != "Based on the data." || len(ans.ToolCalls) != 1 {
			t.Errorf("answer = %q with %d tool calls", ans.Answer, len(ans.ToolCalls))
		}
	})
}

func TestAskFailures(t *testing.T) {
	t.Run("model error", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM()
		llm.Err = errors.New("quota exceeded")
		_, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
		if !errors.Is(err, agent.ErrModel) || !strings.Contains(err.Error(), "quota exceeded") {
			t.Errorf("Ask() error = %v, want ErrModel wrapping the cause", err)
		}
	})

	t.Run("audit failure stops the agent", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(agenttest.Calls(agenttest.Call("echo", `{"text":"x"}`)), agenttest.Text("done"))
		audit := &fakeAudit{err: errors.New("database down")}
		_, err := newAgent(t, llm, audit, agent.DefaultConfig(), (&echoTool{}).tool()).Ask(t.Context(), question)
		if err == nil || !strings.Contains(err.Error(), "audit log") {
			t.Errorf("Ask() error = %v, want an audit log failure", err)
		}
		if len(llm.Requests()) != 1 {
			t.Errorf("model was called again after the audit failed")
		}
	})

	t.Run("a tool failure stops the agent", func(t *testing.T) {
		llm := agenttest.NewScriptedLLM(agenttest.Calls(agenttest.Call("echo", `{"text":"x"}`)), agenttest.Text("done"))
		echo := &echoTool{err: errors.New("connection reset")}
		_, err := newAgent(t, llm, &fakeAudit{}, agent.DefaultConfig(), echo.tool()).Ask(t.Context(), question)
		if err == nil || !strings.Contains(err.Error(), "connection reset") {
			t.Errorf("Ask() error = %v, want the tool failure", err)
		}
	})

	t.Run("duplicate tool names are refused", func(t *testing.T) {
		echo := (&echoTool{}).tool()
		if _, err := agent.New(agenttest.NewScriptedLLM(), []agent.Tool{echo, echo}, &fakeAudit{}, slog.New(slog.DiscardHandler), agent.DefaultConfig()); err == nil {
			t.Error("agent.New() accepted two tools with the same name")
		}
	})
}

// lastToolResult returns the content of the last tool result sent to the model.
func lastToolResult(t *testing.T, llm *agenttest.ScriptedLLM) json.RawMessage {
	t.Helper()
	reqs := llm.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		msgs := reqs[i].Messages
		for j := len(msgs) - 1; j >= 0; j-- {
			if len(msgs[j].ToolResults) > 0 {
				return msgs[j].ToolResults[len(msgs[j].ToolResults)-1].Content
			}
		}
	}
	t.Fatal("no tool result was sent to the model")
	return nil
}
