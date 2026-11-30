package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEntry is one row for the append-only audit log.
type AuditEntry struct {
	Actor   string
	Action  string // e.g. "agent.tool_call"
	Details any    // stored as JSON
}

// AppendAudit adds an entry to the audit log. There is deliberately no way
// to change or delete entries, and the database rejects it too.
func (s *Store) AppendAudit(ctx context.Context, e AuditEntry) error {
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO audit_log (actor, action, details) VALUES ($1, $2, $3)`,
		e.Actor, e.Action, e.Details,
	); err != nil {
		return fmt.Errorf("appending %s to audit log: %w", e.Action, err)
	}
	return nil
}

// LatestSucceededRun returns the newest successful discovery run of a log,
// or ErrNotFound.
func (s *Store) LatestSucceededRun(ctx context.Context, logID int64) (Run, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+runColumns+` FROM discovery_runs
		WHERE log_id = $1 AND status = 'succeeded'
		ORDER BY id DESC LIMIT 1`, logID)
	if err != nil {
		return Run{}, fmt.Errorf("querying latest run of log %d: %w", logID, err)
	}
	run, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, fmt.Errorf("reading latest run of log %d: %w", logID, err)
	}
	return run.inUTC(), nil
}

// Activities returns the distinct activity names of a log, sorted.
func (s *Store) Activities(ctx context.Context, logID int64) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT activity FROM events WHERE log_id = $1 ORDER BY activity`, logID)
	if err != nil {
		return nil, fmt.Errorf("querying activities of log %d: %w", logID, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading activities of log %d: %w", logID, err)
	}
	return names, nil
}

// CaseFilter selects cases for FindCases. Nil or empty fields don't filter.
type CaseFilter struct {
	AmountOver      *float64 // amount > AmountOver
	AmountUpTo      *float64 // amount <= AmountUpTo
	HasActivity     string   // the case contains this activity
	SkippedActivity string   // the case does not contain this activity
	Limit           int      // how many cases to return
}

// CaseSummary describes one case found by FindCases.
type CaseSummary struct {
	CaseID     string            `json:"case_id"`
	Amount     *float64          `json:"amount"` // nil if the case has no numeric amount
	Activities []string          `json:"activities"`
	StartedAt  time.Time         `json:"started_at"`
	Attributes map[string]string `json:"attributes"`
}

// FindCases returns up to f.Limit matching cases, ordered by case ID, and
// the total number of matches.
func (s *Store) FindCases(ctx context.Context, logID int64, f CaseFilter) ([]CaseSummary, int, error) {
	// Amounts are attribute strings. Only values that look like numbers are
	// cast, so one bad value can't make the whole query fail.
	rows, err := s.pool.Query(ctx, `
		WITH per_case AS (
		    SELECT case_id,
		           max(CASE WHEN attributes->>'amount' ~ '^-?[0-9]+(\.[0-9]+)?$'
		                    THEN (attributes->>'amount')::numeric END) AS amount,
		           array_agg(activity ORDER BY ts, id)          AS activities,
		           min(ts)                                      AS started_at,
		           (array_agg(attributes ORDER BY ts, id))[1]   AS attributes
		    FROM events
		    WHERE log_id = $1
		    GROUP BY case_id
		)
		SELECT case_id, amount::double precision, activities, started_at, attributes,
		       count(*) OVER () AS total
		FROM per_case
		WHERE ($2::numeric IS NULL OR amount > $2)
		  AND ($3::numeric IS NULL OR amount <= $3)
		  AND ($4::text IS NULL OR $4 = ANY (activities))
		  AND ($5::text IS NULL OR NOT ($5 = ANY (activities)))
		ORDER BY case_id
		LIMIT $6`,
		logID, f.AmountOver, f.AmountUpTo, nullIfEmpty(f.HasActivity), nullIfEmpty(f.SkippedActivity), f.Limit)
	if err != nil {
		return nil, 0, fmt.Errorf("querying cases of log %d: %w", logID, err)
	}

	total := 0
	cases, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CaseSummary, error) {
		var c CaseSummary
		err := row.Scan(&c.CaseID, &c.Amount, &c.Activities, &c.StartedAt, &c.Attributes, &total)
		c.StartedAt = c.StartedAt.UTC()
		return c, err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("reading cases of log %d: %w", logID, err)
	}
	if cases == nil {
		cases = []CaseSummary{}
	}
	return cases, total, nil
}

// nullIfEmpty turns "" into SQL NULL (a nil *string).
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Spec statuses.
const (
	SpecDraft    = "draft"
	SpecApproved = "approved"
)

// Spec is one version of a process spec.
type Spec struct {
	ID        int64     `json:"id" db:"id"`
	RunID     int64     `json:"run_id" db:"run_id"`
	Version   int       `json:"version" db:"version"`
	ContentMD string    `json:"content_md" db:"content_md"`
	Status    string    `json:"status" db:"status"`
	CreatedBy string    `json:"created_by" db:"created_by"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
}

const specColumns = `s.id, s.run_id, s.version, s.content_md, s.status, s.created_by, s.created_at`

// InsertSpec adds a new version of the spec for a run (version = previous
// highest + 1, starting at 1). Existing versions are never changed.
func (s *Store) InsertSpec(ctx context.Context, runID int64, contentMD, status, createdBy string) (Spec, error) {
	rows, err := s.pool.Query(ctx, `
		INSERT INTO specs AS s (run_id, version, content_md, status, created_by)
		VALUES ($1, (SELECT coalesce(max(version), 0) + 1 FROM specs WHERE run_id = $1), $2, $3, $4)
		RETURNING `+specColumns, runID, contentMD, status, createdBy)
	if err != nil {
		return Spec{}, fmt.Errorf("inserting spec for run %d: %w", runID, err)
	}
	return collectSpec(rows, fmt.Sprintf("inserting spec for run %d", runID))
}

// CurrentSpec returns the newest version of the newest spec of a log, in
// any status, or ErrNotFound.
func (s *Store) CurrentSpec(ctx context.Context, logID int64) (Spec, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+specColumns+` FROM specs s JOIN discovery_runs r ON r.id = s.run_id
		WHERE r.log_id = $1
		ORDER BY s.run_id DESC, s.version DESC LIMIT 1`, logID)
	if err != nil {
		return Spec{}, fmt.Errorf("querying current spec of log %d: %w", logID, err)
	}
	return collectSpec(rows, fmt.Sprintf("reading current spec of log %d", logID))
}

// LatestApprovedSpec returns the newest approved spec version of a log, or
// ErrNotFound.
func (s *Store) LatestApprovedSpec(ctx context.Context, logID int64) (Spec, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+specColumns+` FROM specs s JOIN discovery_runs r ON r.id = s.run_id
		WHERE r.log_id = $1 AND s.status = 'approved'
		ORDER BY s.run_id DESC, s.version DESC LIMIT 1`, logID)
	if err != nil {
		return Spec{}, fmt.Errorf("querying approved spec of log %d: %w", logID, err)
	}
	return collectSpec(rows, fmt.Sprintf("reading approved spec of log %d", logID))
}

func collectSpec(rows pgx.Rows, doing string) (Spec, error) {
	spec, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Spec])
	if errors.Is(err, pgx.ErrNoRows) {
		return Spec{}, ErrNotFound
	}
	if err != nil {
		return Spec{}, fmt.Errorf("%s: %w", doing, err)
	}
	spec.CreatedAt = spec.CreatedAt.UTC()
	return spec, nil
}

// SpecChunk is a piece of a spec found by SearchSpecChunks.
type SpecChunk struct {
	ID       int64   `json:"chunk_id"`
	Position int     `json:"position"`
	Content  string  `json:"content"`
	Distance float64 `json:"distance"` // cosine distance: 0 = same direction, 2 = opposite
}

// SearchSpecChunks returns the chunks of one spec version closest to
// embedding by cosine distance (pgvector's <=> operator).
func (s *Store) SearchSpecChunks(ctx context.Context, specID int64, embedding []float32, limit int) ([]SpecChunk, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, position, content, embedding <=> $2::vector AS distance
		FROM spec_chunks
		WHERE spec_id = $1
		ORDER BY distance
		LIMIT $3`, specID, VectorLiteral(embedding), limit)
	if err != nil {
		return nil, fmt.Errorf("searching chunks of spec %d: %w", specID, err)
	}
	chunks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SpecChunk])
	if err != nil {
		return nil, fmt.Errorf("reading chunks of spec %d: %w", specID, err)
	}
	if chunks == nil {
		chunks = []SpecChunk{}
	}
	return chunks, nil
}

// VectorLiteral formats an embedding in pgvector's text format, e.g.
// "[0.1,0.25,-1]". Sending the text form and casting with ::vector avoids
// needing a pgvector client library.
func VectorLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// NewProposal is a proposed change to one section of a spec version.
type NewProposal struct {
	SpecID     int64
	Section    string
	ChangeMD   string // the full new Markdown body of the section
	Reason     string
	ProposedBy string
}

// Proposal is a stored spec change proposal.
type Proposal struct {
	ID          int64      `json:"id" db:"id"`
	SpecID      int64      `json:"spec_id" db:"spec_id"`
	SpecVersion int        `json:"spec_version" db:"spec_version"`
	Section     string     `json:"section" db:"section"`
	ChangeMD    string     `json:"change_md" db:"change_md"`
	Reason      string     `json:"reason" db:"reason"`
	ProposedBy  string     `json:"proposed_by" db:"proposed_by"`
	Status      string     `json:"status" db:"status"` // pending, approved or rejected
	DecidedBy   *string    `json:"decided_by" db:"decided_by"`
	DecidedAt   *time.Time `json:"decided_at" db:"decided_at"`
	CreatedAt   time.Time  `json:"created_at" db:"created_at"`
}

// CreateProposal stores a pending proposal. It only inserts into
// spec_change_proposals; the spec itself is never touched.
func (s *Store) CreateProposal(ctx context.Context, p NewProposal) (Proposal, error) {
	rows, err := s.pool.Query(ctx, `
		WITH inserted AS (
		    INSERT INTO spec_change_proposals (spec_id, section, change_md, reason, proposed_by)
		    VALUES ($1, $2, $3, $4, $5)
		    RETURNING *
		)
		SELECT `+proposalColumns+` FROM inserted p JOIN specs s ON s.id = p.spec_id`,
		p.SpecID, p.Section, p.ChangeMD, p.Reason, p.ProposedBy)
	if err != nil {
		return Proposal{}, fmt.Errorf("inserting proposal for spec %d: %w", p.SpecID, err)
	}
	proposal, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Proposal])
	if err != nil {
		return Proposal{}, fmt.Errorf("inserting proposal for spec %d: %w", p.SpecID, err)
	}
	proposal.inUTC()
	return proposal, nil
}
