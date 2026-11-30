package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/store"
)

// The process tools read through small interfaces, one per family of
// tools. Store combines them; *store.Store satisfies all of them without
// mentioning any, because Go interfaces are satisfied implicitly.
type (
	runResults interface {
		LatestSucceededRun(ctx context.Context, logID int64) (store.Run, error)
		RunVariants(ctx context.Context, runID int64) ([]discovery.Variant, error)
		RunSteps(ctx context.Context, runID int64) ([]discovery.StepStat, error)
		RunEdges(ctx context.Context, runID int64) ([]discovery.Edge, error)
		RunFindings(ctx context.Context, runID int64) ([]discovery.Finding, error)
		RunPatterns(ctx context.Context, runID int64) ([]discovery.PatternResult, error)
	}
	caseFinder interface {
		Activities(ctx context.Context, logID int64) ([]string, error)
		FindCases(ctx context.Context, logID int64, f store.CaseFilter) ([]store.CaseSummary, int, error)
	}
	specAccess interface {
		LatestApprovedSpec(ctx context.Context, logID int64) (store.Spec, error)
		SearchSpecChunks(ctx context.Context, specID int64, embedding []float32, limit int) ([]store.SpecChunk, error)
		CurrentSpec(ctx context.Context, logID int64) (store.Spec, error)
		CreateProposal(ctx context.Context, p store.NewProposal) (store.Proposal, error)
	}
)

// Store is everything the process tools read and write.
type Store interface {
	runResults
	caseFinder
	specAccess
}

// Embedder turns text into a vector for spec search. The Gemini adapter
// (Phase 4b) implements it.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// Limits on tool arguments.
const (
	maxActivityLen  = 256
	maxQueryLen     = 500
	maxSectionLen   = 200
	maxChangeLen    = 10_000
	maxReasonLen    = 1_000
	maxCasesPerCall = 20
	specSearchHits  = 4
)

// ProcessTools returns the six tools from the brief. embedder may be nil;
// search_spec then reports that spec search isn't available.
func ProcessTools(st Store, embedder Embedder) []Tool {
	return []Tool{
		processSummaryTool(st),
		stepStatsTool(st),
		findingsTool(st),
		findCasesTool(st),
		searchSpecTool(st, embedder),
		proposeSpecChangeTool(st),
	}
}

// noRunOutput is the result when a log has no successful discovery run.
func noRunOutput() ToolOutput {
	return notFound("This log has no discovery results yet; discovery has to run first.", "no discovery results", nil)
}

// notFound builds a "found": false result with an explanation the model
// must pass on instead of guessing.
func notFound(message, summary string, extra map[string]any) ToolOutput {
	result := map[string]any{"found": false, "message": message}
	for k, v := range extra {
		result[k] = v
	}
	return ToolOutput{Result: result, Summary: summary}
}

func runSource(run store.Run) Source {
	return Source{Kind: "discovery_run", ID: strconv.FormatInt(run.ID, 10)}
}

func processSummaryTool(st runResults) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "get_process_summary",
			Description: "Overview of how the process runs in this event log: the main path, the most common variants " +
				"with their share of cases, every step's average wait (slowest first), and how often an activity happens " +
				"per attribute range (for example Finance approval by invoice amount). Start here for general questions.",
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			if err := decodeArgs(args, &struct{}{}); err != nil {
				return ToolOutput{}, err
			}
			run, err := st.LatestSucceededRun(ctx, env.LogID)
			if errors.Is(err, store.ErrNotFound) {
				return noRunOutput(), nil
			}
			if err != nil {
				return ToolOutput{}, err
			}
			variants, err := st.RunVariants(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}
			steps, err := st.RunSteps(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}
			patterns, err := st.RunPatterns(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}
			if len(variants) == 0 {
				return notFound("The latest discovery run found no cases.", "no cases", nil), nil
			}

			top := make([]map[string]any, 0, 5)
			for _, v := range variants[:min(5, len(variants))] {
				top = append(top, map[string]any{"activities": v.Activities, "cases": v.Cases, "share": round(v.Share, 4)})
			}

			// Slowest steps first; steps that never wait (case starts) are left out.
			slices.SortStableFunc(steps, func(a, b discovery.StepStat) int {
				return cmp.Compare(b.AvgWaitSeconds, a.AvgWaitSeconds)
			})
			byWait := []map[string]any{}
			for _, s := range steps {
				if len(s.WaitByWeekday) == 0 {
					continue
				}
				byWait = append(byWait, map[string]any{
					"activity": s.Activity, "avg_wait_hours": hours(s.AvgWaitSeconds),
					"p90_wait_hours": hours(s.P90WaitSeconds), "occurrences": s.Occurrences,
				})
			}

			defs := discovery.StatDefinitions()
			main := variants[0]
			summary := fmt.Sprintf("main path %s (%.1f%% of %d cases)", strings.Join(main.Activities, " → "), 100*main.Share, run.CaseCount)
			if len(byWait) > 0 {
				summary += fmt.Sprintf("; slowest step %s", byWait[0]["activity"])
			}
			return ToolOutput{
				Result: map[string]any{
					"found":              true,
					"run_id":             run.ID,
					"cases":              run.CaseCount,
					"events":             run.EventCount,
					"main_path":          map[string]any{"activities": main.Activities, "cases": main.Cases, "share": round(main.Share, 4)},
					"top_variants":       top,
					"variant_count":      len(variants),
					"steps_by_avg_wait":  byWait,
					"attribute_patterns": roundPatterns(patterns),
					"definitions": map[string]string{
						"variant_share":    defs.VariantShare,
						"wait_before_step": defs.WaitBeforeStep,
						"bucket_share":     defs.BucketShare,
					},
				},
				Summary: summary,
				Sources: []Source{runSource(run)},
			}, nil
		},
	}
}

func stepStatsTool(st runResults) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "get_step_stats",
			Description: "Statistics for one step (activity): how often it happens, its rework rate, its average and p90 " +
				"wait, the wait by weekday of case arrival, and which steps lead into it with their own wait times. " +
				"If the step doesn't exist, the result says so and lists the steps that do.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"activity": map[string]any{"type": "string", "description": `Activity name, e.g. "Manager review" (case-insensitive).`},
				},
				"required": []string{"activity"},
			},
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			var a struct {
				Activity string `json:"activity"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return ToolOutput{}, err
			}
			activity, err := requireText("activity", a.Activity, maxActivityLen)
			if err != nil {
				return ToolOutput{}, err
			}

			run, err := st.LatestSucceededRun(ctx, env.LogID)
			if errors.Is(err, store.ErrNotFound) {
				return noRunOutput(), nil
			}
			if err != nil {
				return ToolOutput{}, err
			}
			steps, err := st.RunSteps(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}

			i := slices.IndexFunc(steps, func(s discovery.StepStat) bool { return strings.EqualFold(s.Activity, activity) })
			if i < 0 {
				known := make([]string, len(steps))
				for j, s := range steps {
					known[j] = s.Activity
				}
				slices.Sort(known)
				return notFound(fmt.Sprintf("No step named %q exists in this log.", activity),
					fmt.Sprintf("no step named %q", activity), map[string]any{"known_activities": known}), nil
			}
			s := steps[i]

			edges, err := st.RunEdges(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}
			incoming := []map[string]any{}
			for _, e := range edges {
				if e.To == s.Activity {
					incoming = append(incoming, map[string]any{
						"from": e.From, "count": e.Count,
						"avg_hours": hours(e.AvgSeconds), "median_hours": hours(e.MedianSeconds),
					})
				}
			}
			byWeekday := map[string]any{}
			for day, w := range s.WaitByWeekday {
				byWeekday[day] = map[string]any{"count": w.Count, "avg_hours": hours(w.AvgSeconds)}
			}

			defs := discovery.StatDefinitions()
			return ToolOutput{
				Result: map[string]any{
					"found":                 true,
					"run_id":                run.ID,
					"activity":              s.Activity,
					"occurrences":           s.Occurrences,
					"cases":                 s.Cases,
					"repeat_occurrences":    s.RepeatOccurrences,
					"rework_rate":           round(s.ReworkRate, 4),
					"avg_wait_hours":        hours(s.AvgWaitSeconds),
					"p90_wait_hours":        hours(s.P90WaitSeconds),
					"wait_by_weekday_hours": byWeekday,
					"incoming":              incoming,
					"definitions": map[string]string{
						"wait_before_step":   defs.WaitBeforeStep,
						"wait_by_weekday":    defs.WaitByWeekday,
						"p90_wait":           defs.P90Wait,
						"repeat_occurrences": defs.RepeatOccurrences,
						"rework_rate":        defs.ReworkRate,
						"incoming":           defs.EdgeDuration,
					},
				},
				Summary: fmt.Sprintf("%s: avg wait %.1fh over %d occurrences (%d repeats), rework %.1f%%",
					s.Activity, hours(s.AvgWaitSeconds), s.Occurrences, s.RepeatOccurrences, 100*s.ReworkRate),
				Sources: []Source{runSource(run)},
			}, nil
		},
	}
}

func findingsTool(st runResults) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "get_findings",
			Description: "Compliance findings from conformance checks, such as cases that skipped a required step or " +
				"invoices over a threshold without the required approval: how many cases are affected, out of how many " +
				"the rule applies to, and up to five sample case IDs.",
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			if err := decodeArgs(args, &struct{}{}); err != nil {
				return ToolOutput{}, err
			}
			run, err := st.LatestSucceededRun(ctx, env.LogID)
			if errors.Is(err, store.ErrNotFound) {
				return noRunOutput(), nil
			}
			if err != nil {
				return ToolOutput{}, err
			}
			findings, err := st.RunFindings(ctx, run.ID)
			if err != nil {
				return ToolOutput{}, err
			}

			list := make([]map[string]any, 0, len(findings))
			parts := make([]string, 0, len(findings))
			for _, f := range findings {
				list = append(list, map[string]any{
					"kind": f.Kind, "description": f.Description,
					"affected_cases": f.AffectedCases, "applicable_cases": f.ApplicableCases,
					"share": round(f.Share, 4), "sample_case_ids": f.SampleCaseIDs,
				})
				parts = append(parts, fmt.Sprintf("%s: %d of %d (%.1f%%)", f.Kind, f.AffectedCases, f.ApplicableCases, 100*f.Share))
			}
			summary := strings.Join(parts, "; ")
			if summary == "" {
				summary = "no conformance rules configured"
			}
			return ToolOutput{
				Result: map[string]any{
					"found":       true,
					"run_id":      run.ID,
					"findings":    list,
					"definitions": map[string]string{"share": discovery.StatDefinitions().FindingShare},
				},
				Summary: summary,
				Sources: []Source{runSource(run)},
			}, nil
		},
	}
}

func findCasesTool(st caseFinder) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "find_cases",
			Description: "Find cases (for example invoices) matching filters and return up to 20 of them with their " +
				"amount, activities and attributes, plus the total number of matches. Give at least one filter.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"amount_over":      map[string]any{"type": "number", "description": "Only cases with amount strictly greater than this."},
					"amount_up_to":     map[string]any{"type": "number", "description": "Only cases with amount less than or equal to this."},
					"has_activity":     map[string]any{"type": "string", "description": "Only cases that contain this activity."},
					"skipped_activity": map[string]any{"type": "string", "description": "Only cases that do NOT contain this activity."},
					"limit":            map[string]any{"type": "integer", "description": "How many cases to return, 1 to 20 (default 20)."},
				},
			},
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			var a struct {
				AmountOver      *float64 `json:"amount_over"`
				AmountUpTo      *float64 `json:"amount_up_to"`
				HasActivity     string   `json:"has_activity"`
				SkippedActivity string   `json:"skipped_activity"`
				Limit           *int     `json:"limit"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return ToolOutput{}, err
			}

			filter := store.CaseFilter{AmountOver: a.AmountOver, AmountUpTo: a.AmountUpTo, Limit: maxCasesPerCall}
			hasActivity := strings.TrimSpace(a.HasActivity)
			skippedActivity := strings.TrimSpace(a.SkippedActivity)
			switch {
			case a.AmountOver == nil && a.AmountUpTo == nil && hasActivity == "" && skippedActivity == "":
				return ToolOutput{}, argErrorf("give at least one filter: amount_over, amount_up_to, has_activity or skipped_activity")
			case a.AmountOver != nil && *a.AmountOver < 0, a.AmountUpTo != nil && *a.AmountUpTo < 0:
				return ToolOutput{}, argErrorf("amounts must not be negative")
			case a.AmountOver != nil && a.AmountUpTo != nil && *a.AmountOver >= *a.AmountUpTo:
				return ToolOutput{}, argErrorf("amount_over (%v) must be less than amount_up_to (%v)", *a.AmountOver, *a.AmountUpTo)
			case a.Limit != nil && (*a.Limit < 1 || *a.Limit > maxCasesPerCall):
				return ToolOutput{}, argErrorf("limit must be between 1 and %d", maxCasesPerCall)
			case utf8.RuneCountInString(hasActivity) > maxActivityLen, utf8.RuneCountInString(skippedActivity) > maxActivityLen:
				return ToolOutput{}, argErrorf("activity names must be at most %d characters", maxActivityLen)
			}
			if a.Limit != nil {
				filter.Limit = *a.Limit
			}

			// Activity names are matched case-insensitively to the log's own names.
			known, err := st.Activities(ctx, env.LogID)
			if err != nil {
				return ToolOutput{}, err
			}
			for _, name := range []struct {
				given string
				dst   *string
			}{{hasActivity, &filter.HasActivity}, {skippedActivity, &filter.SkippedActivity}} {
				if name.given == "" {
					continue
				}
				i := slices.IndexFunc(known, func(k string) bool { return strings.EqualFold(k, name.given) })
				if i < 0 {
					return notFound(fmt.Sprintf("No activity named %q exists in this log.", name.given),
						fmt.Sprintf("no activity named %q", name.given), map[string]any{"known_activities": known}), nil
				}
				*name.dst = known[i]
			}

			cases, total, err := st.FindCases(ctx, env.LogID, filter)
			if err != nil {
				return ToolOutput{}, err
			}
			return ToolOutput{
				Result: map[string]any{
					"found":         true,
					"total_matches": total,
					"returned":      len(cases),
					"cases":         cases,
					"filter": map[string]any{
						"amount_over": filter.AmountOver, "amount_up_to": filter.AmountUpTo,
						"has_activity": filter.HasActivity, "skipped_activity": filter.SkippedActivity,
					},
				},
				Summary: fmt.Sprintf("%d matching cases (showing %d)", total, len(cases)),
				Sources: []Source{{Kind: "event_log", ID: strconv.FormatInt(env.LogID, 10)}},
			}, nil
		},
	}
}

func searchSpecTool(st specAccess, embedder Embedder) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "search_spec",
			Description: "Search the approved process spec (the written, human-approved description of the process) " +
				"for passages relevant to a question. Returns the closest passages.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "What to look for, in plain words."},
				},
				"required": []string{"query"},
			},
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			var a struct {
				Query string `json:"query"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return ToolOutput{}, err
			}
			query, err := requireText("query", a.Query, maxQueryLen)
			if err != nil {
				return ToolOutput{}, err
			}

			spec, err := st.LatestApprovedSpec(ctx, env.LogID)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("There is no approved spec for this log yet.", "no approved spec", nil), nil
			}
			if err != nil {
				return ToolOutput{}, err
			}
			if embedder == nil {
				return notFound("Spec search is not available on this server.", "spec search not configured", nil), nil
			}

			vector, err := embedder.Embed(ctx, query)
			if err != nil {
				return ToolOutput{}, fmt.Errorf("%w: embedding the search query: %w", ErrModel, err)
			}
			chunks, err := st.SearchSpecChunks(ctx, spec.ID, vector, specSearchHits)
			if err != nil {
				return ToolOutput{}, err
			}
			if len(chunks) == 0 {
				return notFound(fmt.Sprintf("Approved spec version %d has no searchable passages yet.", spec.Version),
					"approved spec has no passages", nil), nil
			}

			passages := make([]map[string]any, len(chunks))
			sources := make([]Source, len(chunks))
			for i, c := range chunks {
				passages[i] = map[string]any{"chunk_id": c.ID, "content": c.Content, "distance": round(c.Distance, 4)}
				sources[i] = Source{Kind: "spec_chunk", ID: strconv.FormatInt(c.ID, 10)}
			}
			return ToolOutput{
				Result: map[string]any{
					"found":        true,
					"spec_id":      spec.ID,
					"spec_version": spec.Version,
					"passages":     passages,
				},
				Summary: fmt.Sprintf("%d passages from approved spec v%d", len(chunks), spec.Version),
				Sources: sources,
			}, nil
		},
	}
}

func proposeSpecChangeTool(st specAccess) Tool {
	return Tool{
		Spec: ToolSpec{
			Name: "propose_spec_change",
			Description: "Propose replacing the text of one section of the current process spec. This only creates a " +
				"PENDING proposal; the spec does not change unless a person approves it. The spec is chosen by the " +
				"server (the current spec of this log).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"section":   map[string]any{"type": "string", "description": `The section heading to change, e.g. "Rules".`},
					"change_md": map[string]any{"type": "string", "description": "The complete new Markdown text for that section."},
					"reason":    map[string]any{"type": "string", "description": "Why the change is proposed."},
				},
				"required": []string{"section", "change_md"},
			},
		},
		Run: func(ctx context.Context, env ToolEnv, args json.RawMessage) (ToolOutput, error) {
			var a struct {
				Section  string `json:"section"`
				ChangeMD string `json:"change_md"`
				Reason   string `json:"reason"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return ToolOutput{}, err
			}
			section, err := requireText("section", a.Section, maxSectionLen)
			if err != nil {
				return ToolOutput{}, err
			}
			changeMD, err := requireText("change_md", a.ChangeMD, maxChangeLen)
			if err != nil {
				return ToolOutput{}, err
			}
			if utf8.RuneCountInString(a.Reason) > maxReasonLen {
				return ToolOutput{}, argErrorf("reason must be at most %d characters", maxReasonLen)
			}

			spec, err := st.CurrentSpec(ctx, env.LogID)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("This log has no spec yet, so there is nothing to change.", "no spec", nil), nil
			}
			if err != nil {
				return ToolOutput{}, err
			}

			sections := specSections(spec.ContentMD)
			i := slices.IndexFunc(sections, func(s string) bool { return strings.EqualFold(s, section) })
			if i < 0 {
				return ToolOutput{}, argErrorf("spec version %d has no section %q; its sections are: %s",
					spec.Version, section, strings.Join(sections, ", "))
			}

			p, err := st.CreateProposal(ctx, store.NewProposal{
				SpecID:     spec.ID,
				Section:    sections[i],
				ChangeMD:   changeMD,
				Reason:     strings.TrimSpace(a.Reason),
				ProposedBy: "agent (asked by " + env.Actor + ")",
			})
			if err != nil {
				return ToolOutput{}, err
			}
			return ToolOutput{
				Result: map[string]any{
					"created":      true,
					"proposal_id":  p.ID,
					"status":       p.Status,
					"spec_id":      spec.ID,
					"spec_version": spec.Version,
					"section":      p.Section,
					"message":      "A pending proposal was created. The spec itself is unchanged until a person approves it.",
				},
				Summary: fmt.Sprintf("created pending proposal %d for section %q of spec v%d", p.ID, p.Section, spec.Version),
				Sources: []Source{{Kind: "spec_change_proposal", ID: strconv.FormatInt(p.ID, 10)}},
			}, nil
		},
	}
}

// specSections returns the "## " headings of a Markdown spec, in order.
func specSections(md string) []string {
	var sections []string
	for line := range strings.Lines(md) {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			sections = append(sections, strings.TrimSpace(title))
		}
	}
	return sections
}

// requireText trims a required text argument and checks its length.
func requireText(field, value string, maxLen int) (string, error) {
	value = strings.TrimSpace(value)
	switch {
	case value == "":
		return "", argErrorf("%s is required", field)
	case utf8.RuneCountInString(value) > maxLen:
		return "", argErrorf("%s must be at most %d characters", field, maxLen)
	}
	return value, nil
}

// roundPatterns rounds bucket shares for the model.
func roundPatterns(patterns []discovery.PatternResult) []discovery.PatternResult {
	out := make([]discovery.PatternResult, len(patterns))
	for i, p := range patterns {
		p.Buckets = slices.Clone(p.Buckets)
		for j := range p.Buckets {
			p.Buckets[j].Share = round(p.Buckets[j].Share, 4)
		}
		out[i] = p
	}
	return out
}

func hours(seconds float64) float64 { return round(seconds/3600, 2) }

func round(x float64, decimals int) float64 {
	p := math.Pow10(decimals)
	return math.Round(x*p) / p
}
