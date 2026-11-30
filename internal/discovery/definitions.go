package discovery

// Definitions says in plain words what each statistic measures, so the UI
// and the agent can explain a number instead of only quoting it.
type Definitions struct {
	WaitBeforeStep    string `json:"wait_before_step"`
	WaitByWeekday     string `json:"wait_by_weekday"`
	P90Wait           string `json:"p90_wait"`
	RepeatOccurrences string `json:"repeat_occurrences"`
	ReworkRate        string `json:"rework_rate"`
	EdgeDuration      string `json:"edge_duration"`
	VariantShare      string `json:"variant_share"`
	FindingShare      string `json:"finding_share"`
	BucketShare       string `json:"bucket_share"`
}

// StatDefinitions returns the definitions this engine uses. They are fixed
// text, so results loaded later from the database can be explained the
// same way.
func StatDefinitions() Definitions {
	return Definitions{
		WaitBeforeStep: "Time from the previous event in the same case to this step, averaged over every occurrence of the step. " +
			"Repeated occurrences are included: for example, a second review after a case was sent back for correction " +
			"counts too, and its wait is the time since the case was sent back. The first event of a case has no wait.",
		WaitByWeekday:     "The same waits, grouped by the weekday (UTC) on which the case's first event happened.",
		P90Wait:           "90th percentile of the waits before this step (nearest-rank): 90% of the waits were this long or shorter.",
		RepeatOccurrences: "Occurrences beyond the first one in each case (occurrences minus cases). Their waits are included in the wait statistics.",
		ReworkRate:        "Share of the cases containing this step in which it happened more than once.",
		EdgeDuration:      "Time between two consecutive events in the same case, from the first activity to the second.",
		VariantShare:      "Share of all cases that followed exactly this sequence of activities.",
		FindingShare:      "Affected cases divided by the cases the rule applies to.",
		BucketShare:       "Share of the cases in this attribute range that contain the activity.",
	}
}
