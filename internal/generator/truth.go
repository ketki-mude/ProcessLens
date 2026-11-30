package generator

import (
	"math"
	"time"
)

// GroundTruth records the parameters the generator used and what actually
// happened in the generated data, so discovery can be checked against it.
// Naming: "probability" is a configured value; "cases" and "rate" are
// counted from the generated invoices.
type GroundTruth struct {
	Seed       uint64   `json:"seed"`
	Cases      int      `json:"cases"`
	Events     int      `json:"events"`
	Start      string   `json:"start"`
	Arrivals   string   `json:"arrivals"`
	Activities []string `json:"activities"`

	StandardPath   StandardPathTruth   `json:"r1_standard_path"`
	Rework         ReworkTruth         `json:"r2_rework"`
	Finance        FinanceTruth        `json:"r3_finance_approval"`
	ReviewWait     ReviewWaitTruth     `json:"r4_review_wait"`
	SkippedReview  SkippedReviewTruth  `json:"r5_skipped_review"`
	MissingFinance MissingFinanceTruth `json:"r6_missing_finance"`
	Noise          NoiseTruth          `json:"noise"`
}

// StandardPathTruth describes R1, the normal path.
type StandardPathTruth struct {
	Path  []string `json:"path"`
	Cases int      `json:"cases"`
	Share float64  `json:"share"`
}

// ReworkTruth describes R2. Rate is Cases divided by Eligible, the cases
// that had a Manager review.
type ReworkTruth struct {
	Activity    string  `json:"activity"`
	SentBackVia string  `json:"sent_back_via"`
	Probability float64 `json:"probability"`
	Eligible    int     `json:"eligible_cases"`
	Cases       int     `json:"cases"`
	Rate        float64 `json:"rate"`
}

// FinanceTruth describes R3: amounts strictly above AmountOver need
// Finance approval.
type FinanceTruth struct {
	Activity           string  `json:"activity"`
	AmountOver         float64 `json:"amount_over"`
	CasesOver          int     `json:"cases_over"`
	CasesOverWithStep  int     `json:"cases_over_with_step"`
	CasesUnderWithStep int     `json:"cases_under_with_step"`
}

// ReviewWaitTruth describes R4: the wait from Invoice received to the first
// Manager review, by weekday of arrival. FridayRatio is the Friday mean
// divided by the pooled Monday–Thursday mean.
type ReviewWaitTruth struct {
	Activity          string             `json:"activity"`
	Measured          string             `json:"measured"`
	MeanHours         map[string]float64 `json:"configured_mean_hours"`
	RealizedMeanHours map[string]float64 `json:"realized_mean_hours"`
	FridayRatio       float64            `json:"realized_friday_ratio"`
}

// SkippedReviewTruth describes R5: cases with no Manager review.
type SkippedReviewTruth struct {
	Activity    string   `json:"activity"`
	Probability float64  `json:"probability"`
	Cases       int      `json:"cases"`
	Rate        float64  `json:"rate"`
	CaseIDs     []string `json:"case_ids"`
}

// MissingFinanceTruth describes R6: cases over the threshold without
// Finance approval. Probability and Rate are relative to cases over the
// threshold.
type MissingFinanceTruth struct {
	Probability float64  `json:"probability"`
	Cases       int      `json:"cases"`
	Rate        float64  `json:"rate"`
	CaseIDs     []string `json:"case_ids"`
}

// NoiseTruth describes the randomness applied to every wait.
type NoiseTruth struct {
	Spread               float64            `json:"spread"`
	MaxExtraDelayMinutes float64            `json:"max_extra_delay_minutes"`
	OtherMeanWaitHours   map[string]float64 `json:"other_mean_wait_hours"`
}

// reviewWeekdays are the days invoices can arrive on, in display order.
func reviewWeekdays() []time.Weekday {
	return []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}
}

// buildTruth counts what happened across all invoices.
func buildTruth(cfg Config, invoices []invoice, eventCount int) GroundTruth {
	var (
		standard, reviewed, sentBack, over, overWithFinance int
		skippedIDs                                          = []string{}
		missingIDs                                          = []string{}
		// Indexed by time.Weekday (Sunday = 0 … Saturday = 6).
		waitHoursSum [7]float64
		waitCount    [7]int
	)

	for _, inv := range invoices {
		hasFinance := inv.overThreshold && !inv.missingFinance
		if !inv.skipReview && !inv.sentBack && !hasFinance {
			standard++
		}

		if inv.skipReview {
			skippedIDs = append(skippedIDs, inv.id)
		} else {
			reviewed++
			if inv.sentBack {
				sentBack++
			}
			day := inv.arrival.Weekday()
			waitHoursSum[day] += inv.reviewWait.Hours()
			waitCount[day]++
		}

		if inv.overThreshold {
			over++
			if inv.missingFinance {
				missingIDs = append(missingIDs, inv.id)
			} else {
				overWithFinance++
			}
		}
	}

	configuredMeans := map[string]float64{}
	realizedMeans := map[string]float64{}
	var monThuSum float64
	var monThuCount int
	for _, day := range reviewWeekdays() {
		configuredMeans[day.String()] = round2(cfg.Waits.Review.Hours())
		if day == time.Friday {
			configuredMeans[day.String()] = round2(cfg.Waits.FridayReview.Hours())
		}
		realizedMeans[day.String()] = round2(divide(waitHoursSum[day], float64(waitCount[day])))
		if day != time.Friday {
			monThuSum += waitHoursSum[day]
			monThuCount += waitCount[day]
		}
	}
	fridayMean := divide(waitHoursSum[time.Friday], float64(waitCount[time.Friday]))
	monThuMean := divide(monThuSum, float64(monThuCount))

	return GroundTruth{
		Seed:     cfg.Seed,
		Cases:    len(invoices),
		Events:   eventCount,
		Start:    cfg.Start.Format(time.DateOnly),
		Arrivals: "Mon-Fri 08:00-18:00 UTC",
		Activities: []string{
			ActInvoiceReceived, ActManagerReview, ActSentBack, ActFinanceApproval, ActApproved, ActPaid,
		},
		StandardPath: StandardPathTruth{
			Path:  []string{ActInvoiceReceived, ActManagerReview, ActApproved, ActPaid},
			Cases: standard,
			Share: round4(divide(float64(standard), float64(len(invoices)))),
		},
		Rework: ReworkTruth{
			Activity:    ActManagerReview,
			SentBackVia: ActSentBack,
			Probability: cfg.ReworkRate,
			Eligible:    reviewed,
			Cases:       sentBack,
			Rate:        round4(divide(float64(sentBack), float64(reviewed))),
		},
		Finance: FinanceTruth{
			Activity:          ActFinanceApproval,
			AmountOver:        float64(cfg.FinanceThresholdCents) / 100,
			CasesOver:         over,
			CasesOverWithStep: overWithFinance,
			// Finance approval is only ever generated above the threshold.
			CasesUnderWithStep: 0,
		},
		ReviewWait: ReviewWaitTruth{
			Activity:          ActManagerReview,
			Measured:          "from Invoice received to the first Manager review, by weekday of arrival",
			MeanHours:         configuredMeans,
			RealizedMeanHours: realizedMeans,
			FridayRatio:       round4(divide(fridayMean, monThuMean)),
		},
		SkippedReview: SkippedReviewTruth{
			Activity:    ActManagerReview,
			Probability: cfg.SkipReviewRate,
			Cases:       len(skippedIDs),
			Rate:        round4(divide(float64(len(skippedIDs)), float64(len(invoices)))),
			CaseIDs:     skippedIDs,
		},
		MissingFinance: MissingFinanceTruth{
			Probability: cfg.MissingFinanceRate,
			Cases:       len(missingIDs),
			Rate:        round4(divide(float64(len(missingIDs)), float64(over))),
			CaseIDs:     missingIDs,
		},
		Noise: NoiseTruth{
			Spread:               cfg.Spread,
			MaxExtraDelayMinutes: cfg.MaxExtraDelay.Minutes(),
			OtherMeanWaitHours: map[string]float64{
				ActSentBack:                              round2(cfg.Waits.SendBack.Hours()),
				ActManagerReview + " (after correction)": round2(cfg.Waits.Correction.Hours()),
				ActFinanceApproval:                       round2(cfg.Waits.Finance.Hours()),
				ActApproved:                              round2(cfg.Waits.Approval.Hours()),
				ActPaid:                                  round2(cfg.Waits.Payment.Hours()),
			},
		},
	}
}

// divide returns a/b, or 0 when b is 0.
func divide(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }
func round4(x float64) float64 { return math.Round(x*10_000) / 10_000 }
