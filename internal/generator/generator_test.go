package generator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

func mustGenerate(t *testing.T, cfg Config) Result {
	t.Helper()
	res, err := Generate(cfg)
	if err != nil {
		t.Fatalf("Generate() error: %v", err)
	}
	return res
}

// encode renders a result exactly as the CLI writes it: CSV plus truth JSON.
func encode(t *testing.T, res Result) (csvOut, truthOut []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := eventlog.WriteCSV(&buf, AttributeKeys(), res.Events); err != nil {
		t.Fatalf("WriteCSV() error: %v", err)
	}
	truth, err := json.Marshal(res.Truth)
	if err != nil {
		t.Fatalf("json.Marshal(truth) error: %v", err)
	}
	return buf.Bytes(), truth
}

func TestGenerateIsDeterministic(t *testing.T) {
	cfg := DefaultConfig()

	csvA, truthA := encode(t, mustGenerate(t, cfg))
	csvB, truthB := encode(t, mustGenerate(t, cfg))

	if !bytes.Equal(csvA, csvB) {
		t.Error("same seed produced different CSV output")
	}
	if !bytes.Equal(truthA, truthB) {
		t.Error("same seed produced different ground truth")
	}

	cfg.Seed++
	csvC, _ := encode(t, mustGenerate(t, cfg))
	if bytes.Equal(csvA, csvC) {
		t.Error("different seeds produced identical CSV output")
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		modify  func(c *Config)
		wantErr bool
	}{
		{"default config is valid", func(*Config) {}, false},
		{"zero cases", func(c *Config) { c.Cases = 0 }, true},
		{"zero cases per business day", func(c *Config) { c.CasesPerBusinessDay = 0 }, true},
		{"missing start date", func(c *Config) { c.Start = time.Time{} }, true},
		{"max amount not above min", func(c *Config) { c.MaxAmountCents = c.MinAmountCents }, true},
		{"negative threshold", func(c *Config) { c.FinanceThresholdCents = -1 }, true},
		{"rate above 1", func(c *Config) { c.ReworkRate = 1.5 }, true},
		{"negative rate", func(c *Config) { c.SkipReviewRate = -0.1 }, true},
		{"spread of 1", func(c *Config) { c.Spread = 1 }, true},
		{"negative extra delay", func(c *Config) { c.MaxExtraDelay = -time.Second }, true},
		{"zero wait", func(c *Config) { c.Waits.Payment = 0 }, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tt.modify(&cfg)

			err := cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestRulesWithinTolerance checks that each rule shows up in the data at
// about the configured strength, for several seeds, so passing is not luck.
func TestRulesWithinTolerance(t *testing.T) {
	for _, seed := range []uint64{1, 42, 2026} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Seed = seed
			truth := mustGenerate(t, cfg).Truth

			ranges := []struct {
				name          string
				got, min, max float64
			}{
				{"R1 standard path share", truth.StandardPath.Share, 0.45, 0.65},
				{"R2 rework rate", truth.Rework.Rate, 0.17, 0.23},
				{"R4 Friday / Mon-Thu wait, first review", truth.ReviewWait.FirstReview.FridayRatio, 1.7, 2.3},
				{"R4 Friday / Mon-Thu wait, every review", truth.ReviewWait.EveryReview.FridayRatio, 1.7, 2.3},
				{"R5 skipped review rate", truth.SkippedReview.Rate, 0.035, 0.065},
				{"R6 missing finance rate", truth.MissingFinance.Rate, 0.01, 0.06},
			}
			for _, r := range ranges {
				if r.got < r.min || r.got > r.max {
					t.Errorf("%s = %.4f, want between %.3f and %.3f", r.name, r.got, r.min, r.max)
				}
			}

			// R3: every over-threshold case has Finance approval unless it is an R6 case.
			if got := truth.Finance.CasesOverWithStep + truth.MissingFinance.Cases; got != truth.Finance.CasesOver {
				t.Errorf("over-threshold cases with Finance (%d) + missing (%d) = %d, want %d",
					truth.Finance.CasesOverWithStep, truth.MissingFinance.Cases, got, truth.Finance.CasesOver)
			}
		})
	}
}

// TestEventsMatchGroundTruth recounts everything from the generated events
// alone and checks that the ground truth agrees exactly.
func TestEventsMatchGroundTruth(t *testing.T) {
	cfg := DefaultConfig()
	res := mustGenerate(t, cfg)
	truth := res.Truth
	threshold := float64(cfg.FinanceThresholdCents) / 100

	if len(res.Events) != truth.Events {
		t.Errorf("len(events) = %d, ground truth says %d", len(res.Events), truth.Events)
	}

	cases := map[string][]eventlog.Event{}
	for _, e := range res.Events {
		cases[e.CaseID] = append(cases[e.CaseID], e)
	}
	if len(cases) != truth.Cases {
		t.Fatalf("distinct cases = %d, ground truth says %d", len(cases), truth.Cases)
	}

	var standard, reviewed, sentBack, over, overWithFinance, underWithFinance int
	var skipped, missing []string
	// R4 waits in hours, by arrival weekday (indexed by time.Weekday).
	var firstSum, everySum [7]float64
	var firstCount, everyCount [7]int

	for id, evs := range cases {
		acts := make([]string, len(evs))
		for i, e := range evs {
			acts[i] = e.Activity
		}

		// Shape of every case.
		if acts[0] != ActInvoiceReceived {
			t.Errorf("%s: first activity = %q, want %q", id, acts[0], ActInvoiceReceived)
		}
		if !slices.Equal(acts[len(acts)-2:], []string{ActApproved, ActPaid}) {
			t.Errorf("%s: does not end with Approved, Paid: %v", id, acts)
		}
		for i := 1; i < len(evs); i++ {
			if !evs[i].Timestamp.After(evs[i-1].Timestamp) {
				t.Errorf("%s: event %d is not after event %d", id, i, i-1)
			}
		}
		arrival := evs[0].Timestamp
		if wd := arrival.Weekday(); wd == time.Saturday || wd == time.Sunday {
			t.Errorf("%s: arrives on a %s", id, wd)
		}
		if h := arrival.Hour(); h < 8 || h >= 18 {
			t.Errorf("%s: arrives at %02d:00 UTC, outside 08:00-18:00", id, h)
		}

		amount, err := strconv.ParseFloat(evs[0].Attributes[AttrAmount], 64)
		if err != nil {
			t.Fatalf("%s: parsing amount: %v", id, err)
		}

		// Recount each rule from the events.
		if slices.Equal(acts, truth.StandardPath.Path) {
			standard++
		}

		reviews := 0
		day := arrival.Weekday()
		for i, a := range acts {
			if a != ActManagerReview {
				continue
			}
			reviews++
			wait := evs[i].Timestamp.Sub(evs[i-1].Timestamp).Hours()
			everySum[day] += wait
			everyCount[day]++
			if reviews == 1 {
				firstSum[day] += wait
				firstCount[day]++
			}
		}
		switch reviews {
		case 0:
			skipped = append(skipped, id)
		case 1, 2:
			reviewed++
			if reviews == 2 {
				sentBack++
			}
		default:
			t.Errorf("%s: %d Manager reviews, want at most 2", id, reviews)
		}

		hasFinance := slices.Contains(acts, ActFinanceApproval)
		switch {
		case amount > threshold && hasFinance:
			over++
			overWithFinance++
		case amount > threshold:
			over++
			missing = append(missing, id)
		case hasFinance:
			underWithFinance++
		}
	}

	counts := []struct {
		name      string
		got, want int
	}{
		{"R1 standard path cases", standard, truth.StandardPath.Cases},
		{"R2 reviewed cases", reviewed, truth.Rework.Eligible},
		{"R2 sent back cases", sentBack, truth.Rework.Cases},
		{"R3 cases over threshold", over, truth.Finance.CasesOver},
		{"R3 over threshold with Finance", overWithFinance, truth.Finance.CasesOverWithStep},
		{"R3 under threshold with Finance", underWithFinance, truth.Finance.CasesUnderWithStep},
		{"R5 skipped review cases", len(skipped), truth.SkippedReview.Cases},
		{"R6 missing finance cases", len(missing), truth.MissingFinance.Cases},
	}
	for _, c := range counts {
		if c.got != c.want {
			t.Errorf("%s: counted %d from events, ground truth says %d", c.name, c.got, c.want)
		}
	}

	// Case IDs are zero-padded, so sorting them as strings gives arrival order.
	slices.Sort(skipped)
	slices.Sort(missing)
	if !slices.Equal(skipped, truth.SkippedReview.CaseIDs) {
		t.Error("R5 skipped-review case IDs differ between events and ground truth")
	}
	if !slices.Equal(missing, truth.MissingFinance.CaseIDs) {
		t.Error("R6 missing-finance case IDs differ between events and ground truth")
	}

	// R4: both wait measures, recomputed from timestamps.
	measures := []struct {
		name  string
		sum   [7]float64
		count [7]int
		truth WaitTruth
	}{
		{"first review", firstSum, firstCount, truth.ReviewWait.FirstReview},
		{"every review", everySum, everyCount, truth.ReviewWait.EveryReview},
	}
	for _, m := range measures {
		var allHours float64
		var allCount int
		for _, day := range reviewWeekdays() {
			allHours += m.sum[day]
			allCount += m.count[day]
			got := m.sum[day] / float64(m.count[day])
			if want := m.truth.MeanHours[day.String()]; math.Abs(got-want) > 0.01 {
				t.Errorf("R4 %s, %s: mean wait = %.2fh from events, ground truth says %.2fh", m.name, day, got, want)
			}
		}
		if allCount != m.truth.Waits {
			t.Errorf("R4 %s: %d waits in events, ground truth says %d", m.name, allCount, m.truth.Waits)
		}
		if got := allHours / float64(allCount); math.Abs(got-m.truth.OverallMeanHours) > 0.01 {
			t.Errorf("R4 %s: overall mean %.2fh from events, ground truth says %.2fh", m.name, got, m.truth.OverallMeanHours)
		}
	}
}
