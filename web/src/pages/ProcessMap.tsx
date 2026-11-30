import { useMemo, useState } from 'react';
import {
  Background,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  type BuiltInEdge,
  type Node,
  type NodeProps,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import { api, type Edge, type StepStat, type Variant } from '../api';
import { useApp, useStage } from '../context';
import { formatHours, formatNumber, formatPercent, hours, waitColor, WAIT_BANDS } from '../format';
import { useAsync } from '../hooks';
import { Empty, ErrorBox, Loading } from '../components/States';

type StepData = { label: string; occurrences: number; avgWait: number; selected: boolean };
type StepNode = Node<StepData, 'step'>;

const COLUMN_WIDTH = 250;
const ROW_HEIGHT = 140;
// Half a node's height plus a margin: a line closer than this to a node's
// center would run through the node.
const NODE_CLEARANCE = 45;

function StepNodeView({ data }: NodeProps<StepNode>) {
  const waitHours = hours(data.avgWait);
  return (
    <div
      className={`flow-node${data.selected ? ' flow-node-selected' : ''}`}
      style={{ borderLeftColor: data.avgWait > 0 ? waitColor(waitHours) : 'var(--muted)' }}
    >
      <Handle id="in" type="target" position={Position.Left} />
      <Handle id="top-in" type="target" position={Position.Top} />
      <Handle id="bottom-in" type="target" position={Position.Bottom} />
      <div className="flow-node-title">{data.label}</div>
      <div className="flow-node-meta">
        {formatNumber(data.occurrences)}× · {data.avgWait > 0 ? `avg wait ${formatHours(data.avgWait)}` : 'case start'}
      </div>
      <Handle id="out" type="source" position={Position.Right} />
      <Handle id="top-out" type="source" position={Position.Top} />
      <Handle id="bottom-out" type="source" position={Position.Bottom} />
    </div>
  );
}

const nodeTypes = { step: StepNodeView };

/**
 * Places each activity by its typical position in the variants (weighted by
 * cases). Activities whose typical positions are close share a column.
 */
interface Placement {
  x: number;
  y: number;
  column: number;
}

function layout(steps: StepStat[], variants: Variant[]): Map<string, Placement> {
  const sum = new Map<string, number>();
  const weight = new Map<string, number>();
  for (const v of variants) {
    v.activities.forEach((a, i) => {
      sum.set(a, (sum.get(a) ?? 0) + i * v.cases);
      weight.set(a, (weight.get(a) ?? 0) + v.cases);
    });
  }
  const mean = (a: string) => (sum.get(a) ?? 0) / (weight.get(a) || 1);
  const ordered = steps.map((s) => s.activity).sort((a, b) => mean(a) - mean(b));

  const columns: string[][] = [];
  let columnStart = -Infinity;
  for (const a of ordered) {
    if (mean(a) - columnStart >= 0.5) {
      columns.push([]);
      columnStart = mean(a);
    }
    columns[columns.length - 1].push(a);
  }

  const positions = new Map<string, Placement>();
  columns.forEach((column, c) =>
    column.forEach((a, r) =>
      positions.set(a, { x: c * COLUMN_WIDTH, y: (r - (column.length - 1) / 2) * ROW_HEIGHT, column: c }),
    ),
  );
  return positions;
}

/** Whether a straight line from a to b would run through a node in a column in between. */
function crossesNode(a: Placement, b: Placement, all: Placement[]): boolean {
  return all.some((n) => {
    if (n.column <= a.column || n.column >= b.column) return false;
    const yAtNode = a.y + ((b.y - a.y) * (n.column - a.column)) / (b.column - a.column);
    return Math.abs(yAtNode - n.y) < NODE_CLEARANCE;
  });
}

function buildGraph(steps: StepStat[], edges: Edge[], variants: Variant[], selected: string | null) {
  const positions = layout(steps, variants);
  const nodes: StepNode[] = steps.map((s) => ({
    id: s.activity,
    type: 'step',
    position: positions.get(s.activity) ?? { x: 0, y: 0 },
    data: { label: s.activity, occurrences: s.occurrences, avgWait: s.avg_wait_seconds, selected: s.activity === selected },
  }));

  const maxCount = Math.max(1, ...edges.map((e) => e.count));
  const placements = [...positions.values()];
  const flowEdges: BuiltInEdge[] = edges.map((e): BuiltInEdge => {
    const from = positions.get(e.from)!;
    const to = positions.get(e.to)!;
    const color = waitColor(hours(e.avg_seconds));
    const strokeWidth = 1.5 + 7 * Math.sqrt(e.count / maxCount);
    // SVG arrowheads scale with line width, so thick lines get smaller ones.
    const arrow = Math.max(2, 14 / strokeWidth);

    const common = {
      id: `${e.from}→${e.to}`,
      source: e.from,
      target: e.to,
      label: formatNumber(e.count),
      labelStyle: { fontSize: 11, fill: 'var(--text-2)' },
      labelBgStyle: { fill: 'var(--surface)' },
      labelBgPadding: [4, 2] as [number, number],
      style: { stroke: color, strokeWidth },
      markerEnd: { type: MarkerType.ArrowClosed, color, width: arrow, height: arrow },
    };

    // Loops back (re-reviews) are drawn above the graph; edges that would run
    // through a node in a column they skip are drawn underneath it; all
    // others go straight from the right side to the left side.
    if (to.column < from.column) {
      return { ...common, type: 'smoothstep', sourceHandle: 'top-out', targetHandle: 'top-in', pathOptions: { offset: 36, borderRadius: 12 } };
    }
    if (crossesNode(from, to, placements)) {
      return { ...common, type: 'smoothstep', sourceHandle: 'bottom-out', targetHandle: 'bottom-in', pathOptions: { offset: 120, borderRadius: 12 } };
    }
    return { ...common, type: 'default', sourceHandle: 'out', targetHandle: 'in' };
  });
  return { nodes, flowEdges };
}

export function ProcessMap({ initialStep }: { initialStep: string | null }) {
  const { pipeline } = useApp();
  const discovery = useStage('discovery');
  const runId = discovery?.status === 'done' ? pipeline?.run_id ?? null : null;
  const [selected, setSelected] = useState<string | null>(initialStep);

  const graph = useAsync(
    runId === null
      ? null
      : async () => {
          const [steps, edges, variants] = await Promise.all([api.steps(runId), api.edges(runId), api.variants(runId)]);
          return { steps: steps.steps, edges: edges.edges, variants: variants.variants, definitions: steps.definitions };
        },
    [runId],
  );

  const flow = useMemo(
    () => (graph.data ? buildGraph(graph.data.steps, graph.data.edges, graph.data.variants, selected) : null),
    [graph.data, selected],
  );

  if (!pipeline) return <Loading label="Loading the pipeline…" />;
  if (runId === null) {
    return discovery?.status === 'failed' ? (
      <ErrorBox message={`Discovery failed: ${discovery.detail}`} />
    ) : (
      <Empty title="No process map yet">The map appears as soon as discovery finishes.</Empty>
    );
  }
  if (graph.error) return <ErrorBox message={graph.error} onRetry={graph.reload} />;
  if (graph.loading || !graph.data || !flow) return <Loading label="Loading the process map…" />;

  const step = graph.data.steps.find((s) => s.activity === selected) ?? null;

  return (
    <div className="map-layout">
      <div className="card map-card">
        <div className="card-head">
          <h2>Process map</h2>
          <span className="muted">How {formatNumber(graph.data.variants.reduce((n, v) => n + v.cases, 0))} cases actually flowed</span>
        </div>
        <div className="map-canvas">
          <ReactFlow
            nodes={flow.nodes}
            edges={flow.flowEdges}
            nodeTypes={nodeTypes}
            onNodeClick={(_, node) => setSelected(node.id)}
            onPaneClick={() => setSelected(null)}
            nodesConnectable={false}
            fitView
            fitViewOptions={{ padding: 0.08 }}
            minZoom={0.3}
          >
            <Background gap={24} color="var(--grid)" />
            <Controls showInteractive={false} />
          </ReactFlow>
        </div>
        <Legend />
      </div>
      <StepPanel step={step} edges={graph.data.edges} definitions={graph.data.definitions} />
    </div>
  );
}

function Legend() {
  return (
    <div className="legend">
      <span className="legend-title">Average wait</span>
      {WAIT_BANDS.map((b) => (
        <span key={b.label} className="legend-item">
          <span className="legend-swatch" style={{ background: b.color }} />
          {b.label}
        </span>
      ))}
      <span className="legend-sep" />
      <span className="legend-title">Thickness</span>
      <span className="legend-item">
        <span className="legend-line thin" /> rare
      </span>
      <span className="legend-item">
        <span className="legend-line thick" /> common
      </span>
      <span className="legend-sep" />
      <span className="muted">Numbers on lines = cases taking that path. Click a step for details.</span>
    </div>
  );
}

const WEEKDAYS = ['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday'];

function StepPanel({ step, edges, definitions }: { step: StepStat | null; edges: Edge[]; definitions: Record<string, string> }) {
  if (!step) {
    return (
      <aside className="card step-panel">
        <Empty title="Select a step">Click any step on the map to see its wait times, rework rate and weekday pattern.</Empty>
      </aside>
    );
  }
  const days = WEEKDAYS.filter((d) => step.wait_by_weekday[d]);
  const maxWait = Math.max(1, ...days.map((d) => step.wait_by_weekday[d].avg_seconds));
  const incoming = edges.filter((e) => e.to === step.activity);

  return (
    <aside className="card step-panel">
      <h2>{step.activity}</h2>
      <dl className="stats">
        <div>
          <dt>Occurrences</dt>
          <dd>{formatNumber(step.occurrences)}</dd>
        </div>
        <div>
          <dt>Cases</dt>
          <dd>{formatNumber(step.cases)}</dd>
        </div>
        <div>
          <dt>Rework rate</dt>
          <dd>{formatPercent(step.rework_rate)}</dd>
        </div>
        <div>
          <dt>Repeats</dt>
          <dd>{formatNumber(step.repeat_occurrences)}</dd>
        </div>
        <div>
          <dt>Average wait</dt>
          <dd>{step.avg_wait_seconds > 0 ? formatHours(step.avg_wait_seconds) : '—'}</dd>
        </div>
        <div>
          <dt>p90 wait</dt>
          <dd>{step.p90_wait_seconds > 0 ? formatHours(step.p90_wait_seconds) : '—'}</dd>
        </div>
      </dl>

      {days.length > 0 && (
        <>
          <h3>Average wait by weekday the case arrived</h3>
          <div className="bars">
            {days.map((d) => {
              const w = step.wait_by_weekday[d];
              return (
                <div key={d} className="bar-row">
                  <span className="bar-label">{d.slice(0, 3)}</span>
                  <span className="bar-track">
                    <span
                      className="bar-fill"
                      style={{ width: `${(w.avg_seconds / maxWait) * 100}%`, background: waitColor(hours(w.avg_seconds)) }}
                    />
                  </span>
                  <span className="bar-value">{formatHours(w.avg_seconds)}</span>
                </div>
              );
            })}
          </div>
        </>
      )}

      {incoming.length > 0 && (
        <>
          <h3>Comes after</h3>
          <ul className="plain-list">
            {incoming.map((e) => (
              <li key={e.from}>
                <span>{e.from}</span>
                <span className="muted">
                  {formatNumber(e.count)} cases · avg {formatHours(e.avg_seconds)}
                </span>
              </li>
            ))}
          </ul>
        </>
      )}

      <p className="definition">{definitions.wait_before_step}</p>
    </aside>
  );
}
