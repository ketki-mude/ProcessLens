// Package discovery works out how a process actually runs from its event
// log: the directly-follows graph, variants, step statistics, conformance
// findings and attribute patterns. It is pure Go with no database or
// network access, so it can be tested with in-memory events.
package discovery

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// Result is everything discovery found in one event log, plus the
// definitions of what each number measures.
type Result struct {
	Cases       int             `json:"cases"`
	Events      int             `json:"events"`
	Edges       []Edge          `json:"edges"`
	Variants    []Variant       `json:"variants"`
	Steps       []StepStat      `json:"steps"`
	Findings    []Finding       `json:"findings"`
	Patterns    []PatternResult `json:"patterns"`
	Definitions Definitions     `json:"definitions"`
}

// Edge is a directly-follows relation: To happened right after From in the
// same case. Durations are the time between the two events.
type Edge struct {
	From          string  `json:"from"`
	To            string  `json:"to"`
	Count         int     `json:"count"`
	AvgSeconds    float64 `json:"avg_seconds"`
	MedianSeconds float64 `json:"median_seconds"`
}

// Variant is one distinct sequence of activities and how many cases followed it.
type Variant struct {
	Hash       string   `json:"hash"`
	Activities []string `json:"activities"`
	Cases      int      `json:"cases"`
	Share      float64  `json:"share"` // Cases / all cases
}

// StepStat describes one activity.
//
// The wait before a step is the time since the previous event in the same
// case, and the wait statistics cover EVERY occurrence of the step,
// including repeats. For example, Manager review's average includes
// re-reviews after "Sent back for correction", whose wait is the correction
// time. RepeatOccurrences says how many such repeats are in the numbers.
// The first event of a case has no wait. Result.Definitions has the same
// definitions as text for the UI and the agent.
type StepStat struct {
	Activity    string `json:"activity"`
	Occurrences int    `json:"occurrences"`
	Cases       int    `json:"cases"` // distinct cases containing the activity
	// RepeatOccurrences is Occurrences minus Cases: occurrences beyond the
	// first one in each case (for Manager review, the re-reviews).
	RepeatOccurrences int `json:"repeat_occurrences"`
	// ReworkRate is the share of Cases in which the activity happens more
	// than once.
	ReworkRate     float64 `json:"rework_rate"`
	AvgWaitSeconds float64 `json:"avg_wait_seconds"` // over every occurrence, repeats included
	P90WaitSeconds float64 `json:"p90_wait_seconds"` // over every occurrence, repeats included
	// WaitByWeekday groups the same waits by the weekday (UTC) of the case's
	// first event.
	WaitByWeekday map[string]WeekdayWait `json:"wait_by_weekday"`
}

// WeekdayWait is the average wait for one arrival weekday.
type WeekdayWait struct {
	Count      int     `json:"count"`
	AvgSeconds float64 `json:"avg_seconds"`
}

// Finding is the outcome of one conformance rule.
type Finding struct {
	Kind            string   `json:"kind"`
	Description     string   `json:"description"`
	AffectedCases   int      `json:"affected_cases"`
	ApplicableCases int      `json:"applicable_cases"` // cases the rule applies to
	Share           float64  `json:"share"`            // AffectedCases / ApplicableCases
	SampleCaseIDs   []string `json:"sample_case_ids"`  // up to maxSamples, sorted
}

// PatternResult shows how often an activity occurs per attribute bucket.
type PatternResult struct {
	Attribute string         `json:"attribute"`
	Activity  string         `json:"activity"`
	Buckets   []BucketResult `json:"buckets"`
}

// BucketResult is one attribute range in a PatternResult.
type BucketResult struct {
	Label        string  `json:"label"`
	Cases        int     `json:"cases"`
	WithActivity int     `json:"with_activity"`
	Share        float64 `json:"share"` // WithActivity / Cases
}

// maxSamples is how many example case IDs a finding includes.
const maxSamples = 5

// variantSep joins activity names into a variant key. The ASCII unit
// separator cannot appear in normal activity names.
const variantSep = "\x1f"

// Discover analyzes the events of one log. Events may arrive in any order:
// they are grouped by case and sorted by time (events with equal timestamps
// keep their input order). The result is the same for the same input.
func Discover(events []eventlog.Event, cfg Config) (Result, error) {
	if err := cfg.Validate(); err != nil {
		return Result{}, fmt.Errorf("invalid discovery config: %w", err)
	}

	cases := groupByCase(events)
	acc := newAccumulator(cfg)
	// Sorted case IDs make every derived list (like sample case IDs) stable.
	for _, id := range slices.Sorted(maps.Keys(cases)) {
		acc.addCase(id, cases[id])
	}
	return acc.result(len(events)), nil
}

// groupByCase returns each case's events sorted by timestamp.
func groupByCase(events []eventlog.Event) map[string][]eventlog.Event {
	cases := make(map[string][]eventlog.Event)
	for _, e := range events {
		cases[e.CaseID] = append(cases[e.CaseID], e)
	}
	for _, evs := range cases {
		slices.SortStableFunc(evs, func(a, b eventlog.Event) int {
			return a.Timestamp.Compare(b.Timestamp)
		})
	}
	return cases
}

// accumulator collects per-case facts; result turns them into a Result.
type accumulator struct {
	cfg   Config
	cases int

	edgeWaits    map[[2]string][]float64 // key: {from, to}
	variantCases map[string]int          // key: activities joined by variantSep
	variantActs  map[string][]string
	steps        map[string]*stepAcc
	ruleCases    []ruleAcc    // one per cfg.Rules entry
	bucketCases  []patternAcc // one per cfg.Patterns entry
}

type stepAcc struct {
	occurrences int
	cases       int
	reworkCases int
	waits       []float64
	// Indexed by time.Weekday (Sunday = 0).
	weekdaySum   [7]float64
	weekdayCount [7]int
}

type ruleAcc struct {
	applicable int
	affected   []string
}

type patternAcc struct {
	cases        []int // per bucket
	withActivity []int
}

func newAccumulator(cfg Config) *accumulator {
	a := &accumulator{
		cfg:          cfg,
		edgeWaits:    make(map[[2]string][]float64),
		variantCases: make(map[string]int),
		variantActs:  make(map[string][]string),
		steps:        make(map[string]*stepAcc),
		ruleCases:    make([]ruleAcc, len(cfg.Rules)),
		bucketCases:  make([]patternAcc, len(cfg.Patterns)),
	}
	for i, p := range cfg.Patterns {
		a.bucketCases[i] = patternAcc{
			cases:        make([]int, p.bucketCount()),
			withActivity: make([]int, p.bucketCount()),
		}
	}
	return a
}

// addCase records one case. events is sorted by time and not empty.
func (a *accumulator) addCase(id string, events []eventlog.Event) {
	a.cases++
	arrival := events[0].Timestamp.Weekday()
	trace := make([]string, len(events))
	perActivity := make(map[string]int)
	attrs := make(map[string]string)

	for i, e := range events {
		trace[i] = e.Activity
		perActivity[e.Activity]++
		for k, v := range e.Attributes {
			if _, seen := attrs[k]; !seen {
				attrs[k] = v // the first value for each attribute wins
			}
		}

		step := a.step(e.Activity)
		step.occurrences++
		if i == 0 {
			continue // the first event has no previous event to wait for
		}
		wait := e.Timestamp.Sub(events[i-1].Timestamp).Seconds()
		edge := [2]string{events[i-1].Activity, e.Activity}
		a.edgeWaits[edge] = append(a.edgeWaits[edge], wait)
		step.waits = append(step.waits, wait)
		step.weekdaySum[arrival] += wait
		step.weekdayCount[arrival]++
	}

	for activity, n := range perActivity {
		step := a.steps[activity]
		step.cases++
		if n > 1 {
			step.reworkCases++
		}
	}

	key := strings.Join(trace, variantSep)
	if a.variantCases[key] == 0 {
		a.variantActs[key] = trace
	}
	a.variantCases[key]++

	for i, rule := range a.cfg.Rules {
		if !rule.appliesTo(attrs) {
			continue
		}
		a.ruleCases[i].applicable++
		if perActivity[rule.Activity] == 0 {
			a.ruleCases[i].affected = append(a.ruleCases[i].affected, id)
		}
	}

	for i, p := range a.cfg.Patterns {
		value, ok := numericAttribute(attrs, p.Attribute)
		if !ok {
			continue // cases without a numeric value are left out of the pattern
		}
		b := p.bucketIndex(value)
		a.bucketCases[i].cases[b]++
		if perActivity[p.Activity] > 0 {
			a.bucketCases[i].withActivity[b]++
		}
	}
}

func (a *accumulator) step(activity string) *stepAcc {
	s, ok := a.steps[activity]
	if !ok {
		s = &stepAcc{}
		a.steps[activity] = s
	}
	return s
}

// result builds the final, sorted Result.
func (a *accumulator) result(eventCount int) Result {
	r := Result{Cases: a.cases, Events: eventCount, Definitions: StatDefinitions()}

	for edge, waits := range a.edgeWaits {
		sorted := slices.Sorted(slices.Values(waits))
		r.Edges = append(r.Edges, Edge{
			From:          edge[0],
			To:            edge[1],
			Count:         len(waits),
			AvgSeconds:    mean(sorted),
			MedianSeconds: median(sorted),
		})
	}
	// Most frequent first; ties broken by name so the order is stable.
	slices.SortFunc(r.Edges, func(x, y Edge) int {
		if x.Count != y.Count {
			return y.Count - x.Count
		}
		return strings.Compare(x.From+variantSep+x.To, y.From+variantSep+y.To)
	})

	for key, n := range a.variantCases {
		r.Variants = append(r.Variants, Variant{
			Hash:       variantHash(key),
			Activities: a.variantActs[key],
			Cases:      n,
			Share:      ratio(n, a.cases),
		})
	}
	slices.SortFunc(r.Variants, func(x, y Variant) int {
		if x.Cases != y.Cases {
			return y.Cases - x.Cases
		}
		return slices.Compare(x.Activities, y.Activities)
	})

	for activity, s := range a.steps {
		sorted := slices.Sorted(slices.Values(s.waits))
		byWeekday := make(map[string]WeekdayWait)
		for day := time.Sunday; day <= time.Saturday; day++ {
			if n := s.weekdayCount[day]; n > 0 {
				byWeekday[day.String()] = WeekdayWait{Count: n, AvgSeconds: s.weekdaySum[day] / float64(n)}
			}
		}
		r.Steps = append(r.Steps, StepStat{
			Activity:          activity,
			Occurrences:       s.occurrences,
			Cases:             s.cases,
			RepeatOccurrences: s.occurrences - s.cases,
			ReworkRate:        ratio(s.reworkCases, s.cases),
			AvgWaitSeconds:    mean(sorted),
			P90WaitSeconds:    percentile(sorted, 0.90),
			WaitByWeekday:     byWeekday,
		})
	}
	slices.SortFunc(r.Steps, func(x, y StepStat) int {
		if x.Occurrences != y.Occurrences {
			return y.Occurrences - x.Occurrences
		}
		return strings.Compare(x.Activity, y.Activity)
	})

	// Findings and patterns keep the order of the config.
	for i, rule := range a.cfg.Rules {
		acc := a.ruleCases[i]
		samples := acc.affected[:min(len(acc.affected), maxSamples)]
		r.Findings = append(r.Findings, Finding{
			Kind:            rule.Kind,
			Description:     rule.Description,
			AffectedCases:   len(acc.affected),
			ApplicableCases: acc.applicable,
			Share:           ratio(len(acc.affected), acc.applicable),
			SampleCaseIDs:   append([]string{}, samples...), // copy; [] not null when empty
		})
	}

	for i, p := range a.cfg.Patterns {
		acc := a.bucketCases[i]
		buckets := make([]BucketResult, p.bucketCount())
		for b := range buckets {
			buckets[b] = BucketResult{
				Label:        p.bucketLabel(b),
				Cases:        acc.cases[b],
				WithActivity: acc.withActivity[b],
				Share:        ratio(acc.withActivity[b], acc.cases[b]),
			}
		}
		r.Patterns = append(r.Patterns, PatternResult{Attribute: p.Attribute, Activity: p.Activity, Buckets: buckets})
	}

	return r
}

// variantHash is a short, stable ID for a variant.
func variantHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// ratio returns part/whole, or 0 when whole is 0.
func ratio(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}
