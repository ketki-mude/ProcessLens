// Package gemini connects the agent to Google's Gemini API. Client
// implements agent.LLM (chat with function calling) and agent.Embedder.
package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genai"

	"github.com/ketki-mude/processlens/internal/agent"
)

// QueryPrefix tells gemini-embedding-2 that a text is a search query. That
// model takes the task as a text prefix instead of a task-type setting; the
// spec worker embeds passages with the matching document prefix.
const QueryPrefix = "task: search result | query: "

// Config configures a Client. Model names come from the environment
// (GEMINI_MODEL, GEMINI_EMBED_MODEL), never from code.
type Config struct {
	APIKey     string
	Model      string // chat model
	EmbedModel string // embedding model; empty disables Embed
	EmbedDim   int    // embedding size; must match the database column
	// BaseURL overrides Google's endpoint (tests point it at a fake server).
	BaseURL string
	// Attempts is the total number of tries for retryable errors (408, 429,
	// 5xx), using the SDK's backoff. Zero means 3.
	Attempts int
	// ThinkingLevel ("minimal", "low", "medium", "high") limits how long the
	// model reasons before answering. Empty sends no setting (for models
	// that don't support it).
	ThinkingLevel string
}

// Client talks to the Gemini API.
type Client struct {
	client *genai.Client
	cfg    Config
}

// New returns a Client. It does not contact the API.
func New(ctx context.Context, cfg Config) (*Client, error) {
	switch {
	case cfg.APIKey == "":
		return nil, errors.New("an API key is required")
	case cfg.Model == "":
		return nil, errors.New("a model name is required")
	case cfg.EmbedModel != "" && cfg.EmbedDim <= 0:
		return nil, errors.New("an embedding size is required with an embedding model")
	}

	attempts := int32(cfg.Attempts)
	if attempts == 0 {
		attempts = 3
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  cfg.APIKey,
		Backend: genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{
			BaseURL: cfg.BaseURL,
			RetryOptions: &genai.HTTPRetryOptions{
				Attempts:     &attempts,
				InitialDelay: genai.Ptr(1.0),
				MaxDelay:     genai.Ptr(4.0),
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("creating Gemini client: %w", err)
	}
	return &Client{client: client, cfg: cfg}, nil
}

// Generate implements agent.LLM.
func (c *Client) Generate(ctx context.Context, req agent.Request) (agent.Reply, error) {
	contents, err := toContents(req.Messages)
	if err != nil {
		return agent.Reply{}, err
	}
	// Temperature is left at the model default: Google advises against
	// lowering it for Gemini 3 and later models.
	config := &genai.GenerateContentConfig{Tools: toTools(req.Tools)}
	if c.cfg.ThinkingLevel != "" {
		// Tool-grounded answers need little reasoning; a lower level keeps
		// each round trip short enough for the agent's 30s limit.
		config.ThinkingConfig = &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevel(strings.ToUpper(c.cfg.ThinkingLevel))}
	}
	if req.System != "" {
		config.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: req.System}}}
	}

	resp, err := c.client.Models.GenerateContent(ctx, c.cfg.Model, contents, config)
	if err != nil {
		return agent.Reply{}, fmt.Errorf("calling %s: %w", c.cfg.Model, err)
	}
	return fromResponse(resp)
}

// Embed implements agent.Embedder: it embeds a search query.
func (c *Client) Embed(ctx context.Context, text string) ([]float32, error) {
	if c.cfg.EmbedModel == "" {
		return nil, errors.New("no embedding model is configured")
	}
	dim := int32(c.cfg.EmbedDim)
	resp, err := c.client.Models.EmbedContent(ctx, c.cfg.EmbedModel,
		[]*genai.Content{{Parts: []*genai.Part{{Text: QueryPrefix + text}}}},
		&genai.EmbedContentConfig{OutputDimensionality: &dim})
	if err != nil {
		return nil, fmt.Errorf("embedding with %s: %w", c.cfg.EmbedModel, err)
	}
	if len(resp.Embeddings) == 0 {
		return nil, fmt.Errorf("%s returned no embedding", c.cfg.EmbedModel)
	}
	values := resp.Embeddings[0].Values
	if len(values) != c.cfg.EmbedDim {
		return nil, fmt.Errorf("%s returned %d dimensions, want %d", c.cfg.EmbedModel, len(values), c.cfg.EmbedDim)
	}
	return values, nil
}

// toTools declares the agent's tools as Gemini functions. Parameters are
// passed as plain JSON Schema.
func toTools(specs []agent.ToolSpec) []*genai.Tool {
	if len(specs) == 0 {
		return nil
	}
	decls := make([]*genai.FunctionDeclaration, len(specs))
	for i, s := range specs {
		decls[i] = &genai.FunctionDeclaration{Name: s.Name, Description: s.Description}
		if s.Parameters != nil {
			decls[i].ParametersJsonSchema = s.Parameters
		}
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

// toContents converts the agent's conversation into Gemini contents. Tool
// results go back as "user" turns holding function responses, as the API
// expects, and each call carries its thought signature.
func toContents(msgs []agent.Message) ([]*genai.Content, error) {
	contents := make([]*genai.Content, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case agent.RoleUser:
			contents = append(contents, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: m.Text}}})

		case agent.RoleModel:
			c := &genai.Content{Role: genai.RoleModel}
			if m.Text != "" {
				c.Parts = append(c.Parts, &genai.Part{Text: m.Text})
			}
			for _, call := range m.ToolCalls {
				args, err := toObject(call.Args, "args")
				if err != nil {
					return nil, fmt.Errorf("tool call %s: %w", call.Name, err)
				}
				c.Parts = append(c.Parts, &genai.Part{
					FunctionCall:     &genai.FunctionCall{ID: call.ID, Name: call.Name, Args: args},
					ThoughtSignature: call.Signature,
				})
			}
			if len(c.Parts) == 0 {
				// The API rejects empty turns; keep the turn so roles still alternate.
				c.Parts = []*genai.Part{{Text: "(no reply)"}}
			}
			contents = append(contents, c)

		case agent.RoleTool:
			c := &genai.Content{Role: genai.RoleUser}
			for _, r := range m.ToolResults {
				response, err := toObject(r.Content, "result")
				if err != nil {
					return nil, fmt.Errorf("result of %s: %w", r.Name, err)
				}
				c.Parts = append(c.Parts, &genai.Part{
					FunctionResponse: &genai.FunctionResponse{ID: r.CallID, Name: r.Name, Response: response},
				})
			}
			contents = append(contents, c)

		default:
			return nil, fmt.Errorf("unknown message role %q", m.Role)
		}
	}
	return contents, nil
}

// toObject decodes JSON into a map. Gemini needs objects for function
// arguments and responses, so anything else is wrapped as {key: value}.
func toObject(raw json.RawMessage, key string) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("decoding JSON: %w", err)
	}
	if obj, ok := v.(map[string]any); ok {
		return obj, nil
	}
	return map[string]any{key: v}, nil
}

// fromResponse extracts text and tool calls from the first candidate.
func fromResponse(resp *genai.GenerateContentResponse) (agent.Reply, error) {
	if resp == nil || len(resp.Candidates) == 0 {
		return agent.Reply{}, errors.New("the model returned no candidates (the prompt may have been blocked)")
	}
	cand := resp.Candidates[0]
	if cand.Content == nil {
		return agent.Reply{}, fmt.Errorf("the model returned an empty reply (finish reason %q)", cand.FinishReason)
	}

	var reply agent.Reply
	var text strings.Builder
	for _, p := range cand.Content.Parts {
		switch {
		case p.FunctionCall != nil:
			args, err := json.Marshal(p.FunctionCall.Args)
			if err != nil {
				return agent.Reply{}, fmt.Errorf("encoding arguments of %s: %w", p.FunctionCall.Name, err)
			}
			reply.ToolCalls = append(reply.ToolCalls, agent.ToolCall{
				ID: p.FunctionCall.ID, Name: p.FunctionCall.Name, Args: args, Signature: p.ThoughtSignature,
			})
		case p.Thought:
			// A summary of the model's reasoning, not part of the answer.
		default:
			text.WriteString(p.Text)
		}
	}
	reply.Text = text.String()
	return reply, nil
}
