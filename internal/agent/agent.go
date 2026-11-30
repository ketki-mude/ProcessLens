package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/ketki-mude/processlens/internal/store"
)

// Errors Ask can return. The HTTP layer maps them to status codes.
var (
	// ErrTimeout means the agent didn't finish within Config.Timeout.
	ErrTimeout = errors.New("the agent did not finish in time")
	// ErrModel means the language model failed (network, quota, bad reply).
	ErrModel = errors.New("the language model failed")
)

// AuditLog records what the agent does. *store.Store satisfies it.
type AuditLog interface {
	AppendAudit(ctx context.Context, e store.AuditEntry) error
}

// Config holds the agent's limits.
type Config struct {
	MaxToolCalls int           // tool calls allowed per question
	Timeout      time.Duration // overall time allowed per question
}

// DefaultConfig returns the limits from the brief: 6 tool calls, 30 seconds.
func DefaultConfig() Config {
	return Config{MaxToolCalls: 6, Timeout: 30 * time.Second}
}

// Agent answers questions using an LLM and a fixed set of tools.
type Agent struct {
	llm    LLM
	tools  map[string]Tool
	specs  []ToolSpec // offered to the model, in a stable order
	audit  AuditLog
	logger *slog.Logger
	cfg    Config
}

// New returns an Agent. Tool names must be unique.
func New(llm LLM, tools []Tool, audit AuditLog, logger *slog.Logger, cfg Config) (*Agent, error) {
	a := &Agent{llm: llm, tools: make(map[string]Tool, len(tools)), audit: audit, logger: logger, cfg: cfg}
	for _, t := range tools {
		if _, dup := a.tools[t.Spec.Name]; dup {
			return nil, fmt.Errorf("duplicate tool name %q", t.Spec.Name)
		}
		a.tools[t.Spec.Name] = t
		a.specs = append(a.specs, t.Spec)
	}
	return a, nil
}

// Question is what the HTTP layer passes to Ask.
type Question struct {
	LogID     int64
	Text      string
	SessionID string
	Actor     string
}

// Answer is the agent's reply, including the decision trail.
type Answer struct {
	Answer    string           `json:"answer"`
	ToolCalls []ToolCallRecord `json:"tool_calls"`
	Sources   []Source         `json:"sources"`
}

// Tool call outcomes, as shown in ToolCallRecord.Status.
const (
	StatusOK           = "ok"
	StatusInvalidArgs  = "invalid_arguments"
	StatusUnknownTool  = "unknown_tool"
	StatusLimitReached = "limit_reached" // requested after the limit; not run
)

// ToolCallRecord describes one tool call the model made.
type ToolCallRecord struct {
	Name          string          `json:"name"`
	Args          json.RawMessage `json:"args"`
	Status        string          `json:"status"`
	ResultSummary string          `json:"result_summary"`
	Result        json.RawMessage `json:"result"` // exactly what the model was given
}

// Ask answers one question. The loop is: send the conversation to the
// model; if it asks for tools, run them (within the limits) and send the
// results back; stop when it answers in text.
func (a *Agent) Ask(ctx context.Context, q Question) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()

	t := &turn{agent: a, question: q, messages: []Message{{Role: RoleUser, Text: q.Text}}}
	remindedToUseTools := false

	for {
		limitReached := t.calls >= a.cfg.MaxToolCalls
		req := Request{System: systemPrompt, Messages: t.messages, Tools: a.specs}
		if limitReached {
			// Offer no tools and say why; the model must answer now.
			req.System += "\n\n" + limitReachedNote
			req.Tools = nil
		}

		reply, err := a.llm.Generate(ctx, req)
		if err != nil {
			return Answer{}, a.classify(ctx, fmt.Errorf("%w: %w", ErrModel, err))
		}

		if len(reply.ToolCalls) == 0 {
			// Rule: no answer without data. Remind the model once, then give
			// a fixed answer instead of anything it made up.
			if t.calls == 0 && !remindedToUseTools {
				remindedToUseTools = true
				t.messages = append(t.messages,
					Message{Role: RoleModel, Text: reply.Text},
					Message{Role: RoleUser, Text: noToolsReminder})
				continue
			}
			text := strings.TrimSpace(reply.Text)
			if t.calls == 0 || text == "" {
				text = answerNoData
			}
			return t.finish(ctx, text)
		}

		if limitReached {
			// No tools were offered, yet the model asked for one.
			return t.finish(ctx, answerLimitReached)
		}

		if err := t.runCalls(ctx, reply.ToolCalls); err != nil {
			return Answer{}, a.classify(ctx, err)
		}
	}
}

// classify turns a context deadline into ErrTimeout, whatever failed first.
func (a *Agent) classify(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w (limit %s): %w", ErrTimeout, a.cfg.Timeout, err)
	}
	return err
}

// turn is the state of answering one question.
type turn struct {
	agent    *Agent
	question Question
	messages []Message
	records  []ToolCallRecord
	sources  []Source
	calls    int // tool calls that counted toward the limit (run or rejected)
}

// runCalls handles one batch of tool calls from the model and adds the
// results to the conversation. Every call gets a result, so the model can
// match them up, but only calls within the limit are run.
func (t *turn) runCalls(ctx context.Context, calls []ToolCall) error {
	t.messages = append(t.messages, Message{Role: RoleModel, ToolCalls: calls})

	results := make([]ToolResult, 0, len(calls))
	for _, call := range calls {
		var (
			rec     ToolCallRecord
			content json.RawMessage
			sources []Source
			err     error
		)
		if t.calls >= t.agent.cfg.MaxToolCalls {
			rec = ToolCallRecord{Name: call.Name, Args: validJSON(call.Args), Status: StatusLimitReached,
				ResultSummary: fmt.Sprintf("not run: the limit of %d tool calls was reached", t.agent.cfg.MaxToolCalls)}
			content = errorJSON(rec.ResultSummary)
		} else {
			t.calls++
			rec, content, sources, err = t.runOne(ctx, call)
			if err != nil {
				return err
			}
		}

		// Rule: every tool call and its result go into the audit log, before
		// the model sees the result. If that fails, stop: no unrecorded calls.
		if err := t.agent.audit.AppendAudit(ctx, store.AuditEntry{
			Actor:  t.question.Actor,
			Action: "agent.tool_call",
			Details: map[string]any{
				"log_id":     t.question.LogID,
				"session_id": t.question.SessionID,
				"question":   t.question.Text,
				"tool":       rec.Name,
				"args":       rec.Args,
				"status":     rec.Status,
				"summary":    rec.ResultSummary,
				"result":     content,
			},
		}); err != nil {
			return fmt.Errorf("recording tool call in the audit log: %w", err)
		}

		rec.Result = content
		t.records = append(t.records, rec)
		t.sources = append(t.sources, sources...)
		results = append(results, ToolResult{CallID: call.ID, Name: call.Name, Content: content})
	}

	t.messages = append(t.messages, Message{Role: RoleTool, ToolResults: results})
	return nil
}

// runOne runs a single tool call. Unknown tools and invalid arguments are
// rejected with a message for the model; only real failures return an error.
func (t *turn) runOne(ctx context.Context, call ToolCall) (ToolCallRecord, json.RawMessage, []Source, error) {
	rec := ToolCallRecord{Name: call.Name, Args: validJSON(call.Args)}

	tool, ok := t.agent.tools[call.Name]
	if !ok {
		rec.Status = StatusUnknownTool
		rec.ResultSummary = "rejected: unknown tool"
		return rec, errorJSON(fmt.Sprintf("unknown tool %q; available tools: %s", call.Name, strings.Join(t.agent.toolNames(), ", "))), nil, nil
	}

	env := ToolEnv{LogID: t.question.LogID, Actor: t.question.Actor}
	out, err := tool.Run(ctx, env, call.Args)
	var argErr *ArgError
	switch {
	case errors.As(err, &argErr):
		rec.Status = StatusInvalidArgs
		rec.ResultSummary = "rejected: " + argErr.Message
		return rec, errorJSON(argErr.Message), nil, nil
	case err != nil:
		return rec, nil, nil, fmt.Errorf("running tool %s: %w", call.Name, err)
	}

	content, err := json.Marshal(out.Result)
	if err != nil {
		return rec, nil, nil, fmt.Errorf("encoding result of tool %s: %w", call.Name, err)
	}
	rec.Status = StatusOK
	rec.ResultSummary = out.Summary
	return rec, content, out.Sources, nil
}

// finish records the final answer and builds the response.
func (t *turn) finish(ctx context.Context, text string) (Answer, error) {
	answer := Answer{
		Answer:    text,
		ToolCalls: append([]ToolCallRecord{}, t.records...), // [] rather than null in JSON
		Sources:   uniqueSources(t.sources),
	}
	if err := t.agent.audit.AppendAudit(ctx, store.AuditEntry{
		Actor:  t.question.Actor,
		Action: "agent.answer",
		Details: map[string]any{
			"log_id":     t.question.LogID,
			"session_id": t.question.SessionID,
			"question":   t.question.Text,
			"answer":     text,
			"tool_calls": len(t.records),
		},
	}); err != nil {
		return Answer{}, t.agent.classify(ctx, fmt.Errorf("recording answer in the audit log: %w", err))
	}
	return answer, nil
}

func (a *Agent) toolNames() []string {
	names := make([]string, 0, len(a.specs))
	for _, s := range a.specs {
		names = append(names, s.Name)
	}
	return names
}

// errorJSON builds the {"error": "..."} result sent to the model.
func errorJSON(message string) json.RawMessage {
	b, err := json.Marshal(map[string]string{"error": message})
	if err != nil {
		// Marshaling a map of strings can't fail; keep a valid fallback anyway.
		return json.RawMessage(`{"error":"internal error"}`)
	}
	return b
}

// validJSON returns raw if it is valid JSON, "{}" if it is empty, and the
// text as a JSON string otherwise, so records always encode.
func validJSON(raw json.RawMessage) json.RawMessage {
	switch {
	case len(raw) == 0:
		return json.RawMessage("{}")
	case json.Valid(raw):
		return raw
	default:
		b, err := json.Marshal(string(raw))
		if err != nil {
			return json.RawMessage("{}")
		}
		return b
	}
}

// uniqueSources removes duplicates, keeping first-seen order.
func uniqueSources(sources []Source) []Source {
	out := []Source{}
	for _, s := range sources {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
