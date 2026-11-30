// Package eventlog defines the event record shared by the generator, ingest
// and discovery, and the CSV format used to exchange event logs.
package eventlog

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Event is one row of an event log: an activity that happened to a case.
// The JSON tags define the wire format of the ingest API.
type Event struct {
	CaseID    string    `json:"case_id"`
	Activity  string    `json:"activity"`
	Timestamp time.Time `json:"timestamp"`
	Resource  string    `json:"resource,omitempty"` // the person or system that did it
	// Attributes are case-level properties (for example amount or vendor),
	// repeated on every event of the case.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// TimeFormat is the timestamp format used in CSV files. Timestamps are
// always written in UTC, e.g. 2026-01-05T09:30:00Z.
const TimeFormat = time.RFC3339

// coreColumns are the CSV columns every event log starts with, in order.
func coreColumns() []string {
	return []string{"case_id", "activity", "timestamp", "resource"}
}

// WriteCSV writes events as CSV with a header row. The first four columns
// are case_id, activity, timestamp and resource; attrKeys names the
// attribute columns that follow, in order. A missing attribute is written
// as an empty field.
func WriteCSV(w io.Writer, attrKeys []string, events []Event) error {
	cw := csv.NewWriter(w)

	header := append(coreColumns(), attrKeys...)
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

// ReadCSV parses an event log in the format WriteCSV produces. The header
// must start with case_id, activity, timestamp, resource; further columns
// become attributes. Empty attribute values are left out of the map.
// Errors from r are wrapped, so callers can still detect them with errors.As.
func ReadCSV(r io.Reader) ([]Event, error) {
	cr := csv.NewReader(r)
	cr.ReuseRecord = true // Read reuses one slice; values are copied out below.

	header, err := cr.Read()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("the file is empty")
	}
	if err != nil {
		return nil, fmt.Errorf("reading header: %w", err)
	}

	// Spreadsheet programs often start UTF-8 files with a byte-order mark.
	header[0] = strings.TrimPrefix(header[0], "\ufeff")
	core := coreColumns()
	if len(header) < len(core) || !slices.Equal(header[:len(core)], core) {
		return nil, fmt.Errorf("header must start with %s", strings.Join(core, ","))
	}

	attrKeys := slices.Clone(header[len(core):])
	seen := make(map[string]bool, len(attrKeys))
	for _, key := range attrKeys {
		if key == "" {
			return nil, errors.New("header has an empty column name")
		}
		if seen[key] {
			return nil, fmt.Errorf("header has duplicate column %q", key)
		}
		seen[key] = true
	}

	var events []Event
	for {
		record, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading csv: %w", err)
		}

		ts, err := time.Parse(TimeFormat, record[2])
		if err != nil {
			line, _ := cr.FieldPos(2)
			return nil, fmt.Errorf("line %d: invalid timestamp %q (want RFC 3339, e.g. 2026-01-05T09:30:00Z)", line, record[2])
		}

		e := Event{
			CaseID:    record[0],
			Activity:  record[1],
			Timestamp: ts.UTC(),
			Resource:  record[3],
		}
		if len(attrKeys) > 0 {
			e.Attributes = make(map[string]string, len(attrKeys))
			for i, key := range attrKeys {
				if v := record[len(core)+i]; v != "" {
					e.Attributes[key] = v
				}
			}
		}
		events = append(events, e)
	}
	return events, nil
}
