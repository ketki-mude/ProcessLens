package generator

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// Result is a generated event log and the ground truth that describes it.
type Result struct {
	Events []eventlog.Event
	Truth  GroundTruth
}

// Generate builds the event log described by cfg.
func Generate(cfg Config) (Result, error) {
	if err := cfg.Validate(); err != nil {
		return Result{}, fmt.Errorf("invalid config: %w", err)
	}

	g := newGenerator(cfg)
	arrivals := g.arrivals()

	invoices := make([]invoice, len(arrivals))
	var events []eventlog.Event
	for i, arrival := range arrivals {
		invoices[i] = g.newInvoice(i, arrival)
		events = append(events, g.events(&invoices[i])...)
	}

	return Result{
		Events: events,
		Truth:  buildTruth(cfg, invoices, len(events)),
	}, nil
}

// generator holds the random source and the fixed lists that values are
// picked from. All randomness flows through rng, in a fixed order, which
// is what makes the output repeatable for a given seed.
type generator struct {
	cfg           Config
	rng           *rand.Rand
	vendors       []string
	departments   []string
	intakeSystems []string
}

func newGenerator(cfg Config) *generator {
	vendors := make([]string, 40)
	for i := range vendors {
		vendors[i] = fmt.Sprintf("VEND-%03d", i+1)
	}

	return &generator{
		cfg: cfg,
		// PCG takes a 128-bit seed; the second half is fixed at 0.
		rng:           rand.New(rand.NewPCG(cfg.Seed, 0)),
		vendors:       vendors,
		departments:   []string{"Engineering", "Facilities", "HR", "Marketing", "Operations", "Sales"},
		intakeSystems: []string{"system:ap-inbox", "system:supplier-portal"},
	}
}

// invoice is one generated case and the rule decisions made for it.
type invoice struct {
	id          string
	arrival     time.Time
	amountCents int64
	vendor      string
	department  string

	skipReview     bool          // R5: no Manager review at all
	sentBack       bool          // R2: sent back once, then reviewed again
	overThreshold  bool          // R3: amount above the Finance threshold
	missingFinance bool          // R6: over the threshold but no Finance approval
	reviewWait     time.Duration // R4: arrival → first Manager review (0 if skipped)
	correctionWait time.Duration // Sent back → second Manager review (0 if not sent back)
}

// arrivals returns one arrival time per case, sorted. Invoices arrive on
// business days (Mon–Fri) between 08:00 and 18:00 UTC.
func (g *generator) arrivals() []time.Time {
	const workdayStart, workdayLength = 8 * time.Hour, 10 * time.Hour

	days := businessDays(g.cfg.Start, ceilDiv(g.cfg.Cases, g.cfg.CasesPerBusinessDay))
	out := make([]time.Time, g.cfg.Cases)
	for i := range out {
		day := days[g.rng.IntN(len(days))]
		offset := time.Duration(g.rng.Int64N(int64(workdayLength/time.Second))) * time.Second
		out[i] = day.Add(workdayStart + offset)
	}

	// time.Time.Compare is a method expression: a func(a, b time.Time) int.
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// newInvoice draws the attributes and rule decisions for one case.
func (g *generator) newInvoice(index int, arrival time.Time) invoice {
	inv := invoice{
		id:          fmt.Sprintf("INV-%06d", index+1),
		arrival:     arrival,
		amountCents: g.amount(),
		vendor:      g.pick(g.vendors),
		department:  g.pick(g.departments),
	}

	inv.overThreshold = inv.amountCents > g.cfg.FinanceThresholdCents
	inv.skipReview = g.chance(g.cfg.SkipReviewRate)
	if !inv.skipReview {
		inv.sentBack = g.chance(g.cfg.ReworkRate)
		inv.reviewWait = g.wait(g.reviewMean(arrival.Weekday()))
	}
	if inv.overThreshold {
		inv.missingFinance = g.chance(g.cfg.MissingFinanceRate)
	}
	return inv
}

// events walks an invoice through the process and returns its events in
// time order. It also records the correction wait it draws on inv, for the
// ground truth.
func (g *generator) events(inv *invoice) []eventlog.Event {
	// All events of a case share one attributes map; it is never modified.
	attrs := map[string]string{
		AttrAmount:     formatCents(inv.amountCents),
		AttrVendor:     inv.vendor,
		AttrDepartment: inv.department,
	}

	var events []eventlog.Event
	t := inv.arrival
	add := func(activity, resource string) {
		events = append(events, eventlog.Event{
			CaseID:     inv.id,
			Activity:   activity,
			Timestamp:  t,
			Resource:   resource,
			Attributes: attrs,
		})
	}

	add(ActInvoiceReceived, g.pick(g.intakeSystems))

	if !inv.skipReview {
		manager := fmt.Sprintf("mgr-%s-%d", strings.ToLower(inv.department), 1+g.rng.IntN(2))
		t = t.Add(inv.reviewWait)
		add(ActManagerReview, manager)

		if inv.sentBack {
			t = t.Add(g.wait(g.cfg.Waits.SendBack))
			add(ActSentBack, manager)
			// Same draw, in the same order, as before: storing the value
			// doesn't change the random sequence or the generated data.
			inv.correctionWait = g.wait(g.cfg.Waits.Correction)
			t = t.Add(inv.correctionWait)
			add(ActManagerReview, manager)
		}
	}

	if inv.overThreshold && !inv.missingFinance {
		t = t.Add(g.wait(g.cfg.Waits.Finance))
		add(ActFinanceApproval, fmt.Sprintf("fin-ctrl-%d", 1+g.rng.IntN(3)))
	}

	t = t.Add(g.wait(g.cfg.Waits.Approval))
	add(ActApproved, "system:erp")

	t = t.Add(g.wait(g.cfg.Waits.Payment))
	add(ActPaid, "system:payments")

	return events
}

// reviewMean returns the mean wait before the first Manager review (R4).
func (g *generator) reviewMean(arrivalDay time.Weekday) time.Duration {
	if arrivalDay == time.Friday {
		return g.cfg.Waits.FridayReview
	}
	return g.cfg.Waits.Review
}

// wait returns a random duration around mean: mean scaled by a factor in
// [1−Spread, 1+Spread), plus up to MaxExtraDelay of noise, in whole seconds.
func (g *generator) wait(mean time.Duration) time.Duration {
	factor := 1 - g.cfg.Spread + 2*g.cfg.Spread*g.rng.Float64()
	d := time.Duration(float64(mean) * factor)
	if g.cfg.MaxExtraDelay > 0 {
		d += time.Duration(g.rng.Int64N(int64(g.cfg.MaxExtraDelay)))
	}
	return d.Truncate(time.Second)
}

// amount draws a log-uniform amount in cents between the configured bounds.
func (g *generator) amount() int64 {
	lo := math.Log(float64(g.cfg.MinAmountCents))
	hi := math.Log(float64(g.cfg.MaxAmountCents))
	return int64(math.Round(math.Exp(lo + g.rng.Float64()*(hi-lo))))
}

// chance returns true with probability p.
func (g *generator) chance(p float64) bool {
	return g.rng.Float64() < p
}

// pick returns a random element of options.
func (g *generator) pick(options []string) string {
	return options[g.rng.IntN(len(options))]
}

// businessDays returns the first n weekdays (Mon–Fri) on or after start's date.
func businessDays(start time.Time, n int) []time.Time {
	d := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	days := make([]time.Time, 0, n)
	for len(days) < n {
		if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday {
			days = append(days, d)
		}
		d = d.AddDate(0, 0, 1)
	}
	return days
}

// ceilDiv divides and rounds up, for positive integers.
func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}

// formatCents renders an amount in cents as dollars, e.g. 1234567 → "12345.67".
func formatCents(cents int64) string {
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}
