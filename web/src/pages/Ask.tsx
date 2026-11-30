import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api, type Answer } from '../api';
import { useApp, useStage } from '../context';
import { Markdown } from '../markdown';
import { Empty, ErrorBox, Loading, StatusChip } from '../components/States';

const EXAMPLES = [
  "What's the standard invoice process?",
  'Where is the biggest delay?',
  'Any compliance issues?',
  'How long does the legal review step take?',
];

interface Exchange {
  question: string;
  answer?: Answer;
  error?: string;
}

export function Ask({ initialQuestion, autoAsk, expand }: { initialQuestion: string; autoAsk: boolean; expand: boolean }) {
  const { logId } = useApp();
  const agent = useStage('agent');
  const [question, setQuestion] = useState(initialQuestion);
  const [history, setHistory] = useState<Exchange[]>([]);
  const [asking, setAsking] = useState(false);
  const autoAsked = useRef(false);

  const ask = async (q: string) => {
    if (!q.trim() || logId === null || asking) return;
    setAsking(true);
    setQuestion(q);
    try {
      const answer = await api.ask(logId, q.trim());
      setHistory((h) => [{ question: q.trim(), answer }, ...h]);
      setQuestion('');
    } catch (e) {
      setHistory((h) => [{ question: q.trim(), error: e instanceof Error ? e.message : String(e) }, ...h]);
    } finally {
      setAsking(false);
    }
  };

  // #/ask?q=…&auto=1 asks right away (used for demos and screenshots).
  useEffect(() => {
    if (autoAsk && initialQuestion && agent?.status === 'done' && !autoAsked.current) {
      autoAsked.current = true;
      void ask(initialQuestion);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoAsk, initialQuestion, agent?.status]);

  if (logId === null) return <Empty title="No event log yet">Run the demo first.</Empty>;
  if (!agent) return <Loading label="Loading the pipeline…" />;
  if (agent.status === 'failed') return <ErrorBox message={`The agent is not available: ${agent.detail}`} />;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    void ask(question);
  };

  return (
    <div className="ask-layout">
      <form className="card ask-form" onSubmit={onSubmit}>
        <h2>Ask about this process</h2>
        <p className="muted small">
          The agent answers only from what its tools return from the database. Every tool call is listed below the answer
          and recorded in the audit log.
        </p>
        <textarea
          value={question}
          onChange={(e) => setQuestion(e.target.value)}
          placeholder="For example: How often are invoices sent back?"
          rows={3}
          maxLength={2000}
          disabled={asking}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) void ask(question);
          }}
        />
        <div className="ask-actions">
          <div className="chips">
            {EXAMPLES.map((q) => (
              <button key={q} type="button" className="chip-button" disabled={asking || agent.status !== 'done'} onClick={() => void ask(q)}>
                {q}
              </button>
            ))}
          </div>
          <button className="button primary" type="submit" disabled={asking || !question.trim() || agent.status !== 'done'}>
            {asking ? 'Asking…' : 'Ask'}
          </button>
        </div>
        {agent.status !== 'done' && <p className="note">The agent is ready once discovery finishes ({agent.detail}).</p>}
      </form>

      {asking && <Loading label="The agent is calling tools and reading the results…" />}
      {!asking && history.length === 0 && (
        <Empty title="No questions yet">Pick an example above or write your own question.</Empty>
      )}
      {history.map((x, i) => (
        <ExchangeCard key={history.length - i} exchange={x} expand={expand && i === 0} />
      ))}
    </div>
  );
}

function ExchangeCard({ exchange, expand }: { exchange: Exchange; expand: boolean }) {
  return (
    <article className="card exchange">
      <div className="question">{exchange.question}</div>
      {exchange.error && <ErrorBox message={exchange.error} />}
      {exchange.answer && (
        <>
          <Markdown text={exchange.answer.answer} />
          <details className="trail" open={expand}>
            <summary>
              How the agent got this answer · {exchange.answer.tool_calls.length} tool call
              {exchange.answer.tool_calls.length === 1 ? '' : 's'}
            </summary>
            <ol className="tool-calls">
              {exchange.answer.tool_calls.map((c, i) => (
                <li key={i} className="tool-call">
                  <div className="tool-call-head">
                    <code className="tool-name">{c.name}</code>
                    <StatusChip status={c.status} />
                  </div>
                  <div className="tool-row">
                    <span className="tool-label">Arguments</span>
                    <code className="json">{JSON.stringify(c.args)}</code>
                  </div>
                  <div className="tool-row">
                    <span className="tool-label">Result</span>
                    <span>{c.result_summary}</span>
                  </div>
                  <details className="raw">
                    <summary>Full result sent to the model</summary>
                    <pre>{JSON.stringify(c.result, null, 2)}</pre>
                  </details>
                </li>
              ))}
            </ol>
            {exchange.answer.sources.length > 0 && (
              <div className="muted small">
                Sources: {exchange.answer.sources.map((s) => `${s.kind.replaceAll('_', ' ')} ${s.id}`).join(', ')}
              </div>
            )}
          </details>
        </>
      )}
    </article>
  );
}
