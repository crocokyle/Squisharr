import { ReactNode, useEffect, useState } from 'react';
import {
  ResponsiveContainer,
  LineChart,
  Line,
  XAxis,
  YAxis,
  Tooltip,
  CartesianGrid,
} from 'recharts';
import { ChevronDown, ChevronRight, Cpu, HardDrive, Zap, Minus, Plus, Clock, Database, CheckCircle2, Server, Settings, AlertTriangle } from 'lucide-react';
import { api, DashboardStats, formatBytes, formatDurationSec, NodeUtilizationResponse, RemoteNode, WorkerCounts } from '../api';
import { RunPauseControl } from './RunPauseControl';
import { NodeSettingsModal } from './NodeSettingsModal';
import { DashboardGrid, DashboardWidgetDef } from './DashboardGrid';

const DEFAULT_HIDDEN_NODE_SERIES = new Set(['gpu', 'dec', 'iowait']);

const UTIL_METRICS = [
  { suffix: 'cpu', label: 'CPU', color: '#f59e0b' },
  { suffix: 'enc', label: 'ENCODER', color: '#10b981' },
  { suffix: 'gpu', label: 'GPU', color: '#f97316' },
  { suffix: 'dec', label: 'DECODER', color: '#06b6d4' },
  { suffix: 'iowait', label: 'I/O', color: '#38bdf8' },
  { suffix: 'work_units', label: 'Work/s', color: '#a855f7' },
] as const;

interface DashboardProps {
  mode?: 'live' | 'test';
  refreshKey?: number;
  editLayout?: boolean;
  onDoneEditLayout?: () => void;
  onStats?: (stats: DashboardStats) => void;
  onNodesChange?: (nodes: RemoteNode[]) => void;
  activeJobsNode?: ReactNode;
  jobTabsNode?: ReactNode;
}

export function Dashboard({
  mode = 'live',
  refreshKey = 0,
  editLayout = false,
  onDoneEditLayout,
  onStats,
  onNodesChange,
  activeJobsNode,
  jobTabsNode,
}: DashboardProps) {
  const [granularity, setGranularity] = useState<'hourly' | 'daily' | 'weekly'>('hourly');
  const [utilWindow, setUtilWindow] = useState<'5m' | '15m' | '1h' | '3h' | '1d'>(() => {
    try {
      const saved = localStorage.getItem('squisharr_node_util_window');
      if (saved === '5m' || saved === '15m' || saved === '1h' || saved === '3h' || saved === '1d') return saved;
    } catch {
      // ignore
    }
    return '5m';
  });
  const [hiddenHistorySeries, setHiddenHistorySeries] = useState<Record<string, boolean>>({ saved_gb: true });
  const [hiddenNodeSeries, setHiddenNodeSeries] = useState<Record<string, boolean>>({});
  const [stats, setStats] = useState<DashboardStats | null>(null);
  const [nodes, setNodes] = useState<RemoteNode[]>([]);
  const [intelligentQueuing, setIntelligentQueuing] = useState<boolean>(true);
  const [editingNode, setEditingNode] = useState<RemoteNode | null>(null);
  const [nodesCollapsed, setNodesCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem('squisharr_nodes_collapsed') === '1';
    } catch {
      return false;
    }
  });
  const [util, setUtil] = useState<NodeUtilizationResponse>({ nodes: [], series: [] });

  const toggleNodesCollapsed = () => {
    setNodesCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem('squisharr_nodes_collapsed', next ? '1' : '0');
      } catch {
        // ignore storage errors
      }
      return next;
    });
  };

  const load = () => {
    api.dashboardStats(granularity, mode)
      .then((s) => {
        setStats(s);
        onStats?.(s);
      })
      .catch(() => {});
    if (mode === 'live') {
      api.listNodes().then((list) => {
        setNodes(list);
        onNodesChange?.(list);
      }).catch(() => {});
      api.getWorkers().then((w) => {
        setIntelligentQueuing(w.intelligent_queuing !== false);
      }).catch(() => {});
      api.nodesUtilization(utilWindow).then(setUtil).catch(() => {});
    }
  };

  useEffect(() => {
    api.getSettings()
      .then((s) => {
        const g = s?.job_history_granularity;
        if (g === 'hourly' || g === 'daily' || g === 'weekly') {
          setGranularity(g);
        }
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    load();
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, [granularity, utilWindow, mode, refreshKey]);

  const adjustNodeWorker = async (node: RemoteNode, key: 'gpu' | 'cpu' | 'io', delta: number) => {
    const base = intelligentQueuing ? (node.max_workers ?? node.workers) : node.workers;
    const next: WorkerCounts = {
      ...base,
      [key]: Math.max(0, (base?.[key] ?? 0) + delta),
    };
    if (intelligentQueuing) {
      await api.setNodeMaxWorkers(node.node_id, next);
      setNodes((prev) => prev.map((n) => (n.node_id === node.node_id ? { ...n, max_workers: next } : n)));
    } else {
      await api.setNodeWorkers(node.node_id, next);
      setNodes((prev) => prev.map((n) => (n.node_id === node.node_id ? { ...n, workers: next } : n)));
    }
  };

  const setNodePaused = async (node: RemoteNode, nextPaused: boolean) => {
    await api.setNodePaused(node.node_id, nextPaused);
    setNodes((prev) => {
      const updated = prev.map((n) => (n.node_id === node.node_id ? { ...n, paused: nextPaused } : n));
      onNodesChange?.(updated);
      return updated;
    });
  };

  const totalQueued = stats?.queue_buckets.reduce((acc, b) => acc + b.queued_count, 0) ?? 0;

  const formatSignedBytes = (bytes: number) => {
    if (bytes < 0) return `-${formatBytes(Math.abs(bytes))}`;
    return formatBytes(bytes);
  };

  const kpiEtaCard = (
    <div className="h-full rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
      <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
        <Clock className="sq-kpi-icon h-4 w-4 text-sky-400" /> Global Queue ETA
      </div>
      <div className="mt-2 text-2xl font-bold text-white">
        {stats ? formatDurationSec(stats.estimated_eta_sec) : '—'}
      </div>
      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-neutral-500">
        <span>{totalQueued} queued files</span>
        {stats?.queue_buckets.map((b) => (
          <span key={b.worker_type} className="uppercase">
            {b.worker_type}: {b.queued_count} ({formatBytes(b.queued_bytes)})
          </span>
        ))}
      </div>
    </div>
  );

  const kpiSavedCard = (
    <div className="h-full rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
      <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
        <Database className="sq-kpi-icon h-4 w-4 text-emerald-400" /> Total Space Saved
      </div>
      <div className={`mt-2 text-2xl font-bold ${
        stats && stats.total_saved_bytes < 0 ? 'text-amber-400' : 'text-emerald-400'
      }`}>
        {stats ? formatSignedBytes(stats.total_saved_bytes) : '—'}
      </div>
      <div className="mt-1 text-xs text-neutral-500">
        {stats?.total_completed_count ?? 0} completed transcodes
      </div>
    </div>
  );

  const kpiProgressCard = (() => {
    const libDone = stats?.library_completed_count ?? 0;
    const libTotal = stats?.library_total_count ?? 0;
    const libPct = libTotal > 0 ? Math.min(100, (libDone / libTotal) * 100) : 0;
    return (
      <div className="h-full rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
        <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
          <CheckCircle2 className="sq-kpi-icon h-4 w-4 text-sky-400" /> Media Conversion Progress
        </div>
        <div className="mt-2 flex items-baseline justify-between gap-2">
          <span className="text-2xl font-bold text-white">
            {stats ? `${libPct.toFixed(1)}%` : '—'}
          </span>
          <span className="font-mono text-xs text-neutral-400">
            {libDone}/{libTotal} files
          </span>
        </div>
        <div className="mt-2 h-2 w-full overflow-hidden rounded-full bg-neutral-800">
          <div
            className="h-full rounded-full bg-sky-500 transition-all duration-300"
            style={{ width: `${libPct}%` }}
          />
        </div>
      </div>
    );
  })();

  const kpiDiskCard = (() => {
    const drives = stats?.library_disk_space ?? [];
    return (
      <div className="h-full rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
        <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
          <HardDrive className="sq-kpi-icon h-4 w-4 text-sky-400" /> Library Drive Space
        </div>
        {!stats ? (
          <div className="mt-2 text-2xl font-bold text-white">—</div>
        ) : drives.length === 0 ? (
          <>
            <div className="mt-2 text-2xl font-bold text-white">—</div>
            <div className="mt-1 text-xs text-neutral-500">
              {mode === 'test' ? 'Unavailable in test mode' : 'No libraries configured'}
            </div>
          </>
        ) : (
          <div className="mt-2.5 max-h-24 space-y-2 overflow-y-auto pr-1">
            {drives.map((d) => {
              if (d.error || !d.total_bytes) {
                return (
                  <div key={d.library_id} title={d.error || d.path} className="space-y-1">
                    <div className="flex items-center justify-between gap-2 text-xs">
                      <span className="truncate font-medium text-neutral-200">{d.name}</span>
                      <span className="shrink-0 font-mono text-[11px] text-rose-400">Unavailable</span>
                    </div>
                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-800" />
                  </div>
                );
              }
              const freePct = Math.max(0, Math.min(100, (d.free_bytes / d.total_bytes) * 100));
              const barColor =
                freePct < 10 ? 'bg-rose-500' : freePct < 20 ? 'bg-amber-500' : 'bg-emerald-500';
              const textColor =
                freePct < 10 ? 'text-rose-400' : freePct < 20 ? 'text-amber-400' : 'text-emerald-400';
              return (
                <div
                  key={d.library_id}
                  title={`${d.name} (${d.path}): ${formatBytes(d.free_bytes)} free of ${formatBytes(d.total_bytes)} (${freePct.toFixed(1)}% free)`}
                  className="space-y-1"
                >
                  <div className="flex items-baseline justify-between gap-2 text-xs">
                    <span className="truncate font-medium text-neutral-200">{d.name}</span>
                    <span className="shrink-0 font-mono text-[11px]">
                      <span className={textColor}>{formatBytes(d.free_bytes)} free</span>
                      <span className="text-neutral-500"> / {formatBytes(d.total_bytes)}</span>
                    </span>
                  </div>
                  <div
                    className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-800"
                    role="progressbar"
                    aria-label={`${d.name} free drive space`}
                    aria-valuenow={Math.round(freePct)}
                    aria-valuemin={0}
                    aria-valuemax={100}
                  >
                    <div
                      className={`h-full rounded-full transition-all duration-300 ${barColor}`}
                      style={{ width: `${freePct}%` }}
                    />
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>
    );
  })();

  const nodesWorkersCard = mode === 'live' && (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
          <button
            type="button"
            onClick={toggleNodesCollapsed}
            aria-expanded={!nodesCollapsed}
            className={`flex w-full items-center justify-between px-5 py-3 text-left transition-colors hover:bg-neutral-900/40 ${
              nodesCollapsed ? '' : 'border-b border-neutral-800/80'
            }`}
          >
            <div className="flex items-center gap-2">
              {nodesCollapsed ? (
                <ChevronRight className="h-4 w-4 text-neutral-400" />
              ) : (
                <ChevronDown className="h-4 w-4 text-neutral-400" />
              )}
              <Server className="h-4 w-4 text-sky-400" />
              <h2 className="text-sm font-semibold text-white">Nodes & Workers</h2>
            </div>
            <span className="text-xs text-neutral-500">
              {nodes.filter((n) => n.online).length}/{nodes.length} online
            </span>
          </button>
          {!nodesCollapsed && (
          <div className="divide-y divide-neutral-800/60">
            {nodes.map((node) => (
              <div key={node.node_id} className="flex flex-wrap items-center justify-between gap-4 px-5 py-3.5">
                <div className="flex items-center gap-3 min-w-[220px]">
                  <span className={`sq-node-status-dot h-2 w-2 rounded-full ${node.online ? 'sq-node-online bg-emerald-400' : 'bg-rose-400'}`} />
                  <div>
                    <div className="flex items-center gap-2">
                      <span className="text-sm font-semibold text-white">{node.hostname || node.node_id}</span>
                      {node.version && (
                        <span className="rounded bg-neutral-900 px-1.5 py-0.5 font-mono text-[10px] text-neutral-400">
                          v{node.version}
                        </span>
                      )}
                      {node.incompatible && (
                        <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-300">
                          <AlertTriangle className="h-3 w-3" /> Incompatible
                        </span>
                      )}
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-2 text-[11px] text-neutral-400">
                      <span>{node.cpu_cores} CPU cores</span>
                      <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-300">
                        <Cpu className="h-2.5 w-2.5" /> CPU
                      </span>
                      {(node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc) && (
                        <span className="inline-flex items-center gap-1 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-300">
                          <Zap className="h-2.5 w-2.5" /> GPU
                        </span>
                      )}
                      {intelligentQueuing && (
                        <span
                          title="Intelligent hardware queuing enabled (configured counts act as maximum caps)"
                          className="inline-flex items-center rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-medium text-sky-300"
                        >
                          Auto Scaling
                        </span>
                      )}
                      {node.schedule_state === 'scheduled_off' && (
                        <span
                          title="Node is currently in a scheduled off/drain window and will not claim new jobs"
                          className="inline-flex items-center rounded bg-neutral-800 px-1.5 py-0.5 text-[10px] font-medium text-neutral-300"
                        >
                          Scheduled Off
                        </span>
                      )}
                      {node.schedule_state === 'throttled' && (
                        <span
                          title="Node worker limits are currently throttled by its active schedule"
                          className="inline-flex items-center rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-300"
                        >
                          Scheduled Limit
                        </span>
                      )}
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-end gap-3">
                  <div className="flex flex-col gap-1">
                    <span className="text-[10px] font-medium uppercase tracking-wider text-neutral-500">
                      {intelligentQueuing ? 'Max Workers' : 'Workers'}
                    </span>
                    <div className="flex flex-wrap items-center gap-3">
                      {([
                        { key: 'gpu', label: 'GPU', icon: Zap, color: 'text-emerald-400' },
                        { key: 'cpu', label: 'CPU', icon: Cpu, color: 'text-amber-400' },
                        { key: 'io', label: 'I/O', icon: HardDrive, color: 'text-sky-400' },
                      ] as const).map(({ key, label, icon: Icon, color }) => {
                        const hasGPU = node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc;
                        const disabled = key === 'gpu' && !hasGPU;
                        const isAuto = intelligentQueuing;
                        const displayedWorkers = isAuto ? (node.max_workers ?? node.workers) : node.workers;
                        const effVal = node.effective_workers?.[key];
                        const maxVal = disabled ? 0 : (displayedWorkers?.[key] ?? 0);
                        const stepperTitle = disabled
                          ? 'No compatible GPU detected on this node'
                          : isAuto
                            ? `Max ${label} workers (Auto scaling${effVal !== undefined ? `: target ${effVal}/${maxVal}` : ''})`
                            : `Static ${label} workers`;
                        return (
                          <div
                            key={key}
                            title={stepperTitle}
                            className={`flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-2.5 py-1 ${
                              disabled ? 'opacity-40 cursor-not-allowed' : ''
                            }`}
                          >
                            <Icon className={`h-3.5 w-3.5 ${color}`} />
                            <span className="text-[11px] font-medium text-neutral-400 mr-1">{label}</span>
                            <button
                              type="button"
                              disabled={disabled}
                              onClick={() => adjustNodeWorker(node, key, -1)}
                              aria-label={`Decrease ${node.node_id} ${label}`}
                              className="rounded p-0.5 text-neutral-400 hover:bg-neutral-900 hover:text-white disabled:pointer-events-none"
                            >
                              <Minus className="h-3 w-3" />
                            </button>
                            <span className="w-5 text-center font-mono text-xs font-semibold text-white">
                              {disabled ? 0 : (displayedWorkers?.[key] ?? 0)}
                            </span>
                            <button
                              type="button"
                              disabled={disabled}
                              onClick={() => adjustNodeWorker(node, key, 1)}
                              aria-label={`Increase ${node.node_id} ${label}`}
                              className="rounded p-0.5 text-neutral-400 hover:bg-neutral-900 hover:text-white disabled:pointer-events-none"
                            >
                              <Plus className="h-3 w-3" />
                            </button>
                          </div>
                        );
                      })}
                    </div>
                  </div>

                  <RunPauseControl compact paused={node.paused} onSetPaused={(p) => setNodePaused(node, p)} />
                  <button
                    type="button"
                    onClick={() => setEditingNode(node)}
                    title={`Settings for ${node.hostname || node.node_id}`}
                    aria-label={`Settings for ${node.hostname || node.node_id}`}
                    className="rounded-lg border border-neutral-800 bg-black p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
                  >
                    <Settings className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            ))}
          </div>
          )}
        </div>
  );

  const libraryProgressCard = mode === 'live' && (stats?.library_progress?.length ?? 0) > 0 && (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
      <div className="mb-3 text-xs font-semibold uppercase tracking-wider text-neutral-400">
        Library Progress
      </div>
      <div className="space-y-2.5">
        {stats?.library_progress?.map((lib) => {
          const pct = lib.total > 0 ? Math.min(100, (lib.completed / lib.total) * 100) : 0;
          return (
            <div key={lib.library_id} className="flex items-center gap-3">
              <span className="w-36 shrink-0 truncate text-xs font-medium text-neutral-200" title={lib.name}>
                {lib.name}
              </span>
              <div className="h-2 flex-1 overflow-hidden rounded-full bg-neutral-800">
                <div
                  className="h-full rounded-full bg-sky-500 transition-all duration-300"
                  style={{ width: `${pct}%` }}
                />
              </div>
              <span className="w-12 shrink-0 text-right font-mono text-xs font-semibold text-white">
                {pct.toFixed(1)}%
              </span>
              <span className="w-28 shrink-0 text-right font-mono text-xs text-neutral-400">
                {lib.completed}/{lib.total} files
              </span>
            </div>
          );
        })}
      </div>
    </div>
  );

  const historyData = (() => {
    const pts = stats?.throughput ?? [];
    if (pts.length <= 1) return pts;
    const lastIdx = pts.length - 1;
    return pts.map((p, idx) => {
      const failed = p.failed_count ?? 0;
      const wu = p.work_units ?? 0;
      const isLast = idx === lastIdx;
      const isBridge = idx === lastIdx - 1;
      return {
        bucket: p.bucket,
        count: isLast ? null : p.count,
        failed_count: isLast ? null : failed,
        work_units: isLast ? null : wu,
        saved_gb: isLast ? null : p.saved_gb,
        count_proj: isLast || isBridge ? p.count : null,
        failed_count_proj: isLast || isBridge ? failed : null,
        work_units_proj: isLast || isBridge ? wu : null,
        saved_gb_proj: isLast || isBridge ? p.saved_gb : null,
      };
    });
  })();

  const jobHistoryCard = (
    <div className="flex h-full flex-col rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
            <div>
              <h2 className="text-base font-semibold text-white">Job History</h2>
              <p className="text-xs text-neutral-400">Completed files, failures, and storage space saved over time</p>
            </div>
            <div className="flex flex-wrap items-center gap-2.5 text-[11px]" aria-label="Job history legend">
              {([
                { key: 'transcodes', label: 'Jobs', dotClass: 'bg-sky-400' },
                { key: 'failures', label: 'Failures', dotClass: 'bg-rose-500' },
                { key: 'work_units', label: 'Work Units', dotClass: 'bg-purple-400' },
                { key: 'saved_gb', label: 'Saved (GB)', dotClass: 'bg-emerald-400' },
              ] as const).map((s) => {
                const active = !hiddenHistorySeries[s.key];
                return (
                  <button
                    key={s.key}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setHiddenHistorySeries((prev) => ({ ...prev, [s.key]: !prev[s.key] }))}
                    className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 transition-opacity hover:bg-neutral-900 ${
                      active ? 'text-neutral-300' : 'text-neutral-600 line-through opacity-50'
                    }`}
                  >
                    <span className={`h-2 w-2 rounded-full ${s.dotClass}`} />
                    {s.label}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="relative h-64 min-h-[12rem] w-full flex-1 overflow-hidden">
            {stats === null ? (
              <div className="flex h-full min-h-[12rem] w-full items-center justify-center rounded-lg border border-dashed border-neutral-800/80 text-xs text-neutral-500">
                Loading job history...
              </div>
            ) : (stats.throughput?.length ?? 0) === 0 ? (
              <div className="flex h-full min-h-[12rem] w-full items-center justify-center rounded-lg border border-dashed border-neutral-800/80 text-xs text-neutral-500">
                No completed transcodes yet
              </div>
            ) : (
              <div className="absolute inset-0">
                <ResponsiveContainer width="100%" height="100%" minWidth={0} minHeight={192}>
                <LineChart data={historyData} margin={{ top: 8, right: 8, bottom: 4, left: 0 }}>
                  <CartesianGrid strokeDasharray="3 3" stroke="#171717" />
                  <XAxis dataKey="bucket" stroke="#737373" fontSize={12} />
                  <YAxis yAxisId="left" stroke="#38bdf8" fontSize={12} allowDecimals={false} width={36} />
                  <YAxis yAxisId="work" hide />
                  {!hiddenHistorySeries.saved_gb && <YAxis yAxisId="right" orientation="right" stroke="#34d399" fontSize={12} width={44} />}
                  <Tooltip
                    content={({ active, payload, label }) => {
                      if (!active || !payload || payload.length === 0) return null;
                      const seen = new Set<string>();
                      const rows: Array<{ key: string; name: string; color: string; formatted: string }> = [];
                      for (const item of payload) {
                        if (item.value === null || item.value === undefined) continue;
                        const rawName = String(item.name ?? '');
                        const baseName = rawName.replace(' (in progress)', '');
                        if (seen.has(baseName)) continue;
                        seen.add(baseName);
                        const num = typeof item.value === 'number' ? item.value : Number(item.value);
                        let formatted = String(item.value);
                        if (Number.isFinite(num)) {
                          if (baseName === 'Saved (GB)') formatted = num.toFixed(2);
                          else if (baseName === 'Work Units') formatted = num.toLocaleString(undefined, { maximumFractionDigits: 1 });
                          else formatted = num.toLocaleString();
                        }
                        rows.push({
                          key: String(item.dataKey ?? baseName),
                          name: rawName,
                          color: item.color || '#e5e5e5',
                          formatted,
                        });
                      }
                      if (rows.length === 0) return null;
                      return (
                        <div className="rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs shadow-xl">
                          <div className="mb-1 font-medium text-neutral-200">{label}</div>
                          {rows.map((r) => (
                            <div key={r.key} className="flex items-center justify-between gap-4 py-0.5" style={{ color: r.color }}>
                              <span>{r.name}</span>
                              <span className="font-mono">{r.formatted}</span>
                            </div>
                          ))}
                        </div>
                      );
                    }}
                  />
                  {!hiddenHistorySeries.transcodes && (
                    <Line
                      yAxisId="left"
                      type="monotone"
                      dataKey="count"
                      name="Jobs"
                      stroke="#38bdf8"
                      strokeWidth={2}
                      dot={historyData.length <= 1 ? { r: 3 } : false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.transcodes && (
                    <Line
                      yAxisId="left"
                      type="linear"
                      dataKey="count_proj"
                      name="Jobs (in progress)"
                      stroke="#38bdf8"
                      strokeWidth={2}
                      strokeDasharray="4 4"
                      strokeOpacity={0.8}
                      dot={false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.failures && (
                    <Line
                      yAxisId="left"
                      type="monotone"
                      dataKey="failed_count"
                      name="Failures"
                      stroke="#f43f5e"
                      strokeWidth={2}
                      dot={historyData.length <= 1 ? { r: 3 } : false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.failures && (
                    <Line
                      yAxisId="left"
                      type="linear"
                      dataKey="failed_count_proj"
                      name="Failures (in progress)"
                      stroke="#f43f5e"
                      strokeWidth={2}
                      strokeDasharray="4 4"
                      strokeOpacity={0.8}
                      dot={false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.work_units && (
                    <Line
                      yAxisId="work"
                      type="monotone"
                      dataKey="work_units"
                      name="Work Units"
                      stroke="#a855f7"
                      strokeWidth={2}
                      dot={historyData.length <= 1 ? { r: 3 } : false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.work_units && (
                    <Line
                      yAxisId="work"
                      type="linear"
                      dataKey="work_units_proj"
                      name="Work Units (in progress)"
                      stroke="#a855f7"
                      strokeWidth={2}
                      strokeDasharray="4 4"
                      strokeOpacity={0.8}
                      dot={false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.saved_gb && (
                    <Line
                      yAxisId="right"
                      type="monotone"
                      dataKey="saved_gb"
                      name="Saved (GB)"
                      stroke="#34d399"
                      strokeWidth={2}
                      dot={historyData.length <= 1 ? { r: 3 } : false}
                      isAnimationActive={false}
                    />
                  )}
                  {!hiddenHistorySeries.saved_gb && (
                    <Line
                      yAxisId="right"
                      type="linear"
                      dataKey="saved_gb_proj"
                      name="Saved (GB) (in progress)"
                      stroke="#34d399"
                      strokeWidth={2}
                      strokeDasharray="4 4"
                      strokeOpacity={0.8}
                      dot={false}
                      isAnimationActive={false}
                    />
                  )}
                </LineChart>
              </ResponsiveContainer>
              </div>
            )}
          </div>

          <div className="mt-3 flex justify-center">
            <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
              {(['hourly', 'daily', 'weekly'] as const).map((g) => (
                <button
                  key={g}
                  onClick={() => {
                    setGranularity(g);
                    api.updateSettings({ job_history_granularity: g }).catch(() => {});
                  }}
                  className={`rounded-md px-2.5 py-1 capitalize ${
                    granularity === g ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'
                  }`}
                >
                  {g}
                </button>
              ))}
            </div>
          </div>
    </div>
  );

  const sharedNodeWorkMax = (() => {
    let maxVal = 0;
    for (const pt of util.series) {
      for (const n of util.nodes) {
        const v = Number(pt[`${n.node_id}_work_units`] ?? 0);
        if (Number.isFinite(v) && v > maxVal) maxVal = v;
      }
    }
    return maxVal > 0 ? Math.ceil(maxVal * 1.1 * 100) / 100 : 1;
  })();

  const nodeUtilCard = mode === 'live' && (
    <div className="flex h-full min-h-0 flex-col rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
      <div className={`grid min-h-0 flex-1 auto-rows-fr gap-3 ${util.nodes.length >= 2 ? 'grid-cols-2' : 'grid-cols-1'}`}>
      {util.nodes.map((n, idx) => {
        const spanFullRow = util.nodes.length >= 3 && util.nodes.length % 2 === 1 && idx === 0;
        return (
          <div
            key={n.node_id}
            className={`flex h-full min-h-0 flex-col rounded-lg border border-neutral-800/60 bg-black/25 p-3 ${
              spanFullRow ? 'col-span-2' : ''
            }`}
          >
            <div className="mb-1.5 flex flex-wrap items-center justify-between gap-1.5">
              <h2 className="text-sm font-semibold text-white truncate">{n.label}</h2>
              <div className="flex flex-wrap items-center gap-1 text-[10px]">
                {UTIL_METRICS.map((m) => {
                  const seriesKey = `${n.node_id}:${m.suffix}`;
                  const isHidden = hiddenNodeSeries[seriesKey] ?? DEFAULT_HIDDEN_NODE_SERIES.has(m.suffix);
                  const active = !isHidden;
                  return (
                    <button
                      key={m.suffix}
                      type="button"
                      aria-pressed={active}
                      onClick={() =>
                        setHiddenNodeSeries((prev) => {
                          const curHidden = prev[seriesKey] ?? DEFAULT_HIDDEN_NODE_SERIES.has(m.suffix);
                          return { ...prev, [seriesKey]: !curHidden };
                        })
                      }
                      className={`inline-flex items-center gap-1 rounded px-1 py-0.5 transition-opacity hover:bg-neutral-900 ${
                        active ? 'text-neutral-300' : 'text-neutral-600 line-through opacity-50'
                      }`}
                    >
                      <span className="h-2 w-2 rounded-full" style={{ backgroundColor: m.color }} />
                      {m.label}
                    </button>
                  );
                })}
              </div>
            </div>
            <div className="relative min-h-[8rem] w-full flex-1 overflow-hidden">
              <div className="absolute inset-0">
                <ResponsiveContainer width="100%" height="100%" minWidth={0}>
                <LineChart data={util.series} margin={{ top: 6, right: 8, bottom: 0, left: 0 }}>
                  <CartesianGrid strokeDasharray="3 3" stroke="#171717" />
                  <XAxis dataKey="bucket" stroke="#737373" fontSize={11} />
                  <YAxis yAxisId="pct" domain={[0, 100]} stroke="#737373" fontSize={11} unit="%" width={38} />
                  <YAxis yAxisId="work" domain={[0, sharedNodeWorkMax]} hide />
                  <Tooltip
                    wrapperStyle={{ pointerEvents: 'none', zIndex: 20 }}
                    content={({ active, payload }) => {
                      if (!active || !payload || payload.length === 0) return null;
                      return (
                        <div className="rounded-md border border-neutral-800 bg-black/95 px-2.5 py-1.5 text-[11px] leading-tight shadow-xl">
                          {payload.map((item) => {
                            if (item.value === null || item.value === undefined) return null;
                            const name = String(item.name ?? '');
                            const num = typeof item.value === 'number' ? item.value : Number(item.value);
                            let formatted = String(item.value);
                            if (Number.isFinite(num)) {
                              if (name === 'Work Units/s') {
                                formatted = `${num.toLocaleString(undefined, { maximumFractionDigits: 2 })} wu/s`;
                              } else {
                                formatted = `${num.toLocaleString()}%`;
                              }
                            }
                            return (
                              <div key={String(item.dataKey ?? name)} className="flex items-center justify-between gap-3 py-0.5" style={{ color: item.color || '#e5e5e5' }}>
                                <span>{name.replace(' %', '')}</span>
                                <span className="font-mono">{formatted}</span>
                              </div>
                            );
                          })}
                        </div>
                      );
                    }}
                  />
                  {UTIL_METRICS.filter((m) => !(hiddenNodeSeries[`${n.node_id}:${m.suffix}`] ?? DEFAULT_HIDDEN_NODE_SERIES.has(m.suffix))).map((m) => (
                    <Line
                      key={`${n.node_id}_${m.suffix}`}
                      yAxisId={m.suffix === 'work_units' ? 'work' : 'pct'}
                      type="monotone"
                      dataKey={`${n.node_id}_${m.suffix}`}
                      name={m.suffix === 'work_units' ? 'Work Units/s' : `${m.label} %`}
                      stroke={m.color}
                      strokeWidth={2}
                      dot={false}
                      isAnimationActive={false}
                    />
                  ))}
                </LineChart>
              </ResponsiveContainer>
              </div>
            </div>
          </div>
        );
      })}
      </div>
      <div className="mt-3 flex justify-center">
        <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs" aria-label="Node metrics window">
          {(['5m', '15m', '1h', '3h', '1d'] as const).map((w) => (
            <button
              key={w}
              type="button"
              onClick={() => {
                setUtilWindow(w);
                try {
                  localStorage.setItem('squisharr_node_util_window', w);
                } catch {
                  // ignore
                }
              }}
              className={`rounded-md px-2.5 py-1 ${
                utilWindow === w ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              {w}
            </button>
          ))}
        </div>
      </div>
    </div>
  );

  const modalEl = (
    <NodeSettingsModal
      node={editingNode}
      intelligentQueuing={intelligentQueuing}
      onClose={() => setEditingNode(null)}
      onSaved={(updated) => setNodes((prev) => prev.map((n) => (n.node_id === updated.node_id ? updated : n)))}
      onDeleted={(nodeId) => setNodes((prev) => prev.filter((n) => n.node_id !== nodeId))}
      onUpdateQueued={(nodeId) => setNodes((prev) => prev.map((n) => (n.node_id === nodeId ? { ...n, update_pending: true } : n)))}
    />
  );

  if (mode === 'test') {
    return (
      <div className="space-y-6">
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {kpiEtaCard}
          {kpiSavedCard}
          {kpiProgressCard}
          {kpiDiskCard}
        </div>
        {jobHistoryCard}
        {modalEl}
      </div>
    );
  }

  const widgets: DashboardWidgetDef[] = [
    { id: 'kpi-eta', label: 'Global Queue ETA', defaultColSpan: 3, node: kpiEtaCard },
    { id: 'kpi-progress', label: 'Media Conversion Progress', defaultColSpan: 6, node: kpiProgressCard },
    { id: 'kpi-saved', label: 'Total Space Saved', defaultColSpan: 3, node: kpiSavedCard },
    { id: 'kpi-disk', label: 'Library Drive Space', defaultColSpan: 6, node: kpiDiskCard },
    ...(libraryProgressCard ? [{ id: 'library-progress', label: 'Library Progress', defaultColSpan: 6, node: libraryProgressCard }] : []),
    ...(nodesWorkersCard ? [{ id: 'nodes-workers', label: 'Nodes & Workers', defaultColSpan: 12, node: nodesWorkersCard }] : []),
    { id: 'job-history', label: 'Job History', defaultColSpan: 6, node: jobHistoryCard },
    ...(nodeUtilCard ? [{ id: 'node-util', label: 'Node Resource Utilization', defaultColSpan: 6, node: nodeUtilCard }] : []),
    ...(activeJobsNode ? [{ id: 'active-jobs', label: 'Active Jobs', defaultColSpan: 12, node: activeJobsNode }] : []),
    ...(jobTabsNode ? [{ id: 'job-tabs', label: 'Queue / Failures / Complete', defaultColSpan: 12, node: jobTabsNode }] : []),
  ];

  return (
    <>
      <DashboardGrid widgets={widgets} editMode={editLayout} onDoneEdit={onDoneEditLayout} />
      {modalEl}
    </>
  );
}
