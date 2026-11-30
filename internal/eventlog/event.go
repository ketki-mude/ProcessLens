// Package eventlog defines the event record shared by the generator, ingest
// and discovery, and the CSV format used to exchange event logs.
package eventlog

import (
	"encoding/csv"
	"fmt"
	"io"
	"time"
)

// Event is one row of an event log: an activity that happened to a case.
type Event struct {
	CaseID    string
	Activity  string
	Timestamp time.Time
	Resource  string // the person or system that performed the activity
	// Attributes are case-level properties (for example amount or vendor),
	// repeated on every event of the case.
	Attributes map[string]string
}

// TimeFormat is the timestamp format used in CSV files. Timestamps are
// always written in UTC, e.g. 2026-01-05T09:30:00Z.
const TimeFormat = time.RFC3339

// WriteCSV writes events as CSV with a header row. The first four columns
// are case_id, activity, timestamp and resource; attrKeys names the
// attribute columns that follow, in order. A missing attribute is written
// as an empty field.
func WriteCSV(w io.Writer, attrKeys []string, events []Event) error {
	cw := csv.NewWriter(w)

	header := append([]string{"case_id", "activity", "timestamp", "resource"}, attrKeys...)
	if err := cw.Write(header); err != nil {
		return fmt.Errorf("writing csv header: %w", err)
	}

	// One row slice is reused for every event: Write copies the values into
	// its buffer immediately and keeps no reference to the slice.
	row := make([]string, len(header))
	for i, e := range events {
		row[0] = e.CaseID
		row[1] = e.Activity
		row[2] = e.Timestamp.UTC().Format(TimeFormat)
		row[3] = e.Resource
		for j, key := range attrKeys {
			row[4+j] = e.Attributes[key]
		}
		if err := cw.Write(row); err != nil {
			return fmt.Errorf("writing csv row %d: %w", i+1, err)
		}
	}

	// csv.Writer buffers output: Flush writes what is left, and Error
	// reports any write that failed along the way.
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("flushing csv: %w", err)
	}
	return nil
}
