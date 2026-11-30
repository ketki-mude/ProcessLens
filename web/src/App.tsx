import { useApp } from './context';
import { useHashRoute } from './hooks';
import { PipelineBar } from './components/PipelineBar';
import { ErrorBox, Loading } from './components/States';
import { ProcessMap } from './pages/ProcessMap';
import { Findings } from './pages/Findings';
import { Spec } from './pages/Spec';
import { Ask } from './pages/Ask';

const TABS = [
  { id: 'map', label: 'Process map' },
  { id: 'findings', label: 'Findings' },
  { id: 'spec', label: 'Spec' },
  { id: 'ask', label: 'Ask' },
];

export function App() {
  const route = useHashRoute();
  const { logs, logsLoading, logsError, logId, selectLog, startDemo, demoBusy, demoError } = useApp();

  return (
    <div className="app">
      <header className="header">
        <div className="brand">
          <img src="/favicon.svg" alt="" width={28} height={28} />
          <div>
            <div className="brand-name">ProcessLens</div>
            <div className="brand-tagline">How your process actually runs, from its event log</div>
          </div>
        </div>
        <div className="header-actions">
          {logs.length > 0 && (
            <select
              className="select"
              aria-label="Event log"
              value={logId ?? ''}
              onChange={(e) => selectLog(Number(e.target.value))}
            >
              {logs.map((l) => (
                <option key={l.id} value={l.id}>
                  #{l.id} · {l.name}
                </option>
              ))}
            </select>
          )}
          <button className="button primary" onClick={() => void startDemo()} disabled={demoBusy}>
            {demoBusy ? 'Generating 3,000 invoices…' : 'Run demo'}
          </button>
        </div>
      </header>

      {demoError && <ErrorBox message={`Run demo failed: ${demoError}`} />}
      {logsError && <ErrorBox message={logsError} />}

      <PipelineBar />

      <nav className="tabs" aria-label="Pages">
        {TABS.map((t) => (
          <a key={t.id} href={`#/${t.id}`} className={`tab ${route.page === t.id ? 'tab-active' : ''}`}>
            {t.label}
          </a>
        ))}
      </nav>

      <main className="content">
        {logsLoading ? (
          <Loading label="Loading event logs…" />
        ) : route.page === 'findings' ? (
          <Findings />
        ) : route.page === 'spec' ? (
          <Spec />
        ) : route.page === 'ask' ? (
          <Ask
            initialQuestion={route.params.get('q') ?? ''}
            autoAsk={route.params.get('auto') === '1'}
            expand={route.params.get('expand') === '1'}
          />
        ) : (
          <ProcessMap key={logId ?? 0} initialStep={route.params.get('step')} />
        )}
      </main>

      <footer className="footer muted small">
        Go API · discovery engine · Gemini agent with audited tool calls · Python spec worker · PostgreSQL + pgvector · Redis
      </footer>
    </div>
  );
}
