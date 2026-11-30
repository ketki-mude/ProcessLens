package eventlog

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestReadCSV(t *testing.T) {
	ts := time.Date(2026, time.January, 5, 9, 30, 0, 0, time.UTC)

	tests := []struct {
		name    string
		input   string
		want    []Event
		wantErr string // substring of the expected error; empty means success
	}{
		{
			name: "core columns and attributes, empty attribute left out",
			input: "case_id,activity,timestamp,resource,amount,vendor\n" +
				"INV-1,Paid,2026-01-05T09:30:00Z,system:payments,12.50,\n",
			want: []Event{{
				CaseID: "INV-1", Activity: "Paid", Timestamp: ts, Resource: "system:payments",
				Attributes: map[string]string{"amount": "12.50"},
			}},
		},
		{
			name:  "timestamp with offset is converted to UTC",
			input: "case_id,activity,timestamp,resource\nC1,Paid,2026-01-05T04:30:00-05:00,x\n",
			want:  []Event{{CaseID: "C1", Activity: "Paid", Timestamp: ts, Resource: "x"}},
		},
		{
			name:  "byte-order mark before the header is ignored",
			input: "\ufeffcase_id,activity,timestamp,resource\nC1,Paid,2026-01-05T09:30:00Z,x\n",
			want:  []Event{{CaseID: "C1", Activity: "Paid", Timestamp: ts, Resource: "x"}},
		},
		{
			name:  "header only gives no events",
			input: "case_id,activity,timestamp,resource\n",
			want:  nil,
		},
		{name: "empty file", input: "", wantErr: "empty"},
		{
			name:    "wrong core columns",
			input:   "case,activity,timestamp,resource\nC1,Paid,2026-01-05T09:30:00Z,x\n",
			wantErr: "header must start with case_id,activity,timestamp,resource",
		},
		{
			name:    "duplicate attribute column",
			input:   "case_id,activity,timestamp,resource,amount,amount\n",
			wantErr: `duplicate column "amount"`,
		},
		{
			name:    "bad timestamp reports the line",
			input:   "case_id,activity,timestamp,resource\nC1,Paid,05/01/2026,x\n",
			wantErr: "line 2: invalid timestamp",
		},
		{
			name:    "row with the wrong number of fields",
			input:   "case_id,activity,timestamp,resource\nC1,Paid,2026-01-05T09:30:00Z\n",
			wantErr: "wrong number of fields",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadCSV(strings.NewReader(tt.input))

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadCSV() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadCSV() unexpected error: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("ReadCSV() returned %d events, want %d", len(got), len(tt.want))
			}
			for i := range got {
				if !sameEvent(got[i], tt.want[i]) {
					t.Errorf("event %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestCSVRoundTrip checks that reading a written file and writing it again
// gives the same bytes.
func TestCSVRoundTrip(t *testing.T) {
	ts := time.Date(2026, time.January, 5, 9, 30, 0, 0, time.UTC)
	events := []Event{
		{CaseID: "A", Activity: "Start", Timestamp: ts, Resource: "ana", Attributes: map[string]string{"amount": "1.00", "vendor": "V, Inc."}},
		{CaseID: "A", Activity: "End", Timestamp: ts.Add(time.Hour), Attributes: map[string]string{"amount": "1.00"}},
	}
	keys := []string{"amount", "vendor"}

	var first bytes.Buffer
	if err := WriteCSV(&first, keys, events); err != nil {
		t.Fatalf("WriteCSV() error: %v", err)
	}
	read, err := ReadCSV(bytes.NewReader(first.Bytes()))
	if err != nil {
		t.Fatalf("ReadCSV() error: %v", err)
	}
	var second bytes.Buffer
	if err := WriteCSV(&second, keys, read); err != nil {
		t.Fatalf("WriteCSV() error: %v", err)
	}

	if first.String() != second.String() {
		t.Errorf("round trip changed the file:\nfirst:\n%s\nsecond:\n%s", first.String(), second.String())
	}
}

func sameEvent(a, b Event) bool {
	if a.CaseID != b.CaseID || a.Activity != b.Activity || a.Resource != b.Resource ||
		!a.Timestamp.Equal(b.Timestamp) || len(a.Attributes) != len(b.Attributes) {
		return false
	}
	for k, v := range a.Attributes {
		if b.Attributes[k] != v {
			return false
		}
	}
	return true
}
