import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from 'react';
import { api, subscribePipeline, type EventLog, type Pipeline, type PipelineStage, type StageKey } from './api';

interface AppState {
  logs: EventLog[];
  logsLoading: boolean;
  logsError: string | null;
  logId: number | null;
  selectLog: (id: number) => void;
  pipeline: Pipeline | null;
  connected: boolean;
  startDemo: () => Promise<void>;
  demoBusy: boolean;
  demoError: string | null;
}

const AppContext = createContext<AppState | null>(null);

/** Holds the selected event log and its live pipeline for every page. */
export function AppProvider({ children }: { children: ReactNode }) {
  const [logs, setLogs] = useState<EventLog[]>([]);
  const [logsLoading, setLogsLoading] = useState(true);
  const [logsError, setLogsError] = useState<string | null>(null);
  const [logId, setLogId] = useState<number | null>(null);
  const [pipeline, setPipeline] = useState<Pipeline | null>(null);
  const [connected, setConnected] = useState(false);
  const [demoBusy, setDemoBusy] = useState(false);
  const [demoError, setDemoError] = useState<string | null>(null);

  const refreshLogs = useCallback(async () => {
    const list = await api.listLogs();
    setLogs(list);
    return list;
  }, []);

  // On load, open the newest log that has events.
  useEffect(() => {
    refreshLogs()
      .then((list) => {
        const first = list.find((l) => l.event_count > 0);
        if (first) setLogId(first.id);
      })
      .catch((e: unknown) => setLogsError(e instanceof Error ? e.message : String(e)))
      .finally(() => setLogsLoading(false));
  }, [refreshLogs]);

  // Follow the selected log's pipeline live.
  useEffect(() => {
    setPipeline(null);
    setConnected(false);
    if (logId === null) return;
    return subscribePipeline(logId, setPipeline, setConnected);
  }, [logId]);

  const startDemo = useCallback(async () => {
    setDemoBusy(true);
    setDemoError(null);
    try {
      const demo = await api.runDemo();
      await refreshLogs();
      setLogId(demo.log_id);
      setLogsError(null);
    } catch (e) {
      setDemoError(e instanceof Error ? e.message : String(e));
    } finally {
      setDemoBusy(false);
    }
  }, [refreshLogs]);

  return (
    <AppContext.Provider
      value={{ logs, logsLoading, logsError, logId, selectLog: setLogId, pipeline, connected, startDemo, demoBusy, demoError }}
    >
      {children}
    </AppContext.Provider>
  );
}

export function useApp(): AppState {
  const ctx = useContext(AppContext);
  if (!ctx) throw new Error('useApp must be used inside AppProvider');
  return ctx;
}

/** A pipeline stage by key, or undefined before the pipeline has loaded. */
export function useStage(key: StageKey): PipelineStage | undefined {
  return useApp().pipeline?.stages.find((s) => s.key === key);
}
