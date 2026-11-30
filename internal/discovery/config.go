package discovery

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Config holds the process-specific checks. The engine itself knows nothing
// about invoices: rules and patterns are plain data.
type Config struct {
	Rules    []Rule
	Patterns []Pattern
}

// Rule is a conformance check: every case it applies to must contain Activity.
type Rule struct {
	Kind        string // stable identifier, e.g. "skipped_manager_review"
	Description string // shown to people
	Activity    string
	// When limits the rule to some cases. nil means every case.
	When *Condition
}

// Condition selects cases whose numeric Attribute is greater than Over.
// Cases without a numeric value for Attribute do not match.
type Condition struct {
	Attribute string
	Over      float64
}

// Pattern measures how often Activity occurs across ranges of a numeric
// case attribute, so thresholds (like $10,000) become visible.
// Bucket i covers (UpperBounds[i-1], UpperBounds[i]]; one extra bucket
// holds values above the last bound.
type Pattern struct {
	Attribute   string
	Activity    string
	UpperBounds []float64 // strictly increasing
}

// Validate reports the first problem in the config.
func (c Config) Validate() error {
	for i, r := range c.Rules {
		switch {
		case r.Kind == "":
			return fmt.Errorf("rule %d: kind is required", i+1)
		case r.Activity == "":
			return fmt.Errorf("rule %q: activity is required", r.Kind)
		case r.When != nil && r.When.Attribute == "":
			return fmt.Errorf("rule %q: condition attribute is required", r.Kind)
		}
	}
	for i, p := range c.Patterns {
		switch {
		case p.Attribute == "":
			return fmt.Errorf("pattern %d: attribute is required", i+1)
		case p.Activity == "":
			return fmt.Errorf("pattern %d: activity is required", i+1)
		case len(p.UpperBounds) == 0:
			return fmt.Errorf("pattern %d: at least one upper bound is required", i+1)
		}
		for j := 1; j < len(p.UpperBounds); j++ {
			if p.UpperBounds[j] <= p.UpperBounds[j-1] {
				return errors.New("pattern upper bounds must be strictly increasing")
			}
		}
	}
	return nil
}

// appliesTo reports whether the rule covers a case with these attributes.
func (r Rule) appliesTo(attrs map[string]string) bool {
	if r.When == nil {
		return true
	}
	v, ok := numericAttribute(attrs, r.When.Attribute)
	return ok && v > r.When.Over
}

func (p Pattern) bucketCount() int {
	return len(p.UpperBounds) + 1
}

// bucketIndex returns the bucket for value. BinarySearch finds the first
// bound >= value, which matches the "upper bound is inclusive" rule.
func (p Pattern) bucketIndex(value float64) int {
	i, _ := slices.BinarySearch(p.UpperBounds, value)
	return i
}

// bucketLabel describes bucket i, e.g. "up to 1000", "1000 to 2500", "over 25000".
func (p Pattern) bucketLabel(i int) string {
	n := len(p.UpperBounds)
	switch i {
	case 0:
		return "up to " + formatNumber(p.UpperBounds[0])
	case n:
		return "over " + formatNumber(p.UpperBounds[n-1])
	default:
		return formatNumber(p.UpperBounds[i-1]) + " to " + formatNumber(p.UpperBounds[i])
	}
}

func formatNumber(x float64) string {
	return strconv.FormatFloat(x, 'f', -1, 64)
}

// numericAttribute parses attrs[key] as a number.
func numericAttribute(attrs map[string]string, key string) (float64, bool) {
	raw, ok := attrs[key]
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
