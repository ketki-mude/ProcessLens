// Typed client for the ProcessLens API. The types mirror the Go JSON.

export type StageStatus = 'waiting' | 'running' | 'done' | 'failed';
export type StageKey = 'ingest' | 'discovery' | 'spec' | 'agent';

export interface PipelineStage {
  key: StageKey;
  label: string;
  status: StageStatus;
  detail: string;
}

export interface Pipeline {
  log_id: number;
  log_name: string;
  run_id: number | null;
  spec_id: number | null;
  stages: PipelineStage[];
}

export interface EventLog {
  id: number;
  name: string;
  created_at: string;
  event_count: number;
  case_count: number;
}

export interface Edge {
  from: string;
  to: string;
  count: number;
  avg_seconds: number;
  median_seconds: number;
}

export interface WeekdayWait {
  count: number;
  avg_seconds: number;
}

export interface StepStat {
  activity: string;
  occurrences: number;
  cases: number;
  repeat_occurrences: number;
  rework_rate: number;
  avg_wait_seconds: number;
  p90_wait_seconds: number;
  wait_by_weekday: Record<string, WeekdayWait>;
}

export interface Variant {
  hash: string;
  activities: string[];
  cases: number;
  share: number;
}

export interface Finding {
  kind: string;
  description: string;
  affected_cases: number;
  applicable_cases: number;
  share: number;
  sample_case_ids: string[];
}

export interface Bucket {
  label: string;
  cases: number;
  with_activity: number;
  share: number;
}

export interface PatternResult {
  attribute: string;
  activity: string;
  buckets: Bucket[];
}

export type Definitions = Record<string, string>;

export interface Spec {
  id: number;
  run_id: number;
  version: number;
  content_md: string;
  status: 'draft' | 'approved';
  created_by: string;
  created_at: string;
}

export interface Proposal {
  id: number;
  spec_id: number;
  spec_version: number;
  section: string;
  change_md: string;
  reason: string;
  proposed_by: string;
  status: 'pending' | 'approved' | 'rejected';
  decided_by: string | null;
  decided_at: string | null;
  created_at: string;
}

export interface SpecJob {
  run_id: number;
  status: 'queued' | 'running' | 'succeeded' | 'failed';
  error?: string;
  spec_id: number | null;
  attempts: number;
  updated_at: string;
}

export interface SpecView {
  run_id: number | null;
  spec: Spec | null;
  versions: Spec[];
  proposals: Proposal[];
  job: SpecJob | null;
}

export interface ToolCall {
  name: string;
  args: unknown;
  status: 'ok' | 'invalid_arguments' | 'unknown_tool' | 'limit_reached';
  result_summary: string;
  result: unknown;
}

export interface Answer {
  answer: string;
  tool_calls: ToolCall[];
  sources: { kind: string; id: string }[];
}

/** An error reply from the API, with its message and HTTP status. */
export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

// The API has no login; this header only labels audit log entries.
const ACTOR = 'web reviewer';

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = { 'X-Actor': ACTOR };
  if (init.body) headers['Content-Type'] = 'application/json';

  let res: Response;
  try {
    res = await fetch(path, { ...init, headers });
  } catch {
    throw new ApiError('Cannot reach the API. Is the server running?', 0);
  }

  const text = await res.text();
  let body: unknown = null;
  if (text) {
    try {
      body = JSON.parse(text);
    } catch {
      // Not JSON (for example a proxy error page); handled below.
    }
  }
  if (!res.ok) {
    const message =
      body && typeof body === 'object' && 'error' in body && typeof body.error === 'string'
        ? body.error
        : `Request failed with status ${res.status}`;
    throw new ApiError(message, res.status);
  }
  return body as T;
}

type Results<K extends string, T> = { run_id: number; definitions: Definitions } & Record<K, T[]>;

export const api = {
  listLogs: () => request<{ logs: EventLog[] }>('/api/logs').then((r) => r.logs),
  runDemo: () =>
    request<{ log_id: number; run_id: number; cases: number; events: number }>('/api/demo', { method: 'POST' }),

  edges: (runId: number) => request<Results<'edges', Edge>>(`/api/runs/${runId}/edges`),
  steps: (runId: number) => request<Results<'steps', StepStat>>(`/api/runs/${runId}/steps`),
  variants: (runId: number) => request<Results<'variants', Variant>>(`/api/runs/${runId}/variants`),
  findings: (runId: number) => request<Results<'findings', Finding>>(`/api/runs/${runId}/findings`),
  patterns: (runId: number) => request<Results<'patterns', PatternResult>>(`/api/runs/${runId}/patterns`),

  specView: (logId: number) => request<SpecView>(`/api/logs/${logId}/spec`),
  requestSpec: (runId: number) => request<unknown>(`/api/runs/${runId}/spec`, { method: 'POST' }),
  approveSpec: (specId: number) => request<Spec>(`/api/specs/${specId}/approve`, { method: 'POST' }),
  approveProposal: (specId: number, proposalId: number) =>
    request<{ spec: Spec }>(`/api/specs/${specId}/proposals/${proposalId}/approve`, { method: 'POST' }),
  rejectProposal: (specId: number, proposalId: number) =>
    request<{ proposal: Proposal }>(`/api/specs/${specId}/proposals/${proposalId}/reject`, { method: 'POST' }),

  ask: (logId: number, question: string) =>
    request<Answer>('/api/ask', { method: 'POST', body: JSON.stringify({ log_id: logId, question }) }),
};

/**
 * Follows a log's pipeline over Server-Sent Events. The browser reconnects
 * by itself after a dropped connection. Returns a function that closes it.
 */
export function subscribePipeline(
  logId: number,
  onUpdate: (p: Pipeline) => void,
  onConnection: (connected: boolean) => void,
): () => void {
  const source = new EventSource(`/api/logs/${logId}/pipeline/stream`);
  source.addEventListener('pipeline', (e) => onUpdate(JSON.parse((e as MessageEvent<string>).data) as Pipeline));
  source.onopen = () => onConnection(true);
  source.onerror = () => onConnection(false);
  return () => source.close();
}
