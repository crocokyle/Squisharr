import { useEffect, useMemo, useRef, useState } from 'react';
import { RotateCcw, EyeOff, HelpCircle } from 'lucide-react';
import { api, JobStatusCounts, RemoteNode } from '../api';
import { JobTable } from './JobTable';

export function ActiveJobsCard({
  mode = 'live',
  refreshKey = 0,
  onOpenHistory,
}: {
  mode?: 'live' | 'test';
  refreshKey?: number;
  onOpenHistory: (fileId: number, filePath: string) => void;
}) {
  const [nodes, setNodes] = useState<RemoteNode[]>([]);
  const [selectedNode, setSelectedNode] = useState<string>('all');
  const [intelligentQueuing, setIntelligentQueuing] = useState<boolean>(true);
  const [togglingIQ, setTogglingIQ] = useState<boolean>(false);
  const [iqTooltipHover, setIqTooltipHover] = useState<boolean>(false);
  const [iqTooltipPinned, setIqTooltipPinned] = useState<boolean>(false);
  const iqTooltipRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!iqTooltipPinned) return;
    const onDocClick = (e: MouseEvent) => {
      if (iqTooltipRef.current && !iqTooltipRef.current.contains(e.target as Node)) {
        setIqTooltipPinned(false);
      }
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [iqTooltipPinned]);

  useEffect(() => {
    if (mode === 'test') return;
    const loadNodes = () => api.listNodes().then(setNodes).catch(() => {});
    loadNodes();
    api
      .getWorkers('live')
      .then((w) => {
        if (typeof w.intelligent_queuing === 'boolean') {
          setIntelligentQueuing(w.intelligent_queuing);
        }
      })
      .catch(() => {});
    const onWorkersChanged = (ev: Event) => {
      const detail = (ev as CustomEvent<{ intelligent_queuing?: boolean }>).detail;
      if (detail && typeof detail.intelligent_queuing === 'boolean') {
        setIntelligentQueuing(detail.intelligent_queuing);
      }
    };
    window.addEventListener('squisharr:workers-changed', onWorkersChanged);
    const t = setInterval(loadNodes, 5000);
    return () => {
      window.removeEventListener('squisharr:workers-changed', onWorkersChanged);
      clearInterval(t);
    };
  }, [mode]);

  const nodeTabs =
    mode === 'test'
      ? [{ id: 'all', label: 'All Nodes' }, { id: 'local', label: 'Host (local)' }]
      : [
          { id: 'all', label: 'All Nodes' },
          ...nodes.map((n) => ({
            id: n.node_id,
            label: n.is_local ? 'Host (local)' : n.node_id,
          })),
        ];

  const nodeLabels = useMemo(() => {
    const map: Record<string, string> = { local: 'Host (local)' };
    for (const n of nodes) {
      map[n.node_id] = n.is_local ? 'Host (local)' : n.hostname || n.node_id;
    }
    return map;
  }, [nodes]);

  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950">
      <div className="grid grid-cols-1 items-center gap-3 border-b border-neutral-800/80 px-5 py-3.5 sm:grid-cols-3">
        <div className="flex flex-wrap items-center gap-3">
          <h2 className="text-sm font-semibold uppercase tracking-wider text-neutral-300">
            {mode === 'test' ? 'Active Test Jobs' : 'Active Jobs'}
          </h2>
          {mode === 'live' && (
            <div ref={iqTooltipRef} className="relative ml-4 inline-flex items-center gap-1.5">
              <label className="inline-flex cursor-pointer items-center gap-2 text-xs text-neutral-300 select-none">
                <button
                  type="button"
                  role="switch"
                  aria-checked={intelligentQueuing}
                  aria-label="Intelligent hardware queuing"
                  disabled={togglingIQ}
                  onClick={async () => {
                    const next = !intelligentQueuing;
                    setIntelligentQueuing(next);
                    setTogglingIQ(true);
                    try {
                      const res = await api.setIntelligentQueuing(next);
                      if (typeof res.intelligent_queuing === 'boolean') {
                        setIntelligentQueuing(res.intelligent_queuing);
                      }
                      window.dispatchEvent(new CustomEvent('squisharr:workers-changed', { detail: res }));
                    } catch {
                      setIntelligentQueuing(!next);
                    } finally {
                      setTogglingIQ(false);
                    }
                  }}
                  className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                    intelligentQueuing
                      ? 'border-emerald-500/60 bg-emerald-600'
                      : 'border-neutral-700 bg-neutral-800'
                  } disabled:opacity-50`}
                >
                  <span
                    className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                      intelligentQueuing ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
                <span className="text-neutral-400">Intelligent hardware queuing</span>
              </label>
              <button
                type="button"
                aria-label="Intelligent hardware queuing info"
                aria-expanded={iqTooltipHover || iqTooltipPinned}
                onMouseEnter={() => setIqTooltipHover(true)}
                onMouseLeave={() => setIqTooltipHover(false)}
                onClick={() => setIqTooltipPinned((p) => !p)}
                className="inline-flex items-center justify-center rounded-full text-neutral-500 transition-colors hover:text-sky-400 focus:outline-none focus:text-sky-400"
              >
                <HelpCircle className="h-3.5 w-3.5" />
              </button>
              {(iqTooltipHover || iqTooltipPinned) && (
                <div
                  role="tooltip"
                  onMouseEnter={() => setIqTooltipHover(true)}
                  onMouseLeave={() => setIqTooltipHover(false)}
                  className="absolute left-0 top-full z-50 mt-2 w-72 rounded-xl border border-neutral-800 bg-neutral-950/95 p-3 text-xs leading-relaxed text-neutral-300 shadow-2xl ring-1 ring-white/5 backdrop-blur-sm"
                >
                  Intelligent hardware queuing assesses which types of workers (CPU, GPU, or IO) can handle more work and assigns jobs to make use of all your hardware, churning through your library faster than traditional queuing.
                </div>
              )}
            </div>
          )}
        </div>
        <div className="flex justify-center">
          <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
            {nodeTabs.map((t) => (
              <button
                key={t.id}
                onClick={() => setSelectedNode(t.id)}
                className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                  selectedNode === t.id
                    ? 'bg-sky-500/20 text-sky-300'
                    : 'text-neutral-400 hover:text-neutral-200'
                }`}
              >
                {t.label}
              </button>
            ))}
          </div>
        </div>
        <div className="flex items-center justify-end gap-4 text-xs text-neutral-400">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full bg-emerald-500" /> GPU
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full bg-amber-500" /> CPU
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full bg-sky-500" /> I/O
          </span>
        </div>
      </div>
      <JobTable tab="active" mode={mode} refreshKey={refreshKey} nodeFilter={selectedNode} nodeLabels={nodeLabels} onOpenHistory={onOpenHistory} />
    </div>
  );
}

export function JobTabsCard({
  mode = 'live',
  refreshKey = 0,
  counts,
  onOpenHistory,
}: {
  mode?: 'live' | 'test';
  refreshKey?: number;
  counts?: JobStatusCounts;
  onOpenHistory: (fileId: number, filePath: string) => void;
}) {
  const [subTab, setSubTab] = useState<'queue' | 'success' | 'failures'>('queue');
  const [localRefresh, setLocalRefresh] = useState(0);
  const [intelligentQueuing, setIntelligentQueuing] = useState(true);
  const [queueSort, setQueueSort] = useState('none');
  const [savingSort, setSavingSort] = useState(false);

  useEffect(() => {
    if (mode !== 'live') return;
    const syncWorkers = () => {
      api.getWorkers('live')
        .then((w) => {
          if (typeof w.intelligent_queuing === 'boolean') {
            setIntelligentQueuing(w.intelligent_queuing);
          }
          if (w.queue_sort) {
            setQueueSort(w.queue_sort);
          }
        })
        .catch(() => {});
    };
    syncWorkers();
    const onWorkersChanged = (ev: Event) => {
      const detail = (ev as CustomEvent<{ intelligent_queuing?: boolean; queue_sort?: string }>).detail;
      if (detail && typeof detail.intelligent_queuing === 'boolean') {
        setIntelligentQueuing(detail.intelligent_queuing);
      }
      if (detail && detail.queue_sort) {
        setQueueSort(detail.queue_sort);
      }
      setLocalRefresh((k) => k + 1);
    };
    window.addEventListener('squisharr:workers-changed', onWorkersChanged);
    return () => window.removeEventListener('squisharr:workers-changed', onWorkersChanged);
  }, [mode, refreshKey]);

  const handleQueueSortChange = async (next: string) => {
    const prev = queueSort;
    setQueueSort(next);
    setSavingSort(true);
    try {
      const res = await api.setQueueSort(next);
      if (res.queue_sort) setQueueSort(res.queue_sort);
      setLocalRefresh((k) => k + 1);
    } catch {
      setQueueSort(prev);
    } finally {
      setSavingSort(false);
    }
  };

  const handleQueueSortFromHeader = async (next: string) => {
    const prevSort = queueSort;
    const prevIQ = intelligentQueuing;
    setQueueSort(next);
    if (prevIQ) setIntelligentQueuing(false);
    setSavingSort(true);
    try {
      if (prevIQ) {
        await api.setIntelligentQueuing(false);
      }
      const res = await api.setQueueSort(next);
      const finalSort = res.queue_sort || next;
      setQueueSort(finalSort);
      window.dispatchEvent(
        new CustomEvent('squisharr:workers-changed', {
          detail: { intelligent_queuing: false, queue_sort: finalSort },
        }),
      );
      setLocalRefresh((k) => k + 1);
    } catch {
      setQueueSort(prevSort);
      setIntelligentQueuing(prevIQ);
    } finally {
      setSavingSort(false);
    }
  };

  const handleRequeueAll = async () => {
    await api.requeueAll(mode === 'test');
    setLocalRefresh((k) => k + 1);
  };

  const handleIgnoreAll = async () => {
    await api.ignoreAll(mode === 'test');
    setLocalRefresh((k) => k + 1);
  };

  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
      <div className="grid grid-cols-1 items-center gap-2 border-b border-neutral-800/80 px-5 py-3 sm:grid-cols-3">
        <div className="flex items-center">
          {mode === 'live' && subTab === 'queue' && (
            <select
              aria-label="Queue sort strategy"
              value={queueSort}
              disabled={intelligentQueuing || savingSort}
              title={
                intelligentQueuing
                  ? 'Disable "Intelligent hardware queuing" to use manual queue sorting'
                  : 'Manual queue sort order'
              }
              onChange={(e) => handleQueueSortChange(e.target.value)}
              className="rounded-lg border border-neutral-800 bg-black px-2.5 py-1.5 text-xs text-neutral-200 focus:border-sky-500 focus:outline-none disabled:cursor-not-allowed disabled:opacity-45"
            >
              <option value="none">No Sort</option>
              <option value="scanned_asc">Oldest (Scanned)</option>
              <option value="scanned_desc">Newest (Scanned)</option>
              <option value="modified_asc">Oldest (Modified)</option>
              <option value="modified_desc">Newest (Modified)</option>
              <option value="size_asc">Smallest</option>
              <option value="size_desc">Largest</option>
              <option value="video_codec_asc">Video Codec A-Z</option>
              <option value="video_codec_desc">Video Codec Z-A</option>
              <option value="audio_codec_asc">Audio Codec A-Z</option>
              <option value="audio_codec_desc">Audio Codec Z-A</option>
              <option value="container_asc">Container A-Z</option>
              <option value="container_desc">Container Z-A</option>
              <option value="filename_asc">Filename A-Z</option>
              <option value="filename_desc">Filename Z-A</option>
              <option value="path_asc">Path A-Z</option>
              <option value="path_desc">Path Z-A</option>
              <option value="bitrate_asc">Bitrate smallest</option>
              <option value="bitrate_desc">Bitrate largest</option>
              <option value="resolution_asc">Resolution smallest</option>
              <option value="resolution_desc">Resolution largest</option>
              <option value="duration_asc">Duration smallest</option>
              <option value="duration_desc">Duration largest</option>
            </select>
          )}
        </div>
        <div className="flex justify-center">
          <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
          {([
            { id: 'queue', label: mode === 'test' ? 'Test Queue' : 'Queue', count: counts?.queue },
            { id: 'success', label: mode === 'test' ? 'Test Success' : 'Success', count: counts?.success },
            { id: 'failures', label: mode === 'test' ? 'Test Failures' : 'Failures', count: counts?.failures },
          ] as const).map(({ id, label, count }) => (
            <button
              key={id}
              onClick={() => setSubTab(id)}
              className={`inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition-colors ${
                subTab === id
                  ? 'bg-sky-500/20 text-sky-300'
                  : 'text-neutral-400 hover:text-neutral-200'
              }`}
            >
              <span>{label}</span>
              {typeof count === 'number' && (
                <span className={`rounded-full px-1.5 py-0.5 font-mono text-[10px] ${
                  count > 0
                    ? id === 'queue'
                      ? 'bg-sky-500/20 text-sky-300'
                      : id === 'success'
                        ? 'bg-emerald-500/20 text-emerald-300'
                        : 'bg-rose-500/20 text-rose-300'
                    : 'bg-neutral-800 text-neutral-400'
                }`}>
                  {count}
                </span>
              )}
            </button>
          ))}
          </div>
        </div>
        <div className="flex items-center justify-end gap-3">
          {subTab === 'success' && (
            <span className="text-xs text-neutral-500">
              {mode === 'test'
                ? 'Written to custom test output directory (originals untouched)'
                : 'Replaced in-place automatically (no staging area)'}
            </span>
          )}
          {subTab === 'failures' && (
            <>
              <button
                onClick={handleIgnoreAll}
                className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-700 bg-neutral-900 px-3 py-1.5 text-xs font-medium text-neutral-300 hover:bg-neutral-800 hover:text-white"
              >
                <EyeOff className="h-3.5 w-3.5" /> Ignore All
              </button>
              <button
                onClick={handleRequeueAll}
                className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
              >
                <RotateCcw className="h-3.5 w-3.5" /> Requeue All
              </button>
            </>
          )}
        </div>
      </div>
      <JobTable
        tab={subTab}
        mode={mode}
        refreshKey={refreshKey + localRefresh}
        queueSort={queueSort}
        onQueueSortFromHeader={mode === 'live' ? handleQueueSortFromHeader : undefined}
        onOpenHistory={onOpenHistory}
      />
    </div>
  );
}
