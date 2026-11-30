// Package agent answers questions about a process by letting a language
// model call tools that query the database. The rules that matter (which
// tools exist, valid arguments, the tool-call limit, the timeout, the audit
// trail, no answer without data) are enforced here in Go, not left to the
// prompt.
package agent

import (
	"context"
	"encoding/json"
)

// LLM is the language model the agent talks to. It is defined here, where
// it is used, so tests can pass a fake that returns scripted replies. The
// Gemini adapter (Phase 4b) implements it.
type LLM interface {
	Generate(ctx context.Context, req Request) (Reply, error)
}

// Request is one call to the model: the instructions, the conversation so
// far and the tools it may call. Tools is empty when the model must answer
// without calling any more.
type Request struct {
	System   string
	Messages []Message
	Tools    []ToolSpec
}

// Role says who a message is from.
type Role string

// Message roles.
const (
	RoleUser  Role = "user"  // the person asking (or the agent's own reminders)
	RoleModel Role = "model" // the model's text or tool calls
	RoleTool  Role = "tool"  // results of tool calls, sent back to the model
)

// Message is one turn of the conversation. Depending on the role it holds
// text, tool calls or tool results.
type Message struct {
	Role        Role
	Text        string
	ToolCalls   []ToolCall
	ToolResults []ToolResult
}

// ToolCall is the model asking to run a tool.
type ToolCall struct {
	ID   string // optional; some models use it to match results to calls
	Name string
	Args json.RawMessage // a JSON object, exactly as the model produced it
	// Signature is opaque provider data that must be sent back unchanged
	// with the call on the next request (Gemini's "thought signature").
	Signature []byte
}

// ToolResult is what a tool returned, as a JSON object.
type ToolResult struct {
	CallID  string
	Name    string
	Content json.RawMessage
}

// Reply is the model's answer to a Request: either final text or tool calls.
type Reply struct {
	Text      string
	ToolCalls []ToolCall
}

// ToolSpec tells the model what a tool does and what arguments it takes.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any // JSON Schema of the arguments; nil if there are none
}
