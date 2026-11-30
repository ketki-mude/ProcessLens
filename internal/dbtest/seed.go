package dbtest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ketki-mude/processlens/internal/discovery"
	"github.com/ketki-mude/processlens/internal/generator"
	"github.com/ketki-mude/processlens/internal/store"
)

// Seeded is a fresh test schema holding the default generated invoice log
// (3,000 cases) and a succeeded discovery run over it.
type Seeded struct {
	Pool  *pgxpool.Pool
	Store *store.Store
	LogID int64
	Run   store.Run
	Gen   generator.Result
}

// SeedInvoiceLog creates a test schema (see New) and fills it.
func SeedInvoiceLog(t *testing.T) Seeded {
	t.Helper()
	pool := New(t)
	st := store.New(pool)
	ctx := t.Context()

	gen, err := generator.Generate(generator.DefaultConfig())
	if err != nil {
		t.Fatalf("generating log: %v", err)
	}
	l, err := st.CreateLog(ctx, "seeded invoice log")
	if err != nil {
		t.Fatalf("creating log: %v", err)
	}
	if _, err := st.InsertEvents(ctx, l.ID, gen.Events); err != nil {
		t.Fatalf("inserting events: %v", err)
	}
	result, err := discovery.Discover(gen.Events, discovery.InvoiceApprovalConfig())
	if err != nil {
		t.Fatalf("running discovery: %v", err)
	}
	run, err := st.CreateRun(ctx, l.ID)
	if err != nil {
		t.Fatalf("creating run: %v", err)
	}
	if err := st.MarkRunRunning(ctx, run.ID); err != nil {
		t.Fatalf("starting run: %v", err)
	}
	if err := st.SaveRunResult(ctx, run.ID, result); err != nil {
		t.Fatalf("saving results: %v", err)
	}
	return Seeded{Pool: pool, Store: st, LogID: l.ID, Run: run, Gen: gen}
}
