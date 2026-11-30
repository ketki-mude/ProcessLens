package discovery_test

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/generator"
)

// TestDiscoveryFindsGroundTruth generates invoice logs with known rules
// (R1–R6), runs discovery and checks that every rule is found. Counts must
// match the ground truth exactly; rates must fall within tolerance.
func TestDiscoveryFindsGroundTruth(t *testing.T) {
	for _, seed := range []uint64{42, 1, 2026} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			cfg := generator.DefaultConfig()
			cfg.Seed = seed
			gen, err := generator.Generate(cfg)
			if err != nil {
				t.Fatalf("generating log: %v", err)
			}
			truth := gen.Truth

			r, err := discovery.Discover(gen.Events, discovery.InvoiceApprovalConfig())
			if err != nil {
				t.Fatalf("Discover() error: %v", err)
			}

			if r.Cases != truth.Cases || r.Events != truth.Events {
				t.Errorf("cases, events = %d, %d; want %d, %d", r.Cases, r.Events, truth.Cases, truth.Events)
			}

			t.Run("R1 standard path is the most common variant", func(t *testing.T) {
				top := r.Variants[0]
				if !slices.Equal(top.Activities, truth.StandardPath.Path) {
					t.Fatalf("top variant = %v, want %v", top.Activities, truth.StandardPath.Path)
				}
				if top.Cases != truth.StandardPath.Cases {
					t.Errorf("top variant has %d cases, want %d", top.Cases, truth.StandardPath.Cases)
				}
			})

			t.Run("R2 rework rate on Manager review", func(t *testing.T) {
				review := findStep(t, r, generator.ActManagerReview)
				if review.Cases != truth.Rework.Eligible {
					t.Errorf("cases with Manager review = %d, want %d", review.Cases, truth.Rework.Eligible)
				}
				want := float64(truth.Rework.Cases) / float64(truth.Rework.Eligible)
				if review.ReworkRate != want {
					t.Errorf("rework rate = %.6f, want %.6f", review.ReworkRate, want)
				}
				inRange(t, "rework rate", review.ReworkRate, 0.17, 0.23)

				// Each sent-back case has exactly one re-review.
				if review.RepeatOccurrences != truth.Rework.Cases {
					t.Errorf("repeat Manager reviews = %d, want %d", review.RepeatOccurrences, truth.Rework.Cases)
				}

				// Every rework loop shows up as a Sent back → Manager review edge.
				if e := findEdge(t, r, generator.ActSentBack, generator.ActManagerReview); e.Count != truth.Rework.Cases {
					t.Errorf("Sent back → Manager review count = %d, want %d", e.Count, truth.Rework.Cases)
				}
			})

			t.Run("R3 Finance approval above 10000 only", func(t *testing.T) {
				p := r.Patterns[0]
				bounds := discovery.InvoiceApprovalConfig().Patterns[0].UpperBounds
				for i, b := range p.Buckets {
					atOrBelow := i < len(bounds) && bounds[i] <= truth.Finance.AmountOver
					switch {
					case atOrBelow && b.Share != 0:
						t.Errorf("bucket %q: Finance share %.3f, want 0", b.Label, b.Share)
					case !atOrBelow && (b.Share < 0.9 || b.Share > 1):
						t.Errorf("bucket %q: Finance share %.3f, want between 0.9 and 1", b.Label, b.Share)
					}
				}

				f := findFinding(t, r, "missing_finance_approval")
				if f.ApplicableCases != truth.Finance.CasesOver {
					t.Errorf("cases over threshold = %d, want %d", f.ApplicableCases, truth.Finance.CasesOver)
				}
				if f.AffectedCases != truth.MissingFinance.Cases {
					t.Errorf("cases missing Finance approval = %d, want %d", f.AffectedCases, truth.MissingFinance.Cases)
				}
				checkSamples(t, f.SampleCaseIDs, truth.MissingFinance.CaseIDs)
			})

			t.Run("R4 Manager review is the bottleneck, twice as slow for Friday arrivals", func(t *testing.T) {
				slowest := r.Steps[0]
				for _, s := range r.Steps {
					if s.AvgWaitSeconds > slowest.AvgWaitSeconds {
						slowest = s
					}
				}
				if slowest.Activity != generator.ActManagerReview {
					t.Errorf("longest average wait is before %q, want %q", slowest.Activity, generator.ActManagerReview)
				}

				review := findStep(t, r, generator.ActManagerReview)
				inRange(t, "Friday / other weekdays wait ratio", fridayRatio(review), 1.7, 2.3)

				// Discovery's step waits use the "every review" definition, so
				// they must match that part of the ground truth exactly (the
				// truth is rounded to 0.01h and the ratio to 0.0001).
				every := truth.ReviewWait.EveryReview
				if review.Occurrences != every.Waits {
					t.Errorf("Manager review waits = %d, want %d", review.Occurrences, every.Waits)
				}
				near(t, "overall Manager review wait (hours)", review.AvgWaitSeconds/3600, every.OverallMeanHours, 0.01)
				for day, wantHours := range every.MeanHours {
					near(t, day+" Manager review wait (hours)", review.WaitByWeekday[day].AvgSeconds/3600, wantHours, 0.01)
				}
				near(t, "Friday ratio vs every-review truth", fridayRatio(review), every.FridayRatio, 0.0001)
			})

			t.Run("R5 cases skipping Manager review", func(t *testing.T) {
				f := findFinding(t, r, "skipped_manager_review")
				if f.AffectedCases != truth.SkippedReview.Cases || f.ApplicableCases != truth.Cases {
					t.Errorf("skipped %d of %d cases, want %d of %d",
						f.AffectedCases, f.ApplicableCases, truth.SkippedReview.Cases, truth.Cases)
				}
				inRange(t, "skipped review share", f.Share, 0.035, 0.065)
				checkSamples(t, f.SampleCaseIDs, truth.SkippedReview.CaseIDs)
			})

			// Shown with `go test -v`, so a reviewer can see what was discovered.
			review := findStep(t, r, generator.ActManagerReview)
			skipped := findFinding(t, r, "skipped_manager_review")
			missing := findFinding(t, r, "missing_finance_approval")
			t.Logf("discovered: top variant %.1f%% of cases | rework %.1f%% | review wait avg %.1fh over %d reviews (%d re-reviews), Friday %.1fh (%.2fx other days) | truth every-review Friday %.2fh, first-review Friday %.2fh | skipped review %d (%.1f%%) | over $10K without Finance %d of %d",
				100*r.Variants[0].Share, 100*review.ReworkRate,
				review.AvgWaitSeconds/3600, review.Occurrences, review.RepeatOccurrences,
				review.WaitByWeekday["Friday"].AvgSeconds/3600, fridayRatio(review),
				truth.ReviewWait.EveryReview.MeanHours["Friday"], truth.ReviewWait.FirstReview.MeanHours["Friday"],
				skipped.AffectedCases, 100*skipped.Share, missing.AffectedCases, missing.ApplicableCases)
		})
	}
}

// TestInvoiceConfigMatchesGenerator guards against the two packages
// spelling activity names differently.
func TestInvoiceConfigMatchesGenerator(t *testing.T) {
	known := []string{
		generator.ActInvoiceReceived, generator.ActManagerReview, generator.ActSentBack,
		generator.ActFinanceApproval, generator.ActApproved, generator.ActPaid,
	}
	cfg := discovery.InvoiceApprovalConfig()
	for _, rule := range cfg.Rules {
		if !slices.Contains(known, rule.Activity) {
			t.Errorf("rule %q uses unknown activity %q", rule.Kind, rule.Activity)
		}
	}
	for _, p := range cfg.Patterns {
		if !slices.Contains(known, p.Activity) {
			t.Errorf("pattern uses unknown activity %q", p.Activity)
		}
		if p.Attribute != generator.AttrAmount {
			t.Errorf("pattern attribute %q, want %q", p.Attribute, generator.AttrAmount)
		}
	}
}

// fridayRatio divides the Friday average wait by the pooled average of all
// other arrival weekdays.
func fridayRatio(s discovery.StepStat) float64 {
	var otherSum float64
	var otherCount int
	for day, w := range s.WaitByWeekday {
		if day != "Friday" {
			otherSum += w.AvgSeconds * float64(w.Count)
			otherCount += w.Count
		}
	}
	return s.WaitByWeekday["Friday"].AvgSeconds / (otherSum / float64(otherCount))
}

// checkSamples requires the samples to be the first IDs of the ground
// truth list (both are sorted), at most five of them.
func checkSamples(t *testing.T, samples, truthIDs []string) {
	t.Helper()
	want := truthIDs[:min(len(truthIDs), 5)]
	if !slices.Equal(samples, want) {
		t.Errorf("sample case IDs = %v, want %v", samples, want)
	}
}

func near(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	if math.Abs(got-want) > tolerance {
		t.Errorf("%s = %.4f, want %.4f (±%v)", name, got, want, tolerance)
	}
}

func inRange(t *testing.T, name string, got, low, high float64) {
	t.Helper()
	if got < low || got > high {
		t.Errorf("%s = %.4f, want between %.3f and %.3f", name, got, low, high)
	}
}

func findStep(t *testing.T, r discovery.Result, activity string) discovery.StepStat {
	t.Helper()
	for _, s := range r.Steps {
		if s.Activity == activity {
			return s
		}
	}
	t.Fatalf("no step statistics for %q", activity)
	return discovery.StepStat{}
}

func findEdge(t *testing.T, r discovery.Result, from, to string) discovery.Edge {
	t.Helper()
	for _, e := range r.Edges {
		if e.From == from && e.To == to {
			return e
		}
	}
	t.Fatalf("no edge %q → %q", from, to)
	return discovery.Edge{}
}

func findFinding(t *testing.T, r discovery.Result, kind string) discovery.Finding {
	t.Helper()
	for _, f := range r.Findings {
		if f.Kind == kind {
			return f
		}
	}
	t.Fatalf("no finding of kind %q", kind)
	return discovery.Finding{}
}
