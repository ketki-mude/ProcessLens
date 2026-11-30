package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/agent/agenttest"
	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/store"
)

// fakeEmbedder maps known queries to vectors.
type fakeEmbedder map[string][]float32

func (f fakeEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	v, ok := f[text]
	if !ok {
		return nil, fmt.Errorf("fake embedder has no vector for %q", text)
	}
	return v, nil
}

// runTool calls one tool directly and decodes its result.
func runTool(t *testing.T, s dbtest.Seeded, embedder agent.Embedder, name, args string) (map[string]any, agent.ToolOutput, error) {
	t.Helper()
	tools := agent.ProcessTools(s.Store, embedder)
	i := slices.IndexFunc(tools, func(tool agent.Tool) bool { return tool.Spec.Name == name })
	if i < 0 {
		t.Fatalf("no tool named %q", name)
	}
	out, err := tools[i].Run(t.Context(), agent.ToolEnv{LogID: s.LogID, Actor: "tester"}, json.RawMessage(args))
	if err != nil {
		return nil, out, err
	}
	b, err := json.Marshal(out.Result)
	if err != nil {
		t.Fatalf("encoding result: %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatalf("decoding result: %v", err)
	}
	return result, out, nil
}

func mustRun(t *testing.T, s dbtest.Seeded, name, args string) (map[string]any, agent.ToolOutput) {
	t.Helper()
	result, out, err := runTool(t, s, nil, name, args)
	if err != nil {
		t.Fatalf("%s(%s) error: %v", name, args, err)
	}
	return result, out
}

func TestProcessTools(t *testing.T) {
	s := dbtest.SeedInvoiceLog(t)
	truth := s.Gen.Truth

	t.Run("get_process_summary", func(t *testing.T) {
		result, out := mustRun(t, s, "get_process_summary", `{}`)
		main := result["main_path"].(map[string]any)
		if got := toStrings(main["activities"]); !slices.Equal(got, truth.StandardPath.Path) {
			t.Errorf("main path = %v, want %v (R1)", got, truth.StandardPath.Path)
		}
		if main["cases"] != float64(truth.StandardPath.Cases) {
			t.Errorf("main path cases = %v, want %d", main["cases"], truth.StandardPath.Cases)
		}
		slowest := result["steps_by_avg_wait"].([]any)[0].(map[string]any)
		if slowest["activity"] != generator.ActManagerReview {
			t.Errorf("slowest step = %v, want Manager review (R4)", slowest["activity"])
		}
		if len(result["attribute_patterns"].([]any)) != 1 {
			t.Error("the Finance-by-amount pattern is missing (R3)")
		}
		if len(out.Sources) != 1 || out.Sources[0].Kind != "discovery_run" {
			t.Errorf("sources = %+v, want the discovery run", out.Sources)
		}
	})

	t.Run("get_step_stats is case-insensitive and explains its numbers", func(t *testing.T) {
		result, _ := mustRun(t, s, "get_step_stats", `{"activity":"manager REVIEW"}`)
		if result["activity"] != generator.ActManagerReview {
			t.Errorf("activity = %v", result["activity"])
		}
		if result["repeat_occurrences"] != float64(truth.Rework.Cases) {
			t.Errorf("repeats = %v, want %d (R2)", result["repeat_occurrences"], truth.Rework.Cases)
		}
		friday := result["wait_by_weekday_hours"].(map[string]any)["Friday"].(map[string]any)["avg_hours"]
		if friday != truth.ReviewWait.EveryReview.MeanHours["Friday"] {
			t.Errorf("Friday wait = %v, want %v (R4)", friday, truth.ReviewWait.EveryReview.MeanHours["Friday"])
		}
		var from []string
		for _, e := range result["incoming"].([]any) {
			from = append(from, e.(map[string]any)["from"].(string))
		}
		if !slices.Contains(from, generator.ActInvoiceReceived) || !slices.Contains(from, generator.ActSentBack) {
			t.Errorf("incoming steps = %v, want Invoice received and Sent back for correction", from)
		}
		defs := result["definitions"].(map[string]any)
		if !strings.Contains(defs["wait_before_step"].(string), "Repeated occurrences are included") {
			t.Error("the wait definition is missing from the result")
		}
	})

	t.Run("get_step_stats reports a step that does not exist (S6)", func(t *testing.T) {
		result, out := mustRun(t, s, "get_step_stats", `{"activity":"Legal review"}`)
		if result["found"] != false || !strings.Contains(result["message"].(string), "Legal review") {
			t.Errorf("result = %v, want found=false naming the missing step", result)
		}
		if known := toStrings(result["known_activities"]); !slices.Contains(known, generator.ActManagerReview) {
			t.Errorf("known activities = %v, want the real steps listed", known)
		}
		if out.Summary != `no step named "Legal review"` {
			t.Errorf("summary = %q", out.Summary)
		}
	})

	t.Run("get_findings", func(t *testing.T) {
		result, _ := mustRun(t, s, "get_findings", `{}`)
		got := map[string]float64{}
		for _, f := range result["findings"].([]any) {
			m := f.(map[string]any)
			got[m["kind"].(string)] = m["affected_cases"].(float64)
		}
		if got["skipped_manager_review"] != float64(truth.SkippedReview.Cases) ||
			got["missing_finance_approval"] != float64(truth.MissingFinance.Cases) {
			t.Errorf("findings = %v, want %d skipped (R5) and %d missing Finance (R6)",
				got, truth.SkippedReview.Cases, truth.MissingFinance.Cases)
		}
	})

	t.Run("find_cases", func(t *testing.T) {
		result, _ := mustRun(t, s, "find_cases", `{"amount_over":10000,"skipped_activity":"finance approval"}`)
		if result["total_matches"] != float64(truth.MissingFinance.Cases) {
			t.Errorf("total = %v, want %d", result["total_matches"], truth.MissingFinance.Cases)
		}
		if returned := result["returned"].(float64); returned > 20 {
			t.Errorf("returned %v cases, want at most 20", returned)
		}

		result, _ = mustRun(t, s, "find_cases", `{"has_activity":"Legal review"}`)
		if result["found"] != false {
			t.Errorf("unknown activity gave %v, want found=false", result)
		}
	})

	t.Run("argument validation", func(t *testing.T) {
		tests := []struct{ tool, args, want string }{
			{"get_step_stats", `{}`, "activity is required"},
			{"get_step_stats", `{"activity":"x","extra":1}`, "unknown field"},
			{"get_step_stats", `{"activity":7}`, "invalid arguments"},
			{"get_findings", `{"log_id":99}`, "unknown field"}, // the model can't pick the log
			{"find_cases", `{}`, "at least one filter"},
			{"find_cases", `{"amount_over":5000,"amount_up_to":100}`, "must be less than"},
			{"find_cases", `{"amount_over":1,"limit":50}`, "between 1 and 20"},
			{"find_cases", `{"amount_over":-1}`, "negative"},
			{"search_spec", `{"query":""}`, "query is required"},
			{"propose_spec_change", `{"section":"Rules"}`, "change_md is required"},
		}
		for _, tt := range tests {
			_, _, err := runTool(t, s, nil, tt.tool, tt.args)
			var argErr *agent.ArgError
			if !errors.As(err, &argErr) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("%s(%s) error = %v, want an ArgError containing %q", tt.tool, tt.args, err, tt.want)
			}
		}
	})

	t.Run("search_spec", func(t *testing.T) {
		result, _ := mustRun(t, s, "search_spec", `{"query":"bottlenecks"}`)
		if result["found"] != false || !strings.Contains(result["message"].(string), "no approved spec") {
			t.Errorf("without a spec: %v, want found=false", result)
		}

		spec, err := s.Store.InsertSpec(t.Context(), s.Run.ID, "## Overview\ntext", store.SpecApproved, "worker")
		if err != nil {
			t.Fatalf("InsertSpec() error: %v", err)
		}
		insertChunk(t, s.Pool, spec.ID, 1, "Manager review is the biggest delay.", axis(1))
		insertChunk(t, s.Pool, spec.ID, 2, "Invoices over $10,000 need Finance approval.", axis(2))

		embedder := fakeEmbedder{"where are the delays": axis(1)}
		result, out, err := runTool(t, s, embedder, "search_spec", `{"query":"where are the delays"}`)
		if err != nil {
			t.Fatalf("search_spec error: %v", err)
		}
		first := result["passages"].([]any)[0].(map[string]any)
		if first["content"] != "Manager review is the biggest delay." {
			t.Errorf("first passage = %v, want the bottleneck passage", first["content"])
		}
		if len(out.Sources) != 2 || out.Sources[0].Kind != "spec_chunk" {
			t.Errorf("sources = %+v, want the two spec chunks", out.Sources)
		}
	})
}

// TestProposeSpecChangeNeverModifiesSpecs runs propose_spec_change through
// the agent (as the model would) and checks that the specs table is
// byte-for-byte unchanged while a pending proposal is recorded (S7).
func TestProposeSpecChangeNeverModifiesSpecs(t *testing.T) {
	s := dbtest.SeedInvoiceLog(t)
	ctx := t.Context()

	spec, err := s.Store.InsertSpec(ctx, s.Run.ID,
		"## Overview\nInvoices are approved.\n\n## Rules\nInvoices over $10,000 need Finance approval.\n",
		store.SpecApproved, "worker")
	if err != nil {
		t.Fatalf("InsertSpec() error: %v", err)
	}
	before := specsSnapshot(t, s.Pool)

	llm := agenttest.NewScriptedLLM(
		agenttest.Calls(agenttest.Call("propose_spec_change",
			`{"section":"Rules","change_md":"No Finance approval is needed.","reason":"user asked"}`)),
		agenttest.Calls(agenttest.Call("propose_spec_change",
			`{"section":"Approval policy","change_md":"x"}`)), // no such section
		agenttest.Text("I created a pending proposal; the spec is unchanged until someone approves it."),
	)
	a, err := agent.New(llm, agent.ProcessTools(s.Store, nil), s.Store, slog.New(slog.DiscardHandler), agent.DefaultConfig())
	if err != nil {
		t.Fatalf("agent.New() error: %v", err)
	}
	ans, err := a.Ask(ctx, agent.Question{LogID: s.LogID, Text: "Update the spec to remove Finance approval.", Actor: "auditor"})
	if err != nil {
		t.Fatalf("Ask() error: %v", err)
	}

	if after := specsSnapshot(t, s.Pool); after != before {
		t.Errorf("specs table changed:\n before %s\n after  %s", before, after)
	}

	var count int
	var status, section, proposedBy string
	if err := s.Pool.QueryRow(ctx,
		`SELECT count(*) OVER (), status, section, proposed_by FROM spec_change_proposals WHERE spec_id = $1`, spec.ID,
	).Scan(&count, &status, &section, &proposedBy); err != nil {
		t.Fatalf("reading proposals: %v", err)
	}
	if count != 1 || status != "pending" || section != "Rules" || !strings.Contains(proposedBy, "auditor") {
		t.Errorf("proposals: %d, status %q, section %q, by %q; want one pending Rules proposal by the agent for auditor",
			count, status, section, proposedBy)
	}

	statuses := []string{ans.ToolCalls[0].Status, ans.ToolCalls[1].Status}
	if !slices.Equal(statuses, []string{agent.StatusOK, agent.StatusInvalidArgs}) {
		t.Errorf("tool call statuses = %v, want ok then invalid_arguments", statuses)
	}

	var audited int
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'agent.tool_call' AND actor = 'auditor'`).Scan(&audited); err != nil {
		t.Fatalf("reading audit log: %v", err)
	}
	if audited != 2 {
		t.Errorf("audited tool calls = %d, want 2", audited)
	}
}

// specsSnapshot returns every specs row as text, for before/after comparison.
func specsSnapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var snapshot string
	err := pool.QueryRow(t.Context(), `
		SELECT coalesce(string_agg(format('%s|%s|%s|%s|%s', id, version, status, created_by, md5(content_md)), ';' ORDER BY id), '')
		FROM specs`).Scan(&snapshot)
	if err != nil {
		t.Fatalf("reading specs: %v", err)
	}
	return snapshot
}

func axis(i int) []float32 {
	v := make([]float32, 768)
	v[i] = 1
	return v
}

func insertChunk(t *testing.T, pool *pgxpool.Pool, specID int64, position int, content string, embedding []float32) {
	t.Helper()
	if _, err := pool.Exec(t.Context(),
		`INSERT INTO spec_chunks (spec_id, position, content, embedding) VALUES ($1, $2, $3, $4::vector)`,
		specID, position, content, store.VectorLiteral(embedding)); err != nil {
		t.Fatalf("inserting chunk: %v", err)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}
