package gemini_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/gemini"
)

// fakeGemini imitates the two Gemini REST endpoints the client uses and
// records the request bodies it receives.
type fakeGemini struct {
	mu       sync.Mutex
	bodies   []map[string]any
	paths    []string
	status   int
	response string
}

func (f *fakeGemini) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request is not JSON: %s", raw)
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.paths = append(f.paths, r.URL.Path)
		status := f.status
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, f.response)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newClient(t *testing.T, baseURL string) *gemini.Client {
	t.Helper()
	c, err := gemini.New(t.Context(), gemini.Config{
		APIKey: "test-key", Model: "test-model", EmbedModel: "test-embed", EmbedDim: 4,
		BaseURL: baseURL, Attempts: 1,
	})
	if err != nil {
		t.Fatalf("gemini.New() error: %v", err)
	}
	return c
}

func TestGenerateSendsToolsAndSignatures(t *testing.T) {
	fake := &fakeGemini{response: `{"candidates":[{"content":{"role":"model","parts":[
		{"text":"thinking...","thought":true},
		{"functionCall":{"name":"get_findings","args":{}},"thoughtSignature":"c2lnLTI="},
		{"text":"Checking."}
	]}}]}`}
	srv := fake.start(t)

	reply, err := newClient(t, srv.URL).Generate(t.Context(), agent.Request{
		System: "Be careful.",
		Messages: []agent.Message{
			{Role: agent.RoleUser, Text: "Any compliance issues?"},
			{Role: agent.RoleModel, ToolCalls: []agent.ToolCall{{Name: "get_step_stats", Args: json.RawMessage(`{"activity":"Paid"}`), Signature: []byte("sig-1")}}},
			{Role: agent.RoleTool, ToolResults: []agent.ToolResult{{Name: "get_step_stats", Content: json.RawMessage(`{"found":true}`)}}},
		},
		Tools: []agent.ToolSpec{
			{Name: "get_findings", Description: "Findings."},
			{Name: "get_step_stats", Description: "Stats.", Parameters: map[string]any{"type": "object"}},
		},
	})
	if err != nil {
		t.Fatalf("Generate() error: %v", err)
	}

	// The reply: the thought is dropped, the call keeps its signature.
	if reply.Text != "Checking." {
		t.Errorf("text = %q, want %q", reply.Text, "Checking.")
	}
	if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].Name != "get_findings" ||
		string(reply.ToolCalls[0].Signature) != "sig-2" || string(reply.ToolCalls[0].Args) != "{}" {
		t.Errorf("tool calls = %+v, want get_findings({}) with signature sig-2", reply.ToolCalls)
	}

	// The request, as Gemini receives it.
	if !strings.HasSuffix(fake.paths[0], "/models/test-model:generateContent") {
		t.Errorf("path = %s", fake.paths[0])
	}
	body := fake.bodies[0]
	mustJSON(t, body["systemInstruction"], `{"parts":[{"text":"Be careful."}],"role":"user"}`) // the SDK adds the role
	mustJSON(t, body["tools"], `[{"functionDeclarations":[{"description":"Findings.","name":"get_findings"},{"description":"Stats.","name":"get_step_stats","parametersJsonSchema":{"type":"object"}}]}]`)
	mustJSON(t, body["contents"], `[
		{"parts":[{"text":"Any compliance issues?"}],"role":"user"},
		{"parts":[{"functionCall":{"args":{"activity":"Paid"},"name":"get_step_stats"},"thoughtSignature":"c2lnLTE="}],"role":"model"},
		{"parts":[{"functionResponse":{"name":"get_step_stats","response":{"found":true}}}],"role":"user"}
	]`)
}

func TestGenerateErrors(t *testing.T) {
	t.Run("API error", func(t *testing.T) {
		fake := &fakeGemini{status: http.StatusBadRequest, response: `{"error":{"code":400,"message":"model not found","status":"INVALID_ARGUMENT"}}`}
		_, err := newClient(t, fake.start(t).URL).Generate(t.Context(), agent.Request{Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}}})
		if err == nil || !strings.Contains(err.Error(), "model not found") {
			t.Errorf("Generate() error = %v, want the API message", err)
		}
	})

	t.Run("no candidates", func(t *testing.T) {
		fake := &fakeGemini{response: `{"candidates":[]}`}
		_, err := newClient(t, fake.start(t).URL).Generate(t.Context(), agent.Request{Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}}})
		if err == nil || !strings.Contains(err.Error(), "no candidates") {
			t.Errorf("Generate() error = %v, want a no-candidates error", err)
		}
	})
}

func TestEmbed(t *testing.T) {
	fake := &fakeGemini{response: `{"embeddings":[{"values":[0.5,0.5,0.5,0.5]}]}`}
	srv := fake.start(t)

	values, err := newClient(t, srv.URL).Embed(t.Context(), "where are the delays")
	if err != nil {
		t.Fatalf("Embed() error: %v", err)
	}
	if len(values) != 4 {
		t.Errorf("got %d values, want 4", len(values))
	}
	body := fake.bodies[0]
	text := body["requests"]
	raw, _ := json.Marshal(text)
	if !strings.Contains(string(raw)+mustString(body), gemini.QueryPrefix+"where are the delays") {
		t.Errorf("request does not contain the prefixed query: %v", body)
	}
	if !strings.Contains(mustString(body), `"outputDimensionality":4`) {
		t.Errorf("request does not ask for 4 dimensions: %v", body)
	}

	fake.response = `{"embeddings":[{"values":[1,2]}]}`
	if _, err := newClient(t, srv.URL).Embed(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), "2 dimensions, want 4") {
		t.Errorf("Embed() with the wrong size: error = %v, want a size mismatch", err)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	for _, cfg := range []gemini.Config{
		{Model: "m"},  // no key
		{APIKey: "k"}, // no model
		{APIKey: "k", Model: "m", EmbedModel: "e"}, // no embedding size
	} {
		if _, err := gemini.New(t.Context(), cfg); err == nil {
			t.Errorf("gemini.New(%+v) error = nil, want an error", cfg)
		}
	}
}

// TestLive calls the real Gemini API. It runs only with GEMINI_LIVE=1 and
// the usual GEMINI_* settings, so normal test runs never cost anything.
func TestLive(t *testing.T) {
	if os.Getenv("GEMINI_LIVE") != "1" {
		t.Skip("set GEMINI_LIVE=1 (plus GEMINI_API_KEY, GEMINI_MODEL, GEMINI_EMBED_MODEL) to call the real API")
	}
	c, err := gemini.New(t.Context(), gemini.Config{
		APIKey: strings.TrimSpace(os.Getenv("GEMINI_API_KEY")), Model: os.Getenv("GEMINI_MODEL"),
		EmbedModel: os.Getenv("GEMINI_EMBED_MODEL"), EmbedDim: 768,
	})
	if err != nil {
		t.Fatalf("gemini.New() error: %v", err)
	}

	tools := []agent.ToolSpec{{
		Name: "get_step_stats", Description: "Statistics for one process step, including its average wait.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"activity": map[string]any{"type": "string"}}, "required": []string{"activity"}},
	}}
	msgs := []agent.Message{{Role: agent.RoleUser, Text: "How long do invoices wait before Manager review? Use the tool."}}
	first, err := c.Generate(t.Context(), agent.Request{System: "Answer only from tool results.", Messages: msgs, Tools: tools})
	if err != nil {
		t.Fatalf("first Generate() error: %v", err)
	}
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "get_step_stats" {
		t.Fatalf("first reply = %+v, want one get_step_stats call", first)
	}
	t.Logf("tool call: %s(%s), signature %d bytes", first.ToolCalls[0].Name, first.ToolCalls[0].Args, len(first.ToolCalls[0].Signature))

	msgs = append(msgs,
		agent.Message{Role: agent.RoleModel, ToolCalls: first.ToolCalls},
		agent.Message{Role: agent.RoleTool, ToolResults: []agent.ToolResult{{
			Name: "get_step_stats", CallID: first.ToolCalls[0].ID, Content: json.RawMessage(`{"activity":"Manager review","avg_wait_hours":53.06}`),
		}}})
	second, err := c.Generate(t.Context(), agent.Request{System: "Answer only from tool results.", Messages: msgs, Tools: tools})
	if err != nil {
		t.Fatalf("second Generate() error (thought signature handling?): %v", err)
	}
	if !strings.Contains(second.Text, "53") {
		t.Errorf("answer = %q, want it to use the tool result (53.06 hours)", second.Text)
	}
	t.Logf("answer: %s", second.Text)

	vec, err := c.Embed(t.Context(), "where is the biggest delay")
	if err != nil {
		t.Fatalf("Embed() error: %v", err)
	}
	t.Logf("embedding: %d dimensions", len(vec))
}

func mustJSON(t *testing.T, got any, want string) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	var wantValue any
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("bad expected JSON: %v", err)
	}
	wantJSON, _ := json.Marshal(wantValue)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("request field:\n got  %s\n want %s", gotJSON, wantJSON)
	}
}

func mustString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
