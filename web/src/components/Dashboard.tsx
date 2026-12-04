import { useEffect, useState } from 'react';
import {
  ResponsiveContainer,
  LineChart,
  Line,
  XAxis,
  YAxis,
  Tooltip,
  CartesianGrid,
} from 'recharts';
import { Cpu, HardDrive, Zap, Minus, Plus, Clock, Database, CheckCircle2, Server, Settings, Trash2, X, ArrowUpCircle, AlertTriangle, FolderOpen } from 'lucide-react';
import { api, DashboardStats, formatBytes, formatDurationSec, NodeUtilizationResponse, RemoteNode, WorkerCounts } from '../api';
import { RunPauseControl } from './RunPauseControl';
import { FileBrowserModal } from './FileBrowserModal';

const UTIL_METRICS = [
  { suffix: 'cpu', label: 'CPU', color: '#f59e0b' },
  { suffix: 'enc', label: 'ENCODER', color: '#10b981' },
  { suffix: 'gpu', label: 'GPU', color: '#a855f7' },
  { suffix: 'dec', label: 'DECODER', color: '#06b6d4' },
  { suffix: 'iowait', label: 'I/O', color: '#38bdf8' },
] as const;

interface DashboardProps {
  mode?: 'live' | 'test';
  refreshKey?: number;
  onStats?: (stats: DashboardStats) => void;
  onNodesChange?: (nodes: RemoteNode[]) => void;
}

export function Dashboard({ mode = 'live', refreshKey = 0, onStats, onNodesChange }: DashboardProps) {
  const [granularity, setGranularity] = useState<'minute' | 'hourly' | 'daily' | 'weekly'>('minute');
  const [showSavedGB, setShowSavedGB] = useState(true);
  const [stats, setStats] = useState<DashboardStats | null>(null);
  const [nodes, setNodes] = useState<RemoteNode[]>([]);
  const [editingNode, setEditingNode] = useState<RemoteNode | null>(null);
  const [nameDraft, setNameDraft] = useState('');
  const [cacheDraft, setCacheDraft] = useState('');
  const [cacheInputDraft, setCacheInputDraft] = useState(false);
  const [autoUpdateDraft, setAutoUpdateDraft] = useState(true);
  const [runOnStartupDraft, setRunOnStartupDraft] = useState(false);
  const [runModeDraft, setRunModeDraft] = useState<'windowed' | 'tray'>('windowed');
  const [allowCPUForGPUDraft, setAllowCPUForGPUDraft] = useState(false);
  const [allowGPUForCPUDraft, setAllowGPUForCPUDraft] = useState(false);
  const [browsingCache, setBrowsingCache] = useState(false);
  const [settingsErr, setSettingsErr] = useState('');
  const [util, setUtil] = useState<NodeUtilizationResponse>({ nodes: [], series: [] });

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
      api.nodesUtilization().then(setUtil).catch(() => {});
    }
  };

  useEffect(() => {
    load();
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, [granularity, mode, refreshKey]);

  const adjustNodeWorker = async (node: RemoteNode, key: 'gpu' | 'cpu' | 'io', delta: number) => {
    const next: WorkerCounts = {
      ...node.workers,
      [key]: Math.max(0, (node.workers?.[key] ?? 0) + delta),
    };
    await api.setNodeWorkers(node.node_id, next);
    setNodes((prev) => prev.map((n) => (n.node_id === node.node_id ? { ...n, workers: next } : n)));
  };

  const setNodePaused = async (node: RemoteNode, nextPaused: boolean) => {
    await api.setNodePaused(node.node_id, nextPaused);
    setNodes((prev) => {
      const updated = prev.map((n) => (n.node_id === node.node_id ? { ...n, paused: nextPaused } : n));
      onNodesChange?.(updated);
      return updated;
    });
  };

  const openNodeSettings = (node: RemoteNode) => {
    setEditingNode(node);
    setNameDraft(node.hostname || node.node_id);
    setCacheDraft(node.cache_dir || '');
    setCacheInputDraft(Boolean(node.cache_input));
    setAutoUpdateDraft(node.auto_update !== false);
    setRunOnStartupDraft(Boolean(node.run_on_startup));
    setRunModeDraft(node.run_mode === 'tray' ? 'tray' : 'windowed');
    setAllowCPUForGPUDraft(Boolean(node.allow_cpu_for_gpu));
    setAllowGPUForCPUDraft((node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc) && Boolean(node.allow_gpu_for_cpu));
    setSettingsErr('');
    setUpdateStatus('');
  };

  const [pushingUpdate, setPushingUpdate] = useState(false);
  const [updateStatus, setUpdateStatus] = useState('');

  const handlePushUpdate = async () => {
    if (!editingNode || editingNode.is_local) return;
    setSettingsErr('');
    setUpdateStatus('');
    setPushingUpdate(true);
    try {
      const res = await api.pushNodeUpdate(editingNode.node_id);
      setUpdateStatus(`Update queued (${res.filename} → v${res.target_version}). Node will restart shortly.`);
      setEditingNode((prev) => (prev ? { ...prev, update_pending: true } : prev));
      setNodes((prev) => prev.map((n) => (n.node_id === editingNode.node_id ? { ...n, update_pending: true } : n)));
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to push node update');
    } finally {
      setPushingUpdate(false);
    }
  };

  const saveNodeSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editingNode) return;
    const trimmedName = nameDraft.trim();
    const trimmedCache = cacheDraft.trim();
    if (!trimmedName) {
      setSettingsErr('Node name is required.');
      return;
    }
    setSettingsErr('');
    try {
      let nextHostname = editingNode.hostname;
      let nextCacheDir = editingNode.cache_dir;
      let nextCacheInput = Boolean(editingNode.cache_input);
      let nextAutoUpdate = editingNode.auto_update !== false;
      let nextRunOnStartup = Boolean(editingNode.run_on_startup);
      let nextRunMode: 'windowed' | 'tray' = editingNode.run_mode === 'tray' ? 'tray' : 'windowed';
      let nextAllowCPUForGPU = Boolean(editingNode.allow_cpu_for_gpu);
      let nextAllowGPUForCPU = Boolean(editingNode.allow_gpu_for_cpu);
      if (trimmedName !== (editingNode.hostname || editingNode.node_id)) {
        const res = await api.renameNode(editingNode.node_id, trimmedName);
        nextHostname = res.name;
      }
      if (trimmedCache !== (editingNode.cache_dir ?? '')) {
        const res = await api.setNodeCacheDir(editingNode.node_id, trimmedCache);
        nextCacheDir = res.cache_dir;
      }
      if (editingNode.is_local && cacheInputDraft !== Boolean(editingNode.cache_input)) {
        const res = await api.setNodeCacheInput(editingNode.node_id, cacheInputDraft);
        nextCacheInput = res.cache_input;
      }
      if (!editingNode.is_local && autoUpdateDraft !== (editingNode.auto_update !== false)) {
        const res = await api.setNodeAutoUpdate(editingNode.node_id, autoUpdateDraft);
        nextAutoUpdate = res.auto_update;
      }
      if (
        !editingNode.is_local &&
        (runOnStartupDraft !== Boolean(editingNode.run_on_startup) ||
          runModeDraft !== (editingNode.run_mode === 'tray' ? 'tray' : 'windowed'))
      ) {
        const res = await api.setNodeLaunchSettings(editingNode.node_id, {
          run_on_startup: runOnStartupDraft,
          run_mode: runModeDraft,
        });
        nextRunOnStartup = res.run_on_startup;
        nextRunMode = res.run_mode;
      }
      if (
        allowCPUForGPUDraft !== Boolean(editingNode.allow_cpu_for_gpu) ||
        allowGPUForCPUDraft !== Boolean(editingNode.allow_gpu_for_cpu)
      ) {
        const res = await api.setNodeOverflow(editingNode.node_id, {
          allow_cpu_for_gpu: allowCPUForGPUDraft,
          allow_gpu_for_cpu: allowGPUForCPUDraft,
        });
        nextAllowCPUForGPU = res.allow_cpu_for_gpu;
        nextAllowGPUForCPU = res.allow_gpu_for_cpu;
      }
      setNodes((prev) =>
        prev.map((n) =>
          n.node_id === editingNode.node_id
            ? {
                ...n,
                hostname: nextHostname,
                cache_dir: nextCacheDir,
                cache_input: nextCacheInput,
                auto_update: nextAutoUpdate,
                run_on_startup: nextRunOnStartup,
                run_mode: nextRunMode,
                allow_cpu_for_gpu: nextAllowCPUForGPU,
                allow_gpu_for_cpu: nextAllowGPUForCPU,
              }
            : n,
        ),
      );
      setEditingNode(null);
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to save node settings');
    }
  };

  const deleteEditingNode = async () => {
    if (!editingNode || editingNode.is_local) return;
    setSettingsErr('');
    try {
      await api.deleteNode(editingNode.node_id);
      setNodes((prev) => prev.filter((n) => n.node_id !== editingNode.node_id));
      setEditingNode(null);
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to delete node');
    }
  };

  const totalQueued = stats?.queue_buckets.reduce((acc, b) => acc + b.queued_count, 0) ?? 0;

  const formatSignedBytes = (bytes: number) => {
    if (bytes < 0) return `-${formatBytes(Math.abs(bytes))}`;
    return formatBytes(bytes);
  };

  return (
    <div className="space-y-6">
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
          <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
            <Clock className="h-4 w-4 text-sky-400" /> Global Queue ETA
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

        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
          <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
            <Database className="h-4 w-4 text-emerald-400" /> Total Space Saved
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

        {(() => {
          const libDone = stats?.library_completed_count ?? 0;
          const libTotal = stats?.library_total_count ?? 0;
          const libPct = libTotal > 0 ? Math.min(100, (libDone / libTotal) * 100) : 0;
          return (
            <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
              <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
                <CheckCircle2 className="h-4 w-4 text-sky-400" /> Media Conversion Progress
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
        })()}

        {(() => {
          const drives = stats?.library_disk_space ?? [];
          return (
            <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
              <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
                <HardDrive className="h-4 w-4 text-sky-400" /> Library Drive Space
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
        })()}
      </div>

      {mode === 'live' && (
        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
          <div className="flex items-center justify-between border-b border-neutral-800/80 px-5 py-3">
            <div className="flex items-center gap-2">
              <Server className="h-4 w-4 text-sky-400" />
              <h2 className="text-sm font-semibold text-white">Nodes & Workers</h2>
            </div>
            <span className="text-xs text-neutral-500">{nodes.length} {nodes.length === 1 ? 'node' : 'nodes'}</span>
          </div>
          <div className="divide-y divide-neutral-800/60">
            {nodes.map((node) => (
              <div key={node.node_id} className="flex flex-wrap items-center justify-between gap-4 px-5 py-3.5">
                <div className="flex items-center gap-3 min-w-[220px]">
                  <span className={`h-2 w-2 rounded-full ${node.online ? 'bg-emerald-400' : 'bg-rose-400'}`} />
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
                      <span>· {node.paused ? 'Paused' : 'Running'}</span>
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-center gap-3">

                  {([
                    { key: 'gpu', label: 'GPU', icon: Zap, color: 'text-emerald-400' },
                    { key: 'cpu', label: 'CPU', icon: Cpu, color: 'text-amber-400' },
                    { key: 'io', label: 'I/O', icon: HardDrive, color: 'text-sky-400' },
                  ] as const).map(({ key, label, icon: Icon, color }) => {
                    const hasGPU = node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc;
                    const disabled = key === 'gpu' && !hasGPU;
                    return (
                      <div
                        key={key}
                        title={disabled ? 'No compatible GPU detected on this node' : undefined}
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
                          {disabled ? 0 : (node.workers?.[key] ?? 0)}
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

                  <RunPauseControl compact paused={node.paused} onSetPaused={(p) => setNodePaused(node, p)} />
                  <button
                    type="button"
                    onClick={() => openNodeSettings(node)}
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
        </div>
      )}

      {editingNode && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4" role="dialog" aria-modal="true" aria-label="Node Settings">
          <form onSubmit={saveNodeSettings} className="w-full max-w-md space-y-4 rounded-xl border border-neutral-800 bg-neutral-950 p-5 shadow-2xl">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold text-white">Node Settings</h3>
              <button
                type="button"
                onClick={() => setEditingNode(null)}
                aria-label="Close Node Settings"
                className="rounded-md p-1 text-neutral-400 hover:bg-neutral-900 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            <label htmlFor="node-settings-name" className="block text-xs text-neutral-300">
              Node Name
              <input
                id="node-settings-name"
                type="text"
                value={nameDraft}
                onChange={(e) => setNameDraft(e.target.value)}
                className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
                autoFocus
              />
            </label>
            <div className="block text-xs text-neutral-300">
              <label htmlFor="node-settings-cache">Cache Directory</label>
              <div className="mt-1 flex items-center gap-2">
                <input
                  id="node-settings-cache"
                  type="text"
                  value={cacheDraft}
                  onChange={(e) => setCacheDraft(e.target.value)}
                  placeholder="/cache"
                  className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 font-mono text-sm text-white placeholder:text-neutral-600 focus:border-sky-500 focus:outline-none"
                />
                <button
                  type="button"
                  onClick={() => setBrowsingCache(true)}
                  aria-label="Browse cache folder"
                  className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs text-neutral-300 hover:bg-neutral-900 hover:text-white"
                >
                  <FolderOpen className="h-3.5 w-3.5 text-sky-400" /> Browse
                </button>
              </div>
            </div>
            {editingNode.is_local && (
              <label htmlFor="node-settings-cache-input" className="flex items-center gap-2 text-xs text-neutral-300">
                <input
                  id="node-settings-cache-input"
                  type="checkbox"
                  checked={cacheInputDraft}
                  onChange={(e) => setCacheInputDraft(e.target.checked)}
                />
                Copy input to cache before transcoding
              </label>
            )}
            <div className="space-y-2 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs text-neutral-300">
              <div className="text-[11px] font-medium uppercase tracking-wider text-neutral-500">Worker Overflow</div>
              <label className="flex items-center gap-2">
                <input
                  type="checkbox"
                  checked={allowCPUForGPUDraft}
                  onChange={(e) => setAllowCPUForGPUDraft(e.target.checked)}
                />
                Allow CPU workers to fill in for GPU tasks when idle
              </label>
              <label
                className={`flex items-center gap-2 ${
                  !(editingNode.capabilities ? editingNode.capabilities.includes('gpu') : editingNode.has_nvenc)
                    ? 'text-neutral-500 opacity-50 cursor-not-allowed'
                    : ''
                }`}
              >
                <input
                  type="checkbox"
                  disabled={!(editingNode.capabilities ? editingNode.capabilities.includes('gpu') : editingNode.has_nvenc)}
                  checked={
                    (editingNode.capabilities ? editingNode.capabilities.includes('gpu') : editingNode.has_nvenc) &&
                    allowGPUForCPUDraft
                  }
                  onChange={(e) => setAllowGPUForCPUDraft(e.target.checked)}
                />
                Allow GPU workers to fill in for CPU tasks when idle
              </label>
            </div>
            {!editingNode.is_local && (
              <div className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs">
                <div>
                  <div className="font-medium text-neutral-200">Automatic updates</div>
                  <div className="text-[11px] text-neutral-500">
                    Automatically update this node when its version differs from the server
                  </div>
                </div>
                <button
                  type="button"
                  role="switch"
                  aria-checked={autoUpdateDraft}
                  aria-label="Automatic updates"
                  onClick={() => setAutoUpdateDraft((v) => !v)}
                  className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                    autoUpdateDraft
                      ? 'border-emerald-500/60 bg-emerald-600'
                      : 'border-neutral-700 bg-neutral-800'
                  }`}
                >
                  <span
                    className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                      autoUpdateDraft ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
              </div>
            )}
            {!editingNode.is_local && (
              <>
                <div className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs">
                  <div>
                    <div className="font-medium text-neutral-200">Enable on startup</div>
                    <div className="text-[11px] text-neutral-500">
                      Start this node automatically when the host machine logs in
                    </div>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={runOnStartupDraft}
                    aria-label="Enable on startup"
                    onClick={() => setRunOnStartupDraft((v) => !v)}
                    className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                      runOnStartupDraft
                        ? 'border-emerald-500/60 bg-emerald-600'
                        : 'border-neutral-700 bg-neutral-800'
                    }`}
                  >
                    <span
                      className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                        runOnStartupDraft ? 'translate-x-4' : 'translate-x-0.5'
                      }`}
                    />
                  </button>
                </div>
                <div className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs">
                  <div>
                    <div className="font-medium text-neutral-200">Display mode</div>
                    <div className="text-[11px] text-neutral-500">
                      Run in system tray or keep console window visible
                    </div>
                  </div>
                  <div className="inline-flex rounded-lg border border-neutral-800 bg-neutral-950 p-0.5">
                    {([
                      { value: 'windowed', label: 'Run windowed' },
                      { value: 'tray', label: 'Run in tray' },
                    ] as const).map((opt) => (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => setRunModeDraft(opt.value)}
                        className={`rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors ${
                          runModeDraft === opt.value
                            ? 'bg-sky-500/20 text-sky-300'
                            : 'text-neutral-400 hover:text-neutral-200'
                        }`}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
              </>
            )}
            <div className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-neutral-400 space-y-1">
              <div className="flex items-center justify-between">
                <span>Node Version</span>
                <span className="font-mono text-neutral-200">{editingNode.version ? `v${editingNode.version}` : 'unknown'}</span>
              </div>
              {editingNode.incompatible && (
                <div className="flex items-center gap-1.5 text-amber-300">
                  <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                  <span>
                    Incompatible with server version.{' '}
                    {autoUpdateDraft ? 'Automatic update will run when idle, or use Force Update.' : 'Use Force Update to sync this node.'}
                  </span>
                </div>
              )}
            </div>
            {updateStatus && <p className="rounded-lg bg-emerald-500/15 px-3 py-2 text-xs text-emerald-300">{updateStatus}</p>}
            {settingsErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{settingsErr}</p>}
            <div className="flex items-center justify-between pt-2">
              <div className="flex items-center gap-2">
                {!editingNode.is_local && (
                  <>
                    <button
                      type="button"
                      disabled={pushingUpdate || !editingNode.online}
                      onClick={handlePushUpdate}
                      className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500/15 px-3 py-2 text-xs font-medium text-sky-300 hover:bg-sky-500/25 disabled:opacity-40"
                    >
                      <ArrowUpCircle className="h-3.5 w-3.5" />
                      {pushingUpdate ? 'Forcing...' : editingNode.update_pending ? 'Update Queued' : 'Force Update'}
                    </button>
                    <button
                      type="button"
                      onClick={deleteEditingNode}
                      className="inline-flex items-center gap-1.5 rounded-lg bg-rose-500/15 px-3 py-2 text-xs font-medium text-rose-300 hover:bg-rose-500/25"
                    >
                      <Trash2 className="h-3.5 w-3.5" /> Delete Node
                    </button>
                  </>
                )}
              </div>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => setEditingNode(null)}
                  className="rounded-lg bg-neutral-800 px-3 py-2 text-xs text-neutral-300 hover:bg-neutral-700"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  className="rounded-lg bg-sky-500 px-4 py-2 text-xs font-semibold text-black hover:bg-sky-400"
                >
                  Save
                </button>
              </div>
            </div>
          </form>
        </div>
      )}

      {mode === 'live' && (stats?.library_progress?.length ?? 0) > 0 && (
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
      )}

      <div className={mode === 'live' ? 'grid gap-4 lg:grid-cols-2' : ''}>
        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
            <div>
              <h2 className="text-base font-semibold text-white">Transcode Throughput</h2>
              <p className="text-xs text-neutral-400">Completed files and storage space saved over time</p>
            </div>
            <div className="flex items-center gap-3">
              <label htmlFor={`overlay-saved-${mode}`} className="flex items-center gap-2 text-xs text-neutral-300">
                <input
                  id={`overlay-saved-${mode}`}
                  name={`overlay-saved-${mode}`}
                  type="checkbox"
                  checked={showSavedGB}
                  onChange={(e) => setShowSavedGB(e.target.checked)}
                  className="rounded border-neutral-700 bg-black"
                />
                Overlay Space Saved (GB)
              </label>
              <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
                {(['minute', 'hourly', 'daily', 'weekly'] as const).map((g) => (
                  <button
                    key={g}
                    onClick={() => setGranularity(g)}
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

          <div className="relative h-64 w-full">
            {(stats?.throughput?.length ?? 0) === 0 ? (
              <div className="flex h-full w-full items-center justify-center rounded-lg border border-dashed border-neutral-800/80 text-xs text-neutral-500">
                No completed transcodes yet
              </div>
            ) : (
              <ResponsiveContainer width="100%" height="100%">
                <LineChart data={stats?.throughput ?? []}>
                  <CartesianGrid strokeDasharray="3 3" stroke="#171717" />
                  <XAxis dataKey="bucket" stroke="#737373" fontSize={12} />
                  <YAxis yAxisId="left" stroke="#38bdf8" fontSize={12} allowDecimals={false} />
                  {showSavedGB && <YAxis yAxisId="right" orientation="right" stroke="#34d399" fontSize={12} />}
                  <Tooltip
                    contentStyle={{ backgroundColor: '#000000', borderColor: '#262626', fontSize: '12px' }}
                  />
                  <Line
                    yAxisId="left"
                    type="monotone"
                    dataKey="count"
                    name="Transcodes"
                    stroke="#38bdf8"
                    strokeWidth={2}
                    dot={(stats?.throughput?.length ?? 0) <= 1 ? { r: 3 } : false}
                  />
                  {showSavedGB && (
                    <Line
                      yAxisId="right"
                      type="monotone"
                      dataKey="saved_gb"
                      name="Saved (GB)"
                      stroke="#34d399"
                      strokeWidth={2}
                      dot={(stats?.throughput?.length ?? 0) <= 1 ? { r: 3 } : false}
                    />
                  )}
                </LineChart>
              </ResponsiveContainer>
            )}
          </div>
        </div>

        {mode === 'live' && (
          <div className={`grid gap-3 ${util.nodes.length >= 2 ? 'grid-cols-2' : 'grid-cols-1'}`}>
            {util.nodes.map((n) => {
              const chartHeight = util.nodes.length >= 3 ? 'h-28' : 'h-64';
              return (
                <div key={n.node_id} className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
                  <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                    <h2 className="text-sm font-semibold text-white truncate">{n.label}</h2>
                    <div className="flex flex-wrap items-center gap-2.5 text-[11px]">
                      {UTIL_METRICS.map((m) => (
                        <span key={m.suffix} className="inline-flex items-center gap-1 text-neutral-300">
                          <span className="h-2 w-2 rounded-full" style={{ backgroundColor: m.color }} />
                          {m.label}
                        </span>
                      ))}
                    </div>
                  </div>
                  <div className={`${chartHeight} w-full`}>
                    <ResponsiveContainer width="100%" height="100%">
                      <LineChart data={util.series}>
                        <CartesianGrid strokeDasharray="3 3" stroke="#171717" />
                        <XAxis dataKey="bucket" stroke="#737373" fontSize={11} />
                        <YAxis domain={[0, 100]} stroke="#737373" fontSize={11} unit="%" width={38} />
                        <Tooltip
                          contentStyle={{ backgroundColor: '#000000', borderColor: '#262626', fontSize: '12px' }}
                        />
                        {UTIL_METRICS.map((m) => (
                          <Line
                            key={`${n.node_id}_${m.suffix}`}
                            type="monotone"
                            dataKey={`${n.node_id}_${m.suffix}`}
                            name={`${m.label} %`}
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
              );
            })}
          </div>
        )}
      </div>
      <FileBrowserModal
        open={Boolean(editingNode && browsingCache)}
        nodeId={editingNode?.node_id || 'local'}
        nodeLabel={editingNode ? editingNode.hostname || editingNode.node_id : 'Server'}
        initialPath={cacheDraft}
        title="Select Cache Directory"
        onSelect={(chosen) => setCacheDraft(chosen)}
        onClose={() => setBrowsingCache(false)}
      />
    </div>
  );
}
