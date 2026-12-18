import { useEffect, useState } from 'react';
import { AlertTriangle, ArrowUpCircle, Download, FolderOpen, Trash2, X } from 'lucide-react';
import { api, NodeSchedule, RemoteNode } from '../api';
import { downloadTextEndpoint } from '../utils/download';
import { FileBrowserModal } from './FileBrowserModal';
import { NodeScheduleGrid, normalizeSchedule } from './NodeScheduleGrid';

interface NodeSettingsModalProps {
  node: RemoteNode | null;
  inline?: boolean;
  intelligentQueuing?: boolean;
  onClose: () => void;
  onSaved: (updated: RemoteNode) => void;
  onDeleted: (nodeId: string) => void;
  onUpdateQueued?: (nodeId: string) => void;
}

export function NodeSettingsModal({
  node,
  inline = false,
  onClose,
  onSaved,
  onDeleted,
  onUpdateQueued,
}: NodeSettingsModalProps) {
  const [nameDraft, setNameDraft] = useState('');
  const [cacheDraft, setCacheDraft] = useState('');
  const [cacheInputDraft, setCacheInputDraft] = useState(false);
  const [autoUpdateDraft, setAutoUpdateDraft] = useState(true);
  const [runOnStartupDraft, setRunOnStartupDraft] = useState(false);
  const [runAsServiceDraft, setRunAsServiceDraft] = useState(false);
  const [runModeDraft, setRunModeDraft] = useState<'windowed' | 'tray'>('windowed');
  const [allowCPUForGPUDraft, setAllowCPUForGPUDraft] = useState(false);
  const [allowGPUForCPUDraft, setAllowGPUForCPUDraft] = useState(false);
  const [scheduleDraft, setScheduleDraft] = useState<NodeSchedule>(() => normalizeSchedule(null));
  const [browsingCache, setBrowsingCache] = useState(false);
  const [settingsErr, setSettingsErr] = useState('');
  const [pushingUpdate, setPushingUpdate] = useState(false);
  const [downloadingLogs, setDownloadingLogs] = useState(false);
  const [updateStatus, setUpdateStatus] = useState('');
  const [updatePendingLocal, setUpdatePendingLocal] = useState(false);
  const [vsrEnabledLocal, setVsrEnabledLocal] = useState(false);
  const [togglingVSR, setTogglingVSR] = useState(false);
  const [liveVSR, setLiveVSR] = useState<{
    status?: string;
    error?: string;
    stage?: string;
    progress?: number;
  } | null>(null);
  const [uacPromptContext, setUacPromptContext] = useState<'service' | 'vsr' | null>(null);

  const curVSRStatus = liveVSR?.status ?? node?.vsr_status;
  const curVSRError = liveVSR?.error ?? node?.vsr_error;
  const curVSRStage = liveVSR?.stage ?? node?.vsr_stage;
  const curVSRProgress = liveVSR?.progress ?? node?.vsr_progress;

  useEffect(() => {
    if (!node) return;
    if (curVSRStatus !== 'installing' && curVSRStatus !== 'uninstalling') return;
    let cancelled = false;
    const poll = async () => {
      try {
        const list = await api.listNodes();
        if (cancelled) return;
        const fresh = list.find((n) => n.node_id === node.node_id);
        if (fresh) {
          setLiveVSR({
            status: fresh.vsr_status,
            error: fresh.vsr_error,
            stage: fresh.vsr_stage,
            progress: fresh.vsr_progress,
          });
          setVsrEnabledLocal(Boolean(fresh.vsr_enabled));
          onSaved(fresh);
        }
      } catch {
        // ignore transient poll errors
      }
    };
    void poll();
    const timer = window.setInterval(poll, 1200);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [node?.node_id, curVSRStatus]);

  useEffect(() => {
    if (!node) return;
    setLiveVSR(null);
    setNameDraft(node.hostname || node.node_id);
    setCacheDraft(node.cache_dir || '');
    setCacheInputDraft(Boolean(node.cache_input));
    setAutoUpdateDraft(node.auto_update !== false);
    const asService = Boolean(node.run_as_service);
    setRunOnStartupDraft(asService ? false : Boolean(node.run_on_startup));
    setRunAsServiceDraft(asService);
    setRunModeDraft(node.run_mode === 'tray' ? 'tray' : 'windowed');
    setAllowCPUForGPUDraft(Boolean(node.allow_cpu_for_gpu));
    setAllowGPUForCPUDraft((node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc) && Boolean(node.allow_gpu_for_cpu));
    setScheduleDraft(normalizeSchedule(node.schedule));
    setBrowsingCache(false);
    setSettingsErr('');
    setDownloadingLogs(false);
    setUpdateStatus('');
    setUpdatePendingLocal(Boolean(node.update_pending));
    setVsrEnabledLocal(Boolean(node.vsr_enabled));
    setTogglingVSR(false);
    setUacPromptContext(null);
  }, [node]);

  if (!node) return null;

  const hasGPU = node.capabilities ? node.capabilities.includes('gpu') : node.has_nvenc;

  const handlePushUpdate = async () => {
    if (node.is_local) return;
    setSettingsErr('');
    setDownloadingLogs(false);
    setUpdateStatus('');
    setPushingUpdate(true);
    try {
      const res = await api.pushNodeUpdate(node.node_id);
      setUpdateStatus(`Update queued (${res.filename} → v${res.target_version}). Node will restart shortly.`);
      setUpdatePendingLocal(true);
      onUpdateQueued?.(node.node_id);
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to push node update');
    } finally {
      setPushingUpdate(false);
    }
  };

  const handleDownloadLogs = async () => {
    setSettingsErr('');
    setDownloadingLogs(true);
    try {
      const nodeId = node.node_id || 'local';
      await downloadTextEndpoint(
        `/api/logs/node/export?node_id=${encodeURIComponent(nodeId)}`,
        `squisharr-node-${nodeId}-logs.txt`,
      );
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to download node logs');
    } finally {
      setDownloadingLogs(false);
    }
  };

  const saveNodeSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedName = nameDraft.trim();
    const trimmedCache = cacheDraft.trim();
    if (!trimmedName) {
      setSettingsErr('Node name is required.');
      return;
    }
    setSettingsErr('');
    try {
      let nextHostname = node.hostname;
      let nextCacheDir = node.cache_dir;
      let nextCacheInput = Boolean(node.cache_input);
      let nextAutoUpdate = node.auto_update !== false;
      let nextRunOnStartup = Boolean(node.run_on_startup);
      let nextRunAsService = Boolean(node.run_as_service);
      let nextRunMode: 'windowed' | 'tray' = node.run_mode === 'tray' ? 'tray' : 'windowed';
      let nextAllowCPUForGPU = Boolean(node.allow_cpu_for_gpu);
      let nextAllowGPUForCPU = Boolean(node.allow_gpu_for_cpu);
      let nextSchedule = node.schedule;

      if (trimmedName !== (node.hostname || node.node_id)) {
        const res = await api.renameNode(node.node_id, trimmedName);
        nextHostname = res.name;
      }
      if (trimmedCache !== (node.cache_dir ?? '')) {
        const res = await api.setNodeCacheDir(node.node_id, trimmedCache);
        nextCacheDir = res.cache_dir;
      }
      if (node.is_local && cacheInputDraft !== Boolean(node.cache_input)) {
        const res = await api.setNodeCacheInput(node.node_id, cacheInputDraft);
        nextCacheInput = res.cache_input;
      }
      if (!node.is_local && autoUpdateDraft !== (node.auto_update !== false)) {
        const res = await api.setNodeAutoUpdate(node.node_id, autoUpdateDraft);
        nextAutoUpdate = res.auto_update;
      }
      if (
        !node.is_local &&
        (runOnStartupDraft !== Boolean(node.run_on_startup) ||
          runAsServiceDraft !== Boolean(node.run_as_service) ||
          runModeDraft !== (node.run_mode === 'tray' ? 'tray' : 'windowed'))
      ) {
        const res = await api.setNodeLaunchSettings(node.node_id, {
          run_on_startup: runOnStartupDraft,
          run_as_service: runAsServiceDraft,
          run_mode: runModeDraft,
        });
        nextRunOnStartup = res.run_on_startup;
        nextRunAsService = res.run_as_service;
        nextRunMode = res.run_mode;
      }
      if (
        allowCPUForGPUDraft !== Boolean(node.allow_cpu_for_gpu) ||
        allowGPUForCPUDraft !== Boolean(node.allow_gpu_for_cpu)
      ) {
        const res = await api.setNodeOverflow(node.node_id, {
          allow_cpu_for_gpu: allowCPUForGPUDraft,
          allow_gpu_for_cpu: allowGPUForCPUDraft,
        });
        nextAllowCPUForGPU = res.allow_cpu_for_gpu;
        nextAllowGPUForCPU = res.allow_gpu_for_cpu;
      }
      if (JSON.stringify(scheduleDraft) !== JSON.stringify(normalizeSchedule(node.schedule))) {
        const res = await api.setNodeSchedule(node.node_id, scheduleDraft);
        nextSchedule = res.schedule;
      }

      onSaved({
        ...node,
        hostname: nextHostname,
        cache_dir: nextCacheDir,
        cache_input: nextCacheInput,
        auto_update: nextAutoUpdate,
        run_on_startup: nextRunOnStartup,
        run_as_service: nextRunAsService,
        run_mode: nextRunMode,
        allow_cpu_for_gpu: nextAllowCPUForGPU,
        allow_gpu_for_cpu: nextAllowGPUForCPU,
        schedule: nextSchedule,
      });
      onClose();
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to save node settings');
    }
  };

  const deleteEditingNode = async () => {
    if (node.is_local) return;
    setSettingsErr('');
    try {
      await api.deleteNode(node.node_id);
      onDeleted(node.node_id);
      onClose();
    } catch (err) {
      setSettingsErr(err instanceof Error ? err.message : 'Failed to delete node');
    }
  };

  const formBody = (
    <form
      onSubmit={saveNodeSettings}
      className={
        inline
          ? 'space-y-4'
          : `w-full ${scheduleDraft.enabled ? 'max-w-2xl' : 'max-w-md'} max-h-[90vh] overflow-y-auto space-y-4 rounded-xl border border-neutral-800 bg-neutral-950 p-5 shadow-2xl`
      }
    >
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-semibold text-white">
          {inline ? `Edit Node: ${node.hostname || node.node_id}` : 'Node Settings'}
        </h3>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close Node Settings"
          className="rounded-md p-1 text-neutral-400 hover:bg-neutral-900 hover:text-white"
        >
          <X className="h-4 w-4" />
        </button>
      </div>
      <div className={inline ? 'grid gap-4 md:grid-cols-2' : 'space-y-4'}>
        <label htmlFor="node-settings-name" className="block text-xs text-neutral-300">
          Node Name
          <input
            id="node-settings-name"
            type="text"
            value={nameDraft}
            onChange={(e) => setNameDraft(e.target.value)}
            className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
            autoFocus={!inline}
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
      </div>
          {node.is_local && (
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
                !hasGPU ? 'text-neutral-500 opacity-50 cursor-not-allowed' : ''
              }`}
            >
              <input
                type="checkbox"
                disabled={!hasGPU}
                checked={hasGPU && allowGPUForCPUDraft}
                onChange={(e) => setAllowGPUForCPUDraft(e.target.checked)}
              />
              Allow GPU workers to fill in for CPU tasks when idle
            </label>
          </div>
          {!node.is_local && (
            <>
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
              <div className={`flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs ${runAsServiceDraft ? 'opacity-50' : ''}`}>
                <div>
                  <div className="font-medium text-neutral-200">Enable on startup</div>
                  <div className="text-[11px] text-neutral-500">
                    {runAsServiceDraft
                      ? 'Disabled while Install as service is enabled (service starts automatically at boot)'
                      : 'Start this node automatically when the host machine logs in'}
                  </div>
                </div>
                <button
                  type="button"
                  role="switch"
                  disabled={runAsServiceDraft}
                  aria-checked={runAsServiceDraft ? false : runOnStartupDraft}
                  aria-label="Enable on startup"
                  onClick={() => setRunOnStartupDraft((v) => !v)}
                  className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                    runAsServiceDraft ? 'cursor-not-allowed border-neutral-800 bg-neutral-900' :
                    runOnStartupDraft
                      ? 'border-emerald-500/60 bg-emerald-600'
                      : 'border-neutral-700 bg-neutral-800'
                  }`}
                >
                  <span
                    className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                      !runAsServiceDraft && runOnStartupDraft ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
              </div>
          <div className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs">
                <div>
                  <div className="font-medium text-neutral-200">Install as service</div>
                  <div className="text-[11px] text-neutral-500">
                    Run as SYSTEM on Windows or systemd on Linux so this node starts without logging in
                  </div>
                </div>
                <button
                  type="button"
                  role="switch"
                  aria-checked={runAsServiceDraft}
                  aria-label="Install as service"
                  onClick={() => {
                    setRunAsServiceDraft((v) => {
                      const next = !v;
                      if (next) {
                        setRunOnStartupDraft(false);
                        setUacPromptContext('service');
                      }
                      return next;
                    });
                  }}
                  className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                    runAsServiceDraft
                      ? 'border-emerald-500/60 bg-emerald-600'
                      : 'border-neutral-700 bg-neutral-800'
                  }`}
                >
                  <span
                    className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                      runAsServiceDraft ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
              </div>
              <div className={`flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs ${runAsServiceDraft ? 'opacity-50' : ''}`}>
                <div>
                  <div className="font-medium text-neutral-200">Display mode</div>
                  <div className="text-[11px] text-neutral-500">
                    {runAsServiceDraft
                      ? 'Not used while running headless as a system service'
                      : 'Run in system tray or keep console window visible'}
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
                      disabled={runAsServiceDraft}
                      onClick={() => setRunModeDraft(opt.value)}
                      className={`rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors ${
                        runAsServiceDraft ? 'cursor-not-allowed text-neutral-600' :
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
          <div className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2.5 text-xs">
                <div className="min-w-0">
                  <div className="flex items-center gap-2">
                    <span className="font-medium text-neutral-200">Subtitle Removal (VSR)</span>
                    <span
                      className={`rounded px-1.5 py-0.5 text-[10px] font-medium ${
                        curVSRStatus === 'installed'
                          ? 'bg-emerald-500/15 text-emerald-300'
                          : curVSRStatus === 'installing' || curVSRStatus === 'uninstalling'
                          ? 'bg-sky-500/15 text-sky-300'
                          : curVSRStatus === 'error'
                          ? 'bg-rose-500/15 text-rose-300'
                          : 'bg-neutral-800 text-neutral-400'
                      }`}
                    >
                      {curVSRStatus === 'installed'
                        ? 'Installed'
                        : curVSRStatus === 'installing'
                        ? 'Installing...'
                        : curVSRStatus === 'uninstalling'
                        ? 'Uninstalling...'
                        : curVSRStatus === 'error'
                        ? 'Error'
                        : vsrEnabledLocal
                        ? 'Pending...'
                        : 'Not Installed'}
                    </span>
                  </div>
                  <div className="text-[11px] text-neutral-500">
                    Install Python + PyTorch + PaddleOCR + RAFT + LaMa so this node can run burned-in subtitle removal jobs
                  </div>
                  {curVSRStatus === 'installing' && (
                    <div className="mt-2 space-y-1">
                      <div className="flex items-center justify-between gap-2 text-[11px] text-sky-300">
                        <span className="truncate">{curVSRStage || 'Installing VSR runtime...'}</span>
                        <span className="shrink-0 tabular-nums">{Math.round(curVSRProgress ?? 0)}%</span>
                      </div>
                      <div className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-800">
                        <div
                          className="h-full rounded-full bg-sky-500 transition-all duration-300"
                          style={{ width: `${Math.min(100, Math.max(4, curVSRProgress ?? 0))}%` }}
                        />
                      </div>
                    </div>
                  )}
                  {curVSRStatus === 'error' && curVSRError && (
                    <div className="mt-1 truncate text-[11px] text-rose-400" title={curVSRError}>
                      {curVSRError}
                    </div>
                  )}
                </div>
                <button
                  type="button"
                  disabled={
                    togglingVSR ||
                    (!node.is_local && !node.online) ||
                    curVSRStatus === 'installing' ||
                    curVSRStatus === 'uninstalling'
                  }
                  onClick={async () => {
                    const next = !(curVSRStatus === 'installed' || vsrEnabledLocal);
                    setTogglingVSR(true);
                    setSettingsErr('');
                    try {
                      await api.setNodeVSR(node.node_id, next);
                      setVsrEnabledLocal(next);
                      setLiveVSR({
                        status: next ? 'installing' : 'uninstalling',
                        stage: next ? 'Starting VSR install...' : 'Uninstalling VSR...',
                        progress: 0,
                      });
                      if (next && !node.is_local) {
                        setUacPromptContext('vsr');
                      }
                      onSaved({
                        ...node,
                        vsr_enabled: next,
                        vsr_status: next ? 'installing' : 'uninstalling',
                      });
                    } catch (err) {
                      setSettingsErr(err instanceof Error ? err.message : 'Failed to update VSR setting');
                    } finally {
                      setTogglingVSR(false);
                    }
                  }}
                  className={`shrink-0 rounded-lg border px-2.5 py-1.5 text-[11px] font-medium transition-colors disabled:opacity-50 ${
                    curVSRStatus === 'installed' || vsrEnabledLocal
                      ? 'border-rose-500/40 bg-rose-500/10 text-rose-300 hover:bg-rose-500/20'
                      : 'border-violet-500/40 bg-violet-500/15 text-violet-200 hover:bg-violet-500/25'
                  }`}
                >
                  {curVSRStatus === 'installing'
                    ? 'Installing...'
                    : curVSRStatus === 'uninstalling'
                    ? 'Uninstalling...'
                    : curVSRStatus === 'installed' || vsrEnabledLocal
                    ? 'Uninstall VSR'
                    : 'Install VSR'}
                </button>
              </div>
          <div className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-neutral-400 space-y-1">
            <div className="flex items-center justify-between">
              <span>Node Version</span>
              <span className="font-mono text-neutral-200">{node.version ? `v${node.version}` : 'unknown'}</span>
            </div>
            {node.incompatible && (
              <div className="flex items-center gap-1.5 text-amber-300">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span>
                  Incompatible with server version.{' '}
                  {autoUpdateDraft ? 'Automatic update will run when idle, or use Force Update.' : 'Use Force Update to sync this node.'}
                </span>
              </div>
            )}
          </div>
          <NodeScheduleGrid
            value={scheduleDraft}
            baseCaps={node.workers}
            hasGPU={hasGPU}
            onChange={setScheduleDraft}
          />
          {updateStatus && <p className="rounded-lg bg-emerald-500/15 px-3 py-2 text-xs text-emerald-300">{updateStatus}</p>}
          {settingsErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{settingsErr}</p>}
          <div className="flex flex-wrap items-center justify-between gap-2 pt-2">
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={downloadingLogs || (!node.is_local && !node.online)}
                onClick={handleDownloadLogs}
                className="inline-flex items-center gap-1.5 rounded-lg bg-teal-500/15 px-3 py-2 text-xs font-medium text-teal-300 hover:bg-teal-500/25 disabled:opacity-40"
              >
                <Download className="h-3.5 w-3.5" />
                {downloadingLogs ? 'Downloading...' : 'Download Logs'}
              </button>
              {!node.is_local && (
                <>
                  <button
                    type="button"
                    disabled={pushingUpdate || !node.online}
                    onClick={handlePushUpdate}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500/15 px-3 py-2 text-xs font-medium text-sky-300 hover:bg-sky-500/25 disabled:opacity-40"
                  >
                    <ArrowUpCircle className="h-3.5 w-3.5" />
                    {pushingUpdate ? 'Forcing...' : updatePendingLocal ? 'Update Queued' : 'Force Update'}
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
                onClick={onClose}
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
  );

  return (
    <>
      {inline ? (
        <section aria-label="Node Settings" className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          {formBody}
        </section>
      ) : (
        <div
          onClick={(e) => {
            if (e.target === e.currentTarget) onClose();
          }}
          className="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/70 p-4"
          role="dialog"
          aria-modal="true"
          aria-label="Node Settings"
        >
          {formBody}
        </div>
      )}
      <FileBrowserModal
        open={browsingCache}
        nodeId={node.node_id || 'local'}
        nodeLabel={node.hostname || node.node_id}
        initialPath={cacheDraft}
        title="Select Cache Directory"
        onSelect={(chosen) => setCacheDraft(chosen)}
        onClose={() => setBrowsingCache(false)}
      />
      {uacPromptContext !== null && (
        <div
          onClick={(e) => {
            if (e.target === e.currentTarget) setUacPromptContext(null);
          }}
          className="fixed inset-0 z-[60] flex items-center justify-center bg-black/75 p-4"
          role="dialog"
          aria-modal="true"
          aria-label="Accept UAC Prompt"
        >
          <div className="w-full max-w-md rounded-2xl border border-amber-500/40 bg-neutral-950 p-5 shadow-2xl">
            <div className="flex items-start gap-3">
              <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0 text-amber-400" />
              <div className="space-y-2">
                <h3 className="text-sm font-semibold text-white">Accept UAC Prompt on Host</h3>
                <p className="text-xs leading-relaxed text-neutral-300">
                  {uacPromptContext === 'service' ? (
                    <>
                      When you click <span className="font-semibold text-white">Save</span>, Windows will show a User Account Control (UAC) prompt on{' '}
                      <span className="font-mono text-amber-200">{node.hostname || node.node_id}</span> to install and start the{' '}
                      <span className="font-mono text-white">SquisharrNode</span> SYSTEM service. Please accept that UAC prompt on the machine so the service can be installed.
                    </>
                  ) : (
                    <>
                      Installing VSR on{' '}
                      <span className="font-mono text-amber-200">{node.hostname || node.node_id}</span> may trigger a User Account Control (UAC) prompt on that machine. Please check the host and accept the UAC prompt if one appears so the VSR installation can finish.
                    </>
                  )}
                </p>
              </div>
            </div>
            <div className="mt-4 flex justify-end">
              <button
                type="button"
                onClick={() => setUacPromptContext(null)}
                className="rounded-lg bg-amber-500 px-3.5 py-1.5 text-xs font-semibold text-black hover:bg-amber-400"
              >
                Got it
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  );
}
