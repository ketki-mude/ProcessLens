package store_test

import (
	"testing"

	"github.com/ketki-mude/processlens/internal/store"
)

func TestReplaceSection(t *testing.T) {
	md := "# Spec\n\n## Overview\nOld overview.\n\n## Rules\nOld rule one.\n\nOld rule two.\n\n## Open questions\nNone."

	tests := []struct {
		name    string
		section string
		body    string
		want    string
		wantOK  bool
	}{
		{
			name: "middle section", section: "Rules", body: "New rule.",
			want:   "# Spec\n\n## Overview\nOld overview.\n\n## Rules\n\nNew rule.\n\n## Open questions\nNone.",
			wantOK: true,
		},
		{
			name: "last section, case-insensitive", section: "open QUESTIONS", body: "  Who approves?  ",
			want:   "# Spec\n\n## Overview\nOld overview.\n\n## Rules\nOld rule one.\n\nOld rule two.\n\n## Open questions\n\nWho approves?",
			wantOK: true,
		},
		{name: "missing section", section: "Approvals", body: "x", want: md, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := store.ReplaceSection(md, tt.section, tt.body)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("ReplaceSection() = %v,\n%q\nwant %v,\n%q", ok, got, tt.wantOK, tt.want)
			}
		})
	}
}
