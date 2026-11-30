package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrConflict means the row exists but is not in a state that allows the
// change (for example, approving a proposal that was already decided).
var ErrConflict = errors.New("conflict")

// LatestRun returns the newest discovery run of a log in any status, or
// ErrNotFound.
func (s *Store) LatestRun(ctx context.Context, logID int64) (Run, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+runColumns+` FROM discovery_runs WHERE log_id = $1 ORDER BY id DESC LIMIT 1`, logID)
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

// SpecVersions returns every spec version of a run, newest first.
func (s *Store) SpecVersions(ctx context.Context, runID int64) ([]Spec, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+specColumns+` FROM specs s WHERE s.run_id = $1 ORDER BY s.version DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("querying specs of run %d: %w", runID, err)
	}
	specs, err := pgx.CollectRows(rows, pgx.RowToStructByName[Spec])
	if err != nil {
		return nil, fmt.Errorf("reading specs of run %d: %w", runID, err)
	}
	for i := range specs {
		specs[i].CreatedAt = specs[i].CreatedAt.UTC()
	}
	if specs == nil {
		specs = []Spec{}
	}
	return specs, nil
}

// SpecChunkCount returns how many searchable passages a spec version has.
func (s *Store) SpecChunkCount(ctx context.Context, specID int64) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM spec_chunks WHERE spec_id = $1`, specID).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting chunks of spec %d: %w", specID, err)
	}
	return n, nil
}

// ApproveSpec marks a draft spec version as approved. Its content never
// changes; only the status does. Returns ErrNotFound or ErrConflict (already
// approved).
func (s *Store) ApproveSpec(ctx context.Context, specID int64, actor string) (Spec, error) {
	var spec Spec
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE specs AS s SET status = 'approved' WHERE s.id = $1 AND s.status = 'draft'
			RETURNING `+specColumns, specID)
		if err != nil {
			return err
		}
		spec, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Spec])
		if errors.Is(err, pgx.ErrNoRows) {
			return existsOrConflict(ctx, tx, `SELECT EXISTS (SELECT 1 FROM specs WHERE id = $1)`, specID)
		}
		if err != nil {
			return err
		}
		return appendAudit(ctx, tx, actor, "spec.approved",
			map[string]any{"spec_id": spec.ID, "run_id": spec.RunID, "version": spec.Version})
	})
	if err != nil {
		return Spec{}, fmt.Errorf("approving spec %d: %w", specID, err)
	}
	spec.CreatedAt = spec.CreatedAt.UTC()
	return spec, nil
}

// ProposalsForRun returns the change proposals for any spec version of a
// run, newest first.
func (s *Store) ProposalsForRun(ctx context.Context, runID int64) ([]Proposal, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+proposalColumns+`
		FROM spec_change_proposals p JOIN specs s ON s.id = p.spec_id
		WHERE s.run_id = $1 ORDER BY p.id DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("querying proposals of run %d: %w", runID, err)
	}
	proposals, err := pgx.CollectRows(rows, pgx.RowToStructByName[Proposal])
	if err != nil {
		return nil, fmt.Errorf("reading proposals of run %d: %w", runID, err)
	}
	for i := range proposals {
		proposals[i].inUTC()
	}
	if proposals == nil {
		proposals = []Proposal{}
	}
	return proposals, nil
}

const proposalColumns = `p.id, p.spec_id, s.version AS spec_version, p.section, p.change_md, p.reason,
	p.proposed_by, p.status, p.decided_by, p.decided_at, p.created_at`

// ApproveProposal applies a pending proposal of spec specID: it adds a new
// spec version whose content is the run's latest version with the
// proposal's section replaced. The new version keeps the latest version's
// status. Nothing existing is overwritten. Returns ErrNotFound, or
// ErrConflict if the proposal was already decided or its section is gone.
func (s *Store) ApproveProposal(ctx context.Context, specID, proposalID int64, actor string) (Spec, error) {
	var created Spec
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var section, changeMD, status string
		var runID int64
		err := tx.QueryRow(ctx, `
			SELECT p.section, p.change_md, p.status, s.run_id
			FROM spec_change_proposals p JOIN specs s ON s.id = p.spec_id
			WHERE p.id = $1 AND p.spec_id = $2
			FOR UPDATE OF p`, proposalID, specID).Scan(&section, &changeMD, &status, &runID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return fmt.Errorf("proposal %d is already %s: %w", proposalID, status, ErrConflict)
		}

		var latest Spec
		rows, err := tx.Query(ctx, `
			SELECT `+specColumns+` FROM specs s WHERE s.run_id = $1
			ORDER BY s.version DESC LIMIT 1 FOR UPDATE`, runID)
		if err != nil {
			return err
		}
		if latest, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Spec]); err != nil {
			return err
		}

		content, ok := ReplaceSection(latest.ContentMD, section, changeMD)
		if !ok {
			return fmt.Errorf("spec version %d has no section %q: %w", latest.Version, section, ErrConflict)
		}

		rows, err = tx.Query(ctx, `
			INSERT INTO specs AS s (run_id, version, content_md, status, created_by)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+specColumns,
			runID, latest.Version+1, content, latest.Status, actor)
		if err != nil {
			return err
		}
		if created, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Spec]); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			UPDATE spec_change_proposals SET status = 'approved', decided_by = $2, decided_at = now()
			WHERE id = $1`, proposalID, actor); err != nil {
			return err
		}
		return appendAudit(ctx, tx, actor, "spec.proposal_approved", map[string]any{
			"proposal_id": proposalID, "section": section, "new_spec_id": created.ID, "new_version": created.Version,
		})
	})
	if err != nil {
		return Spec{}, fmt.Errorf("approving proposal %d: %w", proposalID, err)
	}
	created.CreatedAt = created.CreatedAt.UTC()
	return created, nil
}

// RejectProposal marks a pending proposal of spec specID as rejected.
func (s *Store) RejectProposal(ctx context.Context, specID, proposalID int64, actor string) (Proposal, error) {
	var p Proposal
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			WITH updated AS (
			    UPDATE spec_change_proposals SET status = 'rejected', decided_by = $3, decided_at = now()
			    WHERE id = $1 AND spec_id = $2 AND status = 'pending'
			    RETURNING *
			)
			SELECT `+proposalColumns+` FROM updated p JOIN specs s ON s.id = p.spec_id`,
			proposalID, specID, actor)
		if err != nil {
			return err
		}
		p, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Proposal])
		if errors.Is(err, pgx.ErrNoRows) {
			return existsOrConflict(ctx, tx,
				`SELECT EXISTS (SELECT 1 FROM spec_change_proposals WHERE id = $1)`, proposalID)
		}
		if err != nil {
			return err
		}
		return appendAudit(ctx, tx, actor, "spec.proposal_rejected",
			map[string]any{"proposal_id": proposalID, "spec_id": specID, "section": p.Section})
	})
	if err != nil {
		return Proposal{}, fmt.Errorf("rejecting proposal %d: %w", proposalID, err)
	}
	p.inUTC()
	return p, nil
}

// existsOrConflict turns "no row was updated" into ErrNotFound (the row
// doesn't exist) or ErrConflict (it exists but was in the wrong state).
func existsOrConflict(ctx context.Context, tx pgx.Tx, existsSQL string, id int64) error {
	var exists bool
	if err := tx.QueryRow(ctx, existsSQL, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return ErrConflict
}

func appendAudit(ctx context.Context, tx pgx.Tx, actor, action string, details any) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (actor, action, details) VALUES ($1, $2, $3)`, actor, action, details)
	return err
}

func (p *Proposal) inUTC() {
	p.CreatedAt = p.CreatedAt.UTC()
	if p.DecidedAt != nil {
		t := p.DecidedAt.UTC()
		p.DecidedAt = &t
	}
}

// ReplaceSection returns md with the body under the "## section" heading
// (up to the next "## " heading) replaced by body. It reports false if the
// section doesn't exist. Matching ignores case.
func ReplaceSection(md, section, body string) (string, bool) {
	lines := strings.Split(md, "\n")
	start := -1
	for i, line := range lines {
		if title, ok := strings.CutPrefix(line, "## "); ok && strings.EqualFold(strings.TrimSpace(title), section) {
			start = i
			break
		}
	}
	if start < 0 {
		return md, false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}

	replacement := []string{lines[start], "", strings.TrimSpace(body)}
	if end < len(lines) {
		replacement = append(replacement, "")
	}
	out := append(append(append([]string{}, lines[:start]...), replacement...), lines[end:]...)
	return strings.Join(out, "\n"), true
}
