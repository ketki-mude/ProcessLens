package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// Tool is something the model may call. Run receives the arguments exactly
// as the model sent them and must validate them.
type Tool struct {
	Spec ToolSpec
	Run  func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error)
}

// ToolEnv is what the server, not the model, decides for a tool call. The
// log a question is about comes from the HTTP request, so the model can't
// make a tool read a different log by putting another ID in its arguments.
type ToolEnv struct {
	LogID int64
	Actor string
}

// ToolOutput is a tool's successful result.
type ToolOutput struct {
	Result  any      // JSON-encodable object sent back to the model
	Summary string   // one line for the response and the audit log
	Sources []Source // where the data came from
}

// Source points at the data an answer is based on.
type Source struct {
	Kind string `json:"kind"` // "discovery_run", "spec_chunk", "spec_change_proposal" or "event_log"
	ID   string `json:"id"`
}

// ArgError means the model sent arguments a tool can't use. The message is
// sent back to the model so it can correct itself; it is not a server error.
type ArgError struct {
	Message string
}

func (e *ArgError) Error() string { return e.Message }

// argErrorf builds an *ArgError with a formatted message.
func argErrorf(format string, args ...any) error {
	return &ArgError{Message: fmt.Sprintf(format, args...)}
}

// decodeArgs strictly decodes a tool's JSON arguments into dst: unknown
// fields and wrong types are rejected with an *ArgError.
func decodeArgs(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return argErrorf("invalid arguments: %v", err)
	}
	return nil
}
