import { api } from '../api';
import { useApp, useStage } from '../context';
import { formatNumber, formatPercent } from '../format';
import { useAsync } from '../hooks';
import { Empty, ErrorBox, Loading } from '../components/States';

export function Findings() {
  const { pipeline } = useApp();
  const discovery = useStage('discovery');
  const runId = discovery?.status === 'done' ? pipeline?.run_id ?? null : null;

  const data = useAsync(
    runId === null
      ? null
      : async () => {
          const [findings, variants, patterns] = await Promise.all([api.findings(runId), api.variants(runId), api.patterns(runId)]);
          return { findings: findings.findings, variants: variants.variants, patterns: patterns.patterns, definitions: findings.definitions };
        },
    [runId],
  );

  if (!pipeline) return <Loading label="Loading the pipeline…" />;
  if (runId === null) return <Empty title="No findings yet">Findings appear as soon as discovery finishes.</Empty>;
  if (data.error) return <ErrorBox message={data.error} onRetry={data.reload} />;
  if (data.loading || !data.data) return <Loading label="Loading findings…" />;

  const { findings, variants, patterns } = data.data;
  const totalCases = variants.reduce((n, v) => n + v.cases, 0);

  return (
    <div className="stack">
      <section>
        <h2 className="section-title">Compliance findings</h2>
        <div className="finding-grid">
          {findings.map((f) => (
            <article key={f.kind} className={`card finding ${f.affected_cases > 0 ? 'finding-issue' : 'finding-ok'}`}>
              <h3>{f.description}</h3>
              <div className="finding-number">
                {formatNumber(f.affected_cases)}
                <span className="muted"> of {formatNumber(f.applicable_cases)} cases</span>
              </div>
              <div className="finding-share">{formatPercent(f.share)} of the cases this rule applies to</div>
              {f.sample_case_ids.length > 0 && (
                <div className="samples">
                  <span className="muted">Sample cases</span>
                  {f.sample_case_ids.map((id) => (
                    <code key={id} className="case-id">
                      {id}
                    </code>
                  ))}
                </div>
              )}
            </article>
          ))}
        </div>
      </section>

      {patterns.map((p) => (
        <section key={`${p.attribute}-${p.activity}`} className="card">
          <div className="card-head">
            <h2>
              {p.activity} by {p.attribute}
            </h2>
            <span className="muted">Share of cases in each range that include {p.activity}</span>
          </div>
          <table className="table">
            <thead>
              <tr>
                <th>{p.attribute}</th>
                <th className="num">Cases</th>
                <th className="num">With {p.activity}</th>
                <th>Share</th>
              </tr>
            </thead>
            <tbody>
              {p.buckets.map((b) => (
                <tr key={b.label}>
                  <td>{b.label}</td>
                  <td className="num">{formatNumber(b.cases)}</td>
                  <td className="num">{formatNumber(b.with_activity)}</td>
                  <td>
                    <ShareBar share={b.share} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      ))}

      <section className="card">
        <div className="card-head">
          <h2>Variants</h2>
          <span className="muted">
            {variants.length} distinct paths through {formatNumber(totalCases)} cases
          </span>
        </div>
        <table className="table">
          <thead>
            <tr>
              <th>#</th>
              <th>Path</th>
              <th className="num">Cases</th>
              <th>Share</th>
            </tr>
          </thead>
          <tbody>
            {variants.map((v, i) => (
              <tr key={v.hash}>
                <td className="muted">{i + 1}</td>
                <td>
                  <div className="path">
                    {v.activities.map((a, j) => (
                      <span key={j} className="path-step">
                        {a}
                      </span>
                    ))}
                  </div>
                </td>
                <td className="num">{formatNumber(v.cases)}</td>
                <td>
                  <ShareBar share={v.share} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </div>
  );
}

function ShareBar({ share }: { share: number }) {
  return (
    <span className="share">
      <span className="share-track">
        <span className="share-fill" style={{ width: `${share * 100}%` }} />
      </span>
      <span className="share-value">{formatPercent(share)}</span>
    </span>
  );
}
