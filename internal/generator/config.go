// Package generator produces a synthetic invoice-approval event log with
// known rules built in, plus a ground truth that describes those rules.
// The same Config, including Seed, always produces the same output.
package generator

import (
	"errors"
	"fmt"
	"time"
)

// Activity names in the invoice-approval process.
const (
	ActInvoiceReceived = "Invoice received"
	ActManagerReview   = "Manager review"
	ActSentBack        = "Sent back for correction"
	ActFinanceApproval = "Finance approval"
	ActApproved        = "Approved"
	ActPaid            = "Paid"
)

// Case attribute keys, stored on every event of a case.
const (
	AttrAmount     = "amount"
	AttrVendor     = "vendor"
	AttrDepartment = "department"
)

// AttributeKeys returns the case attributes in CSV column order.
func AttributeKeys() []string {
	return []string{AttrAmount, AttrVendor, AttrDepartment}
}

// Config controls the generator. Every rule parameter lives here, so the
// ground truth can report exactly what was used.
type Config struct {
	Cases int       // number of invoices
	Seed  uint64    // same seed, same output
	Start time.Time // first possible arrival date (UTC)

	// CasesPerBusinessDay sets how many business days the arrivals span.
	CasesPerBusinessDay int

	// Amounts are log-uniform between these bounds, so small invoices are
	// common and large ones rare.
	MinAmountCents int64
	MaxAmountCents int64

	ReworkRate            float64 // R2: share of reviewed invoices sent back once
	FinanceThresholdCents int64   // R3: amounts above this need Finance approval
	SkipReviewRate        float64 // R5: share of invoices that skip Manager review
	MissingFinanceRate    float64 // R6: share of over-threshold invoices without Finance approval

	Waits Waits

	// Spread randomizes every wait: mean × a factor in [1−Spread, 1+Spread).
	Spread float64
	// MaxExtraDelay adds a random delay in [0, MaxExtraDelay) to every wait.
	MaxExtraDelay time.Duration
}

// Waits are the mean waits before each step.
type Waits struct {
	Review       time.Duration // R4: arrival → first Manager review, Mon–Thu arrivals
	FridayReview time.Duration // R4: arrival → first Manager review, Friday arrivals
	SendBack     time.Duration // Manager review → Sent back for correction
	Correction   time.Duration // Sent back → second Manager review
	Finance      time.Duration // previous step → Finance approval
	Approval     time.Duration // previous step → Approved
	Payment      time.Duration // Approved → Paid
}

// DefaultConfig returns the configuration described in the project brief.
func DefaultConfig() Config {
	return Config{
		Cases:               3000,
		Seed:                42,
		Start:               time.Date(2026, time.January, 5, 0, 0, 0, 0, time.UTC), // a Monday
		CasesPerBusinessDay: 25,

		MinAmountCents: 100_00,    // $100
		MaxAmountCents: 50_000_00, // $50,000

		ReworkRate:            0.20,
		FinanceThresholdCents: 10_000_00, // $10,000
		SkipReviewRate:        0.05,
		MissingFinanceRate:    0.03,

		Waits: Waits{
			Review:       48 * time.Hour,
			FridayReview: 96 * time.Hour,
			SendBack:     2 * time.Hour,
			Correction:   24 * time.Hour,
			Finance:      24 * time.Hour,
			Approval:     4 * time.Hour,
			Payment:      24 * time.Hour,
		},
		Spread:        0.5,
		MaxExtraDelay: time.Hour,
	}
}

// Validate returns an error describing the first invalid setting.
func (c Config) Validate() error {
	switch {
	case c.Cases < 1:
		return errors.New("cases must be at least 1")
	case c.CasesPerBusinessDay < 1:
		return errors.New("cases per business day must be at least 1")
	case c.Start.IsZero():
		return errors.New("start date is required")
	case c.MinAmountCents < 1 || c.MaxAmountCents <= c.MinAmountCents:
		return errors.New("amounts must satisfy 0 < min < max")
	case c.FinanceThresholdCents < 0:
		return errors.New("finance threshold must not be negative")
	case c.Spread < 0 || c.Spread >= 1:
		return fmt.Errorf("spread must be in [0, 1), got %v", c.Spread)
	case c.MaxExtraDelay < 0:
		return errors.New("max extra delay must not be negative")
	}

	rates := []struct {
		name  string
		value float64
	}{
		{"rework rate", c.ReworkRate},
		{"skip review rate", c.SkipReviewRate},
		{"missing finance rate", c.MissingFinanceRate},
	}
	for _, r := range rates {
		if r.value < 0 || r.value > 1 {
			return fmt.Errorf("%s must be between 0 and 1, got %v", r.name, r.value)
		}
	}

	waits := []struct {
		name  string
		value time.Duration
	}{
		{"review wait", c.Waits.Review},
		{"Friday review wait", c.Waits.FridayReview},
		{"send-back wait", c.Waits.SendBack},
		{"correction wait", c.Waits.Correction},
		{"finance wait", c.Waits.Finance},
		{"approval wait", c.Waits.Approval},
		{"payment wait", c.Waits.Payment},
	}
	for _, w := range waits {
		if w.value <= 0 {
			return fmt.Errorf("%s must be positive, got %v", w.name, w.value)
		}
	}

	return nil
}
