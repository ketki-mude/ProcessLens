package discovery

// InvoiceApprovalConfig returns the conformance rules and attribute pattern
// for the invoice-approval process. Activity names are plain strings so this
// package doesn't depend on the synthetic data generator; a test checks that
// they match the generator's names.
func InvoiceApprovalConfig() Config {
	return Config{
		Rules: []Rule{
			{
				Kind:        "skipped_manager_review",
				Description: "Invoice processed without a Manager review",
				Activity:    "Manager review",
			},
			{
				Kind:        "missing_finance_approval",
				Description: "Invoice over $10,000 without Finance approval",
				Activity:    "Finance approval",
				When:        &Condition{Attribute: "amount", Over: 10_000},
			},
		},
		Patterns: []Pattern{
			{
				Attribute:   "amount",
				Activity:    "Finance approval",
				UpperBounds: []float64{1_000, 2_500, 5_000, 7_500, 10_000, 12_500, 15_000, 25_000},
			},
		},
	}
}
