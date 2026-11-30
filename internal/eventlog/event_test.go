package eventlog

import (
	"bytes"
	"testing"
	"time"
)

func TestWriteCSV(t *testing.T) {
	ts := time.Date(2026, time.January, 5, 9, 30, 0, 0, time.UTC)
	est := time.FixedZone("EST", -5*60*60)

	tests := []struct {
		name     string
		attrKeys []string
		events   []Event
		want     string
	}{
		{
			name:     "header only when there are no events",
			attrKeys: []string{"amount"},
			events:   nil,
			want:     "case_id,activity,timestamp,resource,amount\n",
		},
		{
			name:     "attributes follow attrKeys order and missing ones are empty",
			attrKeys: []string{"amount", "vendor"},
			events: []Event{{
				CaseID: "INV-1", Activity: "Paid", Timestamp: ts, Resource: "system:payments",
				Attributes: map[string]string{"amount": "12.50"},
			}},
			want: "case_id,activity,timestamp,resource,amount,vendor\n" +
				"INV-1,Paid,2026-01-05T09:30:00Z,system:payments,12.50,\n",
		},
		{
			name: "fields containing commas are quoted",
			events: []Event{{
				CaseID: "C1", Activity: "Review, final", Timestamp: ts, Resource: "ana",
			}},
			want: "case_id,activity,timestamp,resource\n" +
				"C1,\"Review, final\",2026-01-05T09:30:00Z,ana\n",
		},
		{
			name: "timestamps are converted to UTC",
			events: []Event{{
				CaseID: "C1", Activity: "Paid", Timestamp: time.Date(2026, time.January, 5, 4, 30, 0, 0, est), Resource: "x",
			}},
			want: "case_id,activity,timestamp,resource\n" +
				"C1,Paid,2026-01-05T09:30:00Z,x\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteCSV(&buf, tt.attrKeys, tt.events); err != nil {
				t.Fatalf("WriteCSV() error: %v", err)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("WriteCSV() output:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
