package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ketki-mude/processlens/internal/dbtest"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/store"
)

func TestAuditLogIsAppendOnly(t *testing.T) {
	pool := dbtest.New(t)
	st := store.New(pool)
	ctx := t.Context()

	if err := st.AppendAudit(ctx, store.AuditEntry{Actor: "tester", Action: "test.event", Details: map[string]any{"n": 1}}); err != nil {
		t.Fatalf("AppendAudit() error: %v", err)
	}

	for _, sql := range []string{
		`UPDATE audit_log SET actor = 'someone else'`,
		`DELETE FROM audit_log`,
		`TRUNCATE audit_log`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("%q succeeded, want the database to refuse it", sql)
		}
	}

	var actor string
	var n int
	if err := pool.QueryRow(ctx, `SELECT actor, (details->>'n')::int FROM audit_log`).Scan(&actor, &n); err != nil {
		t.Fatalf("reading audit log: %v", err)
	}
	if actor != "tester" || n != 1 {
		t.Errorf("audit row = %q, %d; want it unchanged", actor, n)
	}
}

func TestFindCases(t *testing.T) {
	s := dbtest.SeedInvoiceLog(t)
	st, logID, run, truth := s.Store, s.LogID, s.Run, s.Gen.Truth
	ctx := t.Context()

	latest, err := st.LatestSucceededRun(ctx, logID)
	if err != nil || latest.ID != run.ID {
		t.Fatalf("LatestSucceededRun() = %+v, %v; want run %d", latest, err, run.ID)
	}

	activities, err := st.Activities(ctx, logID)
	if err != nil {
		t.Fatalf("Activities() error: %v", err)
	}
	if len(activities) != len(truth.Activities) {
		t.Errorf("Activities() = %v, want the %d generated activities", activities, len(truth.Activities))
	}

	over := truth.Finance.AmountOver
	tests := []struct {
		name      string
		filter    store.CaseFilter
		wantTotal int
	}{
		{"skipped Manager review (R5)", store.CaseFilter{SkippedActivity: generator.ActManagerReview, Limit: 20}, truth.SkippedReview.Cases},
		{"over $10K without Finance approval (R6)", store.CaseFilter{AmountOver: &over, SkippedActivity: generator.ActFinanceApproval, Limit: 20}, truth.MissingFinance.Cases},
		{"over $10K", store.CaseFilter{AmountOver: &over, Limit: 5}, truth.Finance.CasesOver},
		{"up to $10K with Finance approval (none, R3)", store.CaseFilter{AmountUpTo: &over, HasActivity: generator.ActFinanceApproval, Limit: 20}, 0},
		{"sent back (R2)", store.CaseFilter{HasActivity: generator.ActSentBack, Limit: 20}, truth.Rework.Cases},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cases, total, err := st.FindCases(ctx, logID, tt.filter)
			if err != nil {
				t.Fatalf("FindCases() error: %v", err)
			}
			if total != tt.wantTotal {
				t.Errorf("total = %d, want %d", total, tt.wantTotal)
			}
			if want := min(tt.wantTotal, tt.filter.Limit); len(cases) != want {
				t.Errorf("returned %d cases, want %d", len(cases), want)
			}
			for _, c := range cases {
				if c.Amount == nil || len(c.Activities) == 0 || c.Attributes["vendor"] == "" {
					t.Errorf("case %+v is missing its amount, activities or attributes", c)
				}
			}
		})
	}

	// R5's sample case IDs come first, because results are sorted by case ID.
	cases, _, err := st.FindCases(ctx, logID, store.CaseFilter{SkippedActivity: generator.ActManagerReview, Limit: 3})
	if err != nil {
		t.Fatalf("FindCases() error: %v", err)
	}
	for i, c := range cases {
		if c.CaseID != truth.SkippedReview.CaseIDs[i] {
			t.Errorf("case %d = %s, want %s", i, c.CaseID, truth.SkippedReview.CaseIDs[i])
		}
	}
}

func TestSpecsSearchAndProposals(t *testing.T) {
	s := dbtest.SeedInvoiceLog(t)
	pool, st, logID, run := s.Pool, s.Store, s.LogID, s.Run
	ctx := t.Context()

	if _, err := st.CurrentSpec(ctx, logID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CurrentSpec(no specs) error = %v, want ErrNotFound", err)
	}

	v1, err := st.InsertSpec(ctx, run.ID, "## Overview\nv1", store.SpecApproved, "worker")
	if err != nil {
		t.Fatalf("InsertSpec() error: %v", err)
	}
	v2, err := st.InsertSpec(ctx, run.ID, "## Overview\nv2 draft", store.SpecDraft, "ana")
	if err != nil {
		t.Fatalf("InsertSpec() error: %v", err)
	}
	if v1.Version != 1 || v2.Version != 2 {
		t.Errorf("versions = %d, %d; want 1, 2", v1.Version, v2.Version)
	}

	current, err := st.CurrentSpec(ctx, logID)
	if err != nil || current.ID != v2.ID {
		t.Errorf("CurrentSpec() = %+v, %v; want version 2", current, err)
	}
	approved, err := st.LatestApprovedSpec(ctx, logID)
	if err != nil || approved.ID != v1.ID {
		t.Errorf("LatestApprovedSpec() = %+v, %v; want version 1", approved, err)
	}

	// Three chunks pointing in different directions; the query is closest to the second.
	insertChunk(t, pool, v1.ID, 1, "about rules", axis(0))
	insertChunk(t, pool, v1.ID, 2, "about bottlenecks", axis(1))
	insertChunk(t, pool, v1.ID, 3, "about compliance", axis(2))
	query := axis(1)
	query[0] = 0.2 // slightly toward chunk 1, still nearest chunk 2

	chunks, err := st.SearchSpecChunks(ctx, v1.ID, query, 2)
	if err != nil {
		t.Fatalf("SearchSpecChunks() error: %v", err)
	}
	if len(chunks) != 2 || chunks[0].Content != "about bottlenecks" || chunks[1].Content != "about rules" {
		t.Errorf("SearchSpecChunks() = %+v, want bottlenecks then rules", chunks)
	}

	p, err := st.CreateProposal(ctx, store.NewProposal{
		SpecID: v2.ID, Section: "Overview", ChangeMD: "new text", Reason: "test", ProposedBy: "agent",
	})
	if err != nil {
		t.Fatalf("CreateProposal() error: %v", err)
	}
	if p.Status != "pending" || p.SpecID != v2.ID {
		t.Errorf("proposal = %+v, want pending for spec %d", p, v2.ID)
	}
}

// axis returns a 768-dimensional unit vector along dimension i.
func axis(i int) []float32 {
	v := make([]float32, 768)
	v[i] = 1
	return v
}

func insertChunk(t *testing.T, pool *pgxpool.Pool, specID int64, position int, content string, embedding []float32) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO spec_chunks (spec_id, position, content, embedding) VALUES ($1, $2, $3, $4::vector)`,
		specID, position, content, store.VectorLiteral(embedding))
	if err != nil {
		t.Fatalf("inserting chunk: %v", err)
	}
}
