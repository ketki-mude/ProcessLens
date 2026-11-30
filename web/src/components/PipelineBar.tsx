import { useApp } from '../context';
import type { StageStatus } from '../api';

const STATUS_TEXT: Record<StageStatus, string> = {
  waiting: 'Waiting',
  running: 'Running',
  done: 'Done',
  failed: 'Failed',
};

/** The four pipeline stages with live status and key numbers. */
export function PipelineBar() {
  const { pipeline, logId, connected } = useApp();

  if (logId === null) {
    return (
      <section className="pipeline pipeline-empty" aria-label="Pipeline">
        No event log yet. Click <strong>Run demo</strong> to generate 3,000 invoices and watch the pipeline run.
      </section>
    );
  }

  return (
    <section className="pipeline" aria-label="Pipeline">
      <ol className="pipeline-stages">
        {(pipeline?.stages ?? placeholderStages).map((stage, i) => (
          <li key={stage.key} className={`stage stage-${stage.status}`}>
            <div className="stage-head">
              <span className="stage-number">{i + 1}</span>
              <span className="stage-label">{stage.label}</span>
              <span className={`stage-status status-${stage.status}`}>
                {stage.status === 'running' && <span className="pulse" aria-hidden="true" />}
                {STATUS_TEXT[stage.status]}
              </span>
            </div>
            <div className="stage-detail" title={stage.detail}>
              {stage.detail}
            </div>
          </li>
        ))}
      </ol>
      <div className={`live ${connected ? 'live-on' : ''}`}>{connected ? 'Live' : 'Connecting…'}</div>
    </section>
  );
}

const placeholderStages = [
  { key: 'ingest', label: 'Events ingested' },
  { key: 'discovery', label: 'Process discovered' },
  { key: 'spec', label: 'Spec written' },
  { key: 'agent', label: 'Agent ready' },
].map((s) => ({ ...s, status: 'waiting' as StageStatus, detail: '…' }));
