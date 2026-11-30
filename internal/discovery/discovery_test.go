package discovery

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

const hour = 3600.0 // seconds

// step is one activity and the hours since the previous event in its case.
type step struct {
	activity   string
	afterHours float64
}

// buildCase creates a case starting at start; the first step's afterHours is ignored.
func buildCase(id string, start time.Time, amount string, steps ...step) []eventlog.Event {
	var events []eventlog.Event
	t := start
	for i, s := range steps {
		if i > 0 {
			t = t.Add(time.Duration(s.afterHours * float64(time.Hour)))
		}
		events = append(events, eventlog.Event{
			CaseID: id, Activity: s.activity, Timestamp: t,
			Attributes: map[string]string{"amount": amount},
		})
	}
	return events
}

// testLog has four cases whose statistics are easy to work out by hand.
//
//	A (Mon, $500):    Received → Review 10h → Approved 2h → Paid 1h
//	D (Tue, $800):    Received → Review 30h → Approved 2h → Paid 1h
//	B (Fri, $20,000): Received → Review 20h → Sent back 1h → Review 5h → Finance 3h → Approved 2h → Paid 1h
//	C (Mon, $15,000): Received → Approved 4h → Paid 1h   (no Review, no Finance)
func testLog() []eventlog.Event {
	monday := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	var events []eventlog.Event
	events = append(events, buildCase("A", monday, "500",
		step{"Received", 0}, step{"Review", 10}, step{"Approved", 2}, step{"Paid", 1})...)
	events = append(events, buildCase("D", monday.AddDate(0, 0, 1), "800",
		step{"Received", 0}, step{"Review", 30}, step{"Approved", 2}, step{"Paid", 1})...)
	events = append(events, buildCase("B", monday.AddDate(0, 0, 4), "20000",
		step{"Received", 0}, step{"Review", 20}, step{"Sent back", 1}, step{"Review", 5},
		step{"Finance", 3}, step{"Approved", 2}, step{"Paid", 1})...)
	events = append(events, buildCase("C", monday.Add(time.Hour), "15000",
		step{"Received", 0}, step{"Approved", 4}, step{"Paid", 1})...)
	return events
}

func testConfig() Config {
	return Config{
		Rules: []Rule{
			{Kind: "no_review", Description: "no review", Activity: "Review"},
			{Kind: "no_finance", Description: "big without finance", Activity: "Finance",
				When: &Condition{Attribute: "amount", Over: 10_000}},
		},
		Patterns: []Pattern{{Attribute: "amount", Activity: "Finance", UpperBounds: []float64{10_000}}},
	}
}

func mustDiscover(t *testing.T, events []eventlog.Event, cfg Config) Result {
	t.Helper()
	r, err := Discover(events, cfg)
	if err != nil {
		t.Fatalf("Discover() error: %v", err)
	}
	return r
}

func variant(cases int, share float64, activities ...string) Variant {
	return Variant{
		Hash:       variantHash(strings.Join(activities, variantSep)),
		Activities: activities,
		Cases:      cases,
		Share:      share,
	}
}

func TestDiscoverHandWorkedLog(t *testing.T) {
	r := mustDiscover(t, testLog(), testConfig())

	if r.Cases != 4 || r.Events != 18 {
		t.Errorf("cases, events = %d, %d; want 4, 18", r.Cases, r.Events)
	}

	wantEdges := []Edge{
		{From: "Approved", To: "Paid", Count: 4, AvgSeconds: 1 * hour, MedianSeconds: 1 * hour},
		{From: "Received", To: "Review", Count: 3, AvgSeconds: 20 * hour, MedianSeconds: 20 * hour},
		{From: "Review", To: "Approved", Count: 2, AvgSeconds: 2 * hour, MedianSeconds: 2 * hour},
		// Count ties are ordered by name.
		{From: "Finance", To: "Approved", Count: 1, AvgSeconds: 2 * hour, MedianSeconds: 2 * hour},
		{From: "Received", To: "Approved", Count: 1, AvgSeconds: 4 * hour, MedianSeconds: 4 * hour},
		{From: "Review", To: "Finance", Count: 1, AvgSeconds: 3 * hour, MedianSeconds: 3 * hour},
		{From: "Review", To: "Sent back", Count: 1, AvgSeconds: 1 * hour, MedianSeconds: 1 * hour},
		{From: "Sent back", To: "Review", Count: 1, AvgSeconds: 5 * hour, MedianSeconds: 5 * hour},
	}
	check(t, "edges", r.Edges, wantEdges)

	wantVariants := []Variant{
		variant(2, 0.5, "Received", "Review", "Approved", "Paid"),
		variant(1, 0.25, "Received", "Approved", "Paid"),
		variant(1, 0.25, "Received", "Review", "Sent back", "Review", "Finance", "Approved", "Paid"),
	}
	check(t, "variants", r.Variants, wantVariants)

	wantSteps := []StepStat{
		{Activity: "Approved", Occurrences: 4, Cases: 4, AvgWaitSeconds: 2.5 * hour, P90WaitSeconds: 4 * hour,
			WaitByWeekday: map[string]WeekdayWait{
				"Monday": {Count: 2, AvgSeconds: 3 * hour}, "Tuesday": {Count: 1, AvgSeconds: 2 * hour}, "Friday": {Count: 1, AvgSeconds: 2 * hour}}},
		{Activity: "Paid", Occurrences: 4, Cases: 4, AvgWaitSeconds: 1 * hour, P90WaitSeconds: 1 * hour,
			WaitByWeekday: map[string]WeekdayWait{
				"Monday": {Count: 2, AvgSeconds: 1 * hour}, "Tuesday": {Count: 1, AvgSeconds: 1 * hour}, "Friday": {Count: 1, AvgSeconds: 1 * hour}}},
		{Activity: "Received", Occurrences: 4, Cases: 4, WaitByWeekday: map[string]WeekdayWait{}},
		// Review: waits 10h, 30h, 20h, 5h. Case B reviews twice, so 1 of 3 cases is rework.
		{Activity: "Review", Occurrences: 4, Cases: 3, RepeatOccurrences: 1, ReworkRate: 1.0 / 3, AvgWaitSeconds: 16.25 * hour, P90WaitSeconds: 30 * hour,
			WaitByWeekday: map[string]WeekdayWait{
				"Monday": {Count: 1, AvgSeconds: 10 * hour}, "Tuesday": {Count: 1, AvgSeconds: 30 * hour}, "Friday": {Count: 2, AvgSeconds: 12.5 * hour}}},
		{Activity: "Finance", Occurrences: 1, Cases: 1, AvgWaitSeconds: 3 * hour, P90WaitSeconds: 3 * hour,
			WaitByWeekday: map[string]WeekdayWait{"Friday": {Count: 1, AvgSeconds: 3 * hour}}},
		{Activity: "Sent back", Occurrences: 1, Cases: 1, AvgWaitSeconds: 1 * hour, P90WaitSeconds: 1 * hour,
			WaitByWeekday: map[string]WeekdayWait{"Friday": {Count: 1, AvgSeconds: 1 * hour}}},
	}
	check(t, "steps", r.Steps, wantSteps)

	wantFindings := []Finding{
		{Kind: "no_review", Description: "no review", AffectedCases: 1, ApplicableCases: 4, Share: 0.25, SampleCaseIDs: []string{"C"}},
		// Only B and C are over 10,000; B has Finance, C doesn't.
		{Kind: "no_finance", Description: "big without finance", AffectedCases: 1, ApplicableCases: 2, Share: 0.5, SampleCaseIDs: []string{"C"}},
	}
	check(t, "findings", r.Findings, wantFindings)

	wantPatterns := []PatternResult{{
		Attribute: "amount", Activity: "Finance",
		Buckets: []BucketResult{
			{Label: "up to 10000", Cases: 2, WithActivity: 0, Share: 0},
			{Label: "over 10000", Cases: 2, WithActivity: 1, Share: 0.5},
		},
	}}
	check(t, "patterns", r.Patterns, wantPatterns)
}

func TestResultCarriesDefinitions(t *testing.T) {
	r := mustDiscover(t, testLog(), testConfig())

	if r.Definitions != StatDefinitions() {
		t.Error("Result.Definitions differs from StatDefinitions()")
	}
	// The agent relies on this sentence to explain what a step's wait includes.
	if !strings.Contains(r.Definitions.WaitBeforeStep, "Repeated occurrences are included") {
		t.Errorf("wait definition does not say repeats are included: %q", r.Definitions.WaitBeforeStep)
	}
	v := reflect.ValueOf(r.Definitions)
	for i := range v.NumField() {
		if v.Field(i).String() == "" {
			t.Errorf("definition %s is empty", v.Type().Field(i).Name)
		}
	}
}

func check[T any](t *testing.T, name string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got  %+v\n want %+v", name, got, want)
	}
}

func TestDiscoverIgnoresInputOrder(t *testing.T) {
	inOrder := mustDiscover(t, testLog(), testConfig())

	reversed := testLog()
	slices.Reverse(reversed)
	shuffled := mustDiscover(t, reversed, testConfig())

	if !reflect.DeepEqual(inOrder, shuffled) {
		t.Error("reversing the input events changed the result")
	}
}

func TestDiscoverKeepsInputOrderForEqualTimestamps(t *testing.T) {
	ts := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	events := []eventlog.Event{
		{CaseID: "A", Activity: "First", Timestamp: ts},
		{CaseID: "A", Activity: "Second", Timestamp: ts},
	}
	r := mustDiscover(t, events, Config{})

	want := []string{"First", "Second"}
	if len(r.Variants) != 1 || !slices.Equal(r.Variants[0].Activities, want) {
		t.Errorf("variants = %+v, want one variant %v", r.Variants, want)
	}
}

func TestDiscoverEmptyLog(t *testing.T) {
	r := mustDiscover(t, nil, testConfig())

	if r.Cases != 0 || len(r.Edges) != 0 || len(r.Variants) != 0 || len(r.Steps) != 0 {
		t.Errorf("empty log gave %+v, want no cases, edges, variants or steps", r)
	}
	for _, f := range r.Findings {
		if f.ApplicableCases != 0 || f.Share != 0 || f.SampleCaseIDs == nil {
			t.Errorf("finding %+v: want zero counts and an empty (not nil) sample list", f)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"empty config is valid", Config{}, false},
		{"invoice config is valid", InvoiceApprovalConfig(), false},
		{"rule without kind", Config{Rules: []Rule{{Activity: "x"}}}, true},
		{"rule without activity", Config{Rules: []Rule{{Kind: "k"}}}, true},
		{"condition without attribute", Config{Rules: []Rule{{Kind: "k", Activity: "x", When: &Condition{}}}}, true},
		{"pattern without bounds", Config{Patterns: []Pattern{{Attribute: "a", Activity: "x"}}}, true},
		{"pattern with unsorted bounds", Config{Patterns: []Pattern{{Attribute: "a", Activity: "x", UpperBounds: []float64{5, 5}}}}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if _, discoverErr := Discover(nil, tt.cfg); (discoverErr != nil) != tt.wantErr {
				t.Errorf("Discover() error = %v, wantErr %v", discoverErr, tt.wantErr)
			}
		})
	}
}

func TestBuckets(t *testing.T) {
	p := Pattern{Attribute: "amount", Activity: "x", UpperBounds: []float64{1000, 10000}}

	tests := []struct {
		value     float64
		wantIndex int
		wantLabel string
	}{
		{0, 0, "up to 1000"},
		{1000, 0, "up to 1000"}, // upper bounds are inclusive
		{1000.01, 1, "1000 to 10000"},
		{10000, 1, "1000 to 10000"},
		{10000.01, 2, "over 10000"},
	}
	for _, tt := range tests {
		i := p.bucketIndex(tt.value)
		if i != tt.wantIndex || p.bucketLabel(i) != tt.wantLabel {
			t.Errorf("value %v: bucket %d %q, want %d %q", tt.value, i, p.bucketLabel(i), tt.wantIndex, tt.wantLabel)
		}
	}
}

func TestStats(t *testing.T) {
	tests := []struct {
		name                 string
		sorted               []float64
		wantMean, wantMedian float64
		wantP90              float64
	}{
		{"empty", nil, 0, 0, 0},
		{"one value", []float64{5}, 5, 5, 5},
		{"odd count", []float64{1, 2, 3}, 2, 2, 3},
		{"even count averages the middle two", []float64{1, 2, 3, 10}, 4, 2.5, 10},
		{"one to ten", []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 5.5, 5.5, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mean(tt.sorted); got != tt.wantMean {
				t.Errorf("mean = %v, want %v", got, tt.wantMean)
			}
			if got := median(tt.sorted); got != tt.wantMedian {
				t.Errorf("median = %v, want %v", got, tt.wantMedian)
			}
			if got := percentile(tt.sorted, 0.9); got != tt.wantP90 {
				t.Errorf("p90 = %v, want %v", got, tt.wantP90)
			}
		})
	}
}
