// Package agenttest provides a scripted fake LLM for tests, in the spirit
// of net/http/httptest.
package agenttest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/ketki-mude/processlens/internal/agent"
)

// ErrScriptEnded is returned when the agent asks for more replies than the
// test scripted, so a test fails loudly instead of hanging or guessing.
var ErrScriptEnded = errors.New("agenttest: no scripted replies left")

// ScriptedLLM returns its replies in order and records every request.
type ScriptedLLM struct {
	mu       sync.Mutex
	replies  []agent.Reply
	requests []agent.Request

	// Block makes Generate wait until its context ends (to test timeouts).
	Block bool
	// Err, if set, is returned by every call (to test model failures).
	Err error
}

// NewScriptedLLM returns a fake that answers with replies, in order.
func NewScriptedLLM(replies ...agent.Reply) *ScriptedLLM {
	return &ScriptedLLM{replies: replies}
}

// Generate implements agent.LLM.
func (s *ScriptedLLM) Generate(ctx context.Context, req agent.Request) (agent.Reply, error) {
	s.mu.Lock()
	// Copy the messages: the agent keeps appending to its own slice.
	req.Messages = slices.Clone(req.Messages)
	s.requests = append(s.requests, req)
	block, err := s.Block, s.Err
	var reply agent.Reply
	if len(s.replies) > 0 {
		reply, s.replies = s.replies[0], s.replies[1:]
	} else if err == nil {
		err = ErrScriptEnded
	}
	s.mu.Unlock()

	if block {
		<-ctx.Done()
		return agent.Reply{}, ctx.Err()
	}
	if err != nil {
		return agent.Reply{}, err
	}
	return reply, nil
}

// Requests returns every request the agent sent, in order.
func (s *ScriptedLLM) Requests() []agent.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Call builds a tool call with JSON arguments, e.g. Call("get_findings", `{}`).
func Call(name, args string) agent.ToolCall {
	return agent.ToolCall{Name: name, Args: json.RawMessage(args)}
}

// Calls builds a reply that asks for the given tool calls.
func Calls(calls ...agent.ToolCall) agent.Reply {
	return agent.Reply{ToolCalls: calls}
}

// Text builds a final text reply.
func Text(text string) agent.Reply {
	return agent.Reply{Text: text}
}
