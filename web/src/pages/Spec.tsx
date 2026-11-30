import { useState } from 'react';
import { api, type Proposal, type Spec as SpecDoc } from '../api';
import { useApp, useStage } from '../context';
import { formatDate } from '../format';
import { useAsync } from '../hooks';
import { Markdown } from '../markdown';
import { Empty, ErrorBox, Loading, StatusChip } from '../components/States';

export function Spec() {
  const { logId } = useApp();
  const specStage = useStage('spec');
  // Reload whenever the spec stage changes (written, approved, new version).
  const view = useAsync(logId === null ? null : () => api.specView(logId), [logId, specStage?.status, specStage?.detail]);
  const [shownId, setShownId] = useState<number | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const act = async (label: string, action: () => Promise<unknown>) => {
    setBusy(label);
    setActionError(null);
    try {
      await action();
      setShownId(null);
      view.reload();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(null);
    }
  };

  if (logId === null) return <Empty title="No event log yet">Run the demo to create one.</Empty>;
  if (view.error) return <ErrorBox message={view.error} onRetry={view.reload} />;
  if (!view.data) return <Loading label="Loading the spec…" />;

  const { spec, versions, proposals, job, run_id } = view.data;
  if (!spec) {
    if (job?.status === 'failed' && run_id !== null) {
      return (
        <div className="state state-error" role="alert">
          <strong>The worker couldn't write the spec</strong>
          <div>{job.error}</div>
          <button className="button" disabled={busy !== null} onClick={() => act('retry', () => api.requestSpec(run_id))}>
            Try again
          </button>
          {actionError && <div>{actionError}</div>}
        </div>
      );
    }
    if (job && (job.status === 'queued' || job.status === 'running')) {
      return <Loading label={job.status === 'queued' ? 'The spec is queued for the worker…' : 'The worker is writing the spec with Gemini…'} />;
    }
    return <Empty title="No spec yet">The spec is written automatically after discovery finishes.</Empty>;
  }

  const shown: SpecDoc = versions.find((v) => v.id === shownId) ?? spec;
  const pending = proposals.filter((p) => p.status === 'pending');

  return (
    <div className="spec-layout">
      <article className="card spec-doc">
        <div className="card-head spec-head">
          <div>
            <h2>
              Process spec · version {shown.version} <StatusChip status={shown.status} />
            </h2>
            <span className="muted">
              Written by {shown.created_by} · {formatDate(shown.created_at)}
              {shown.id !== spec.id && ' · older version'}
            </span>
          </div>
          {shown.id === spec.id && spec.status === 'draft' && (
            <button className="button primary" disabled={busy !== null} onClick={() => act('approve', () => api.approveSpec(spec.id))}>
              {busy === 'approve' ? 'Approving…' : 'Approve this version'}
            </button>
          )}
        </div>
        {actionError && <ErrorBox message={actionError} />}
        {shown.status === 'draft' && shown.id === spec.id && (
          <p className="note">Drafts are not searchable by the agent. Approving makes this version the one search_spec uses.</p>
        )}
        <Markdown text={shown.content_md} />
      </article>

      <aside className="stack">
        <section className="card">
          <h2>Proposed changes</h2>
          <p className="muted small">
            The agent can only propose changes. Nothing changes until a person approves it, and approving creates a new
            version instead of editing this one.
          </p>
          {proposals.length === 0 && <Empty title="No proposals">Ask the agent to change the spec to see one here.</Empty>}
          {pending.length === 0 && proposals.length > 0 && <p className="muted small">No pending proposals.</p>}
          {proposals.map((p) => (
            <ProposalCard
              key={p.id}
              proposal={p}
              busy={busy}
              onApprove={() => act(`approve-${p.id}`, () => api.approveProposal(p.spec_id, p.id))}
              onReject={() => act(`reject-${p.id}`, () => api.rejectProposal(p.spec_id, p.id))}
            />
          ))}
        </section>

        <section className="card">
          <h2>Versions</h2>
          <ul className="versions">
            {versions.map((v) => (
              <li key={v.id}>
                <button className={`link-button ${v.id === shown.id ? 'active' : ''}`} onClick={() => setShownId(v.id)}>
                  v{v.version}
                </button>
                <StatusChip status={v.status} />
                <span className="muted small">
                  {v.created_by} · {formatDate(v.created_at)}
                </span>
              </li>
            ))}
          </ul>
        </section>
      </aside>
    </div>
  );
}

function ProposalCard({
  proposal: p,
  busy,
  onApprove,
  onReject,
}: {
  proposal: Proposal;
  busy: string | null;
  onApprove: () => void;
  onReject: () => void;
}) {
  return (
    <div className={`proposal proposal-${p.status}`}>
      <div className="proposal-head">
        <strong>Replace section “{p.section}”</strong>
        <StatusChip status={p.status} />
      </div>
      <div className="muted small">
        by {p.proposed_by} · on v{p.spec_version} · {formatDate(p.created_at)}
      </div>
      {p.reason && <p className="small">Reason: {p.reason}</p>}
      <div className="proposal-change">
        <Markdown text={p.change_md} />
      </div>
      {p.status === 'pending' ? (
        <div className="actions">
          <button className="button primary" disabled={busy !== null} onClick={onApprove}>
            {busy === `approve-${p.id}` ? 'Approving…' : 'Approve'}
          </button>
          <button className="button" disabled={busy !== null} onClick={onReject}>
            {busy === `reject-${p.id}` ? 'Rejecting…' : 'Reject'}
          </button>
        </div>
      ) : (
        <div className="muted small">
          {p.status} by {p.decided_by}
          {p.decided_at && ` · ${formatDate(p.decided_at)}`}
        </div>
      )}
    </div>
  );
}
