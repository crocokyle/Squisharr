import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { RotateCcw, EyeOff, History, XCircle, Cpu, Zap, HardDrive, Trash2, ArrowUp, ArrowDown, ArrowUpDown, ArrowUpToLine, HelpCircle, Play, X } from 'lucide-react';
import { api, EnrichedJob, formatBytes, formatDurationSec } from '../api';
import { ViseCompressionBadge, useMaxRatioByLibrary } from './ViseCompressionBadge';
import { TerminalTicker } from './TerminalTicker';
import {
  getBackfillType,
  getWorkerCriteriaBadges,
  isTimeSortedTab,
  queueSortToHeaderSort,
  SORT_KEY_TO_QUEUE_SORT,
  SortKey,
} from '../utils/jobFormat';

interface TableProps {
  tab: 'queue' | 'active' | 'success' | 'failures' | 'complete';
  mode?: 'live' | 'test';
  refreshKey?: number;
  searchQuery?: string;
  selectedIds?: string[];
  onToggleSelect?: (id: string) => void;
  onToggleSelectAll?: (ids: string[]) => void;
  nodeFilter?: string;
  nodeLabels?: Record<string, string>;
  nodeStatusReasons?: Record<string, string>;
  queueSort?: string;
  onQueueSortFromHeader?: (nextSort: string) => void;
  onOpenHistory: (fileId: number, filePath: string) => void;
}

export function JobTable({ tab, mode = 'live', refreshKey = 0, searchQuery = '', selectedIds, onToggleSelect, onToggleSelectAll, nodeFilter = 'all', nodeLabels = {}, nodeStatusReasons = {}, queueSort, onQueueSortFromHeader, onOpenHistory }: TableProps) {
  const [jobs, setJobs] = useState<EnrichedJob[]>([]);
  const maxRatioByLibrary = useMaxRatioByLibrary();
  const [loading, setLoading] = useState(true);
  const [pageIndex, setPageIndex] = useState(0);
  const [sortKey, setSortKey] = useState<SortKey | null>(() =>
    isTimeSortedTab(tab) ? 'time' : tab === 'active' ? 'progress' : null,
  );
  const [sortDir, setSortDir] = useState<'asc' | 'desc'>(() =>
    isTimeSortedTab(tab) || tab === 'active' ? 'desc' : 'asc',
  );
  const [deleteTarget, setDeleteTarget] = useState<EnrichedJob | null>(null);
  const [deleteErr, setDeleteErr] = useState('');
  const [playingFile, setPlayingFile] = useState<{ fileId: number; filePath: string } | null>(null);
  const [streamMode, setStreamMode] = useState<'native' | 'remux' | 'transcode'>('native');
  const [compatLoading, setCompatLoading] = useState(false);
  const [videoErr, setVideoErr] = useState('');
  const [statusTooltipHover, setStatusTooltipHover] = useState(false);
  const [statusTooltipPinned, setStatusTooltipPinned] = useState(false);
  const [statusTooltipPos, setStatusTooltipPos] = useState<{ top: number; left: number } | null>(null);
  const statusBtnRef = useRef<HTMLButtonElement | null>(null);
  const statusPopoverRef = useRef<HTMLDivElement | null>(null);
  const fetchSeqRef = useRef(0);
  const headerRowRef = useRef<HTMLTableRowElement | null>(null);
  const squishThRef = useRef<HTMLTableCellElement | null>(null);
  const [squishColWidth, setSquishColWidth] = useState(64);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const prevTabModeRef = useRef(`${tab}:${mode}:${searchQuery}`);
  const prevTabOnlyRef = useRef(`${tab}:${mode}`);
  const preservedHeightRef = useRef(0);
  const [colWidths, setColWidths] = useState<Record<string, number>>(() => {
    try {
      const raw = localStorage.getItem('squisharr_job_col_widths');
      const parsed = raw ? JSON.parse(raw) : {};
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch {
      return {};
    }
  });

  useEffect(() => {
    if (tab !== 'active') return;
    const el = squishThRef.current;
    if (!el) return;
    const update = () => {
      const w = Math.round(el.getBoundingClientRect().width);
      if (w > 0) setSquishColWidth(w);
    };
    update();
    if (typeof ResizeObserver === 'undefined') return;
    const obs = new ResizeObserver(update);
    obs.observe(el);
    return () => obs.disconnect();
  }, [tab, colWidths]);

  const statusTooltipOpen = statusTooltipHover || statusTooltipPinned;

  const updateStatusTooltipPos = () => {
    const el = statusBtnRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const width = 320;
    const left = Math.max(12, Math.min(rect.left, window.innerWidth - width - 12));
    setStatusTooltipPos({ top: rect.bottom + 8, left });
  };

  useEffect(() => {
    if (!statusTooltipOpen) return;
    updateStatusTooltipPos();
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setStatusTooltipHover(false);
        setStatusTooltipPinned(false);
      }
    };
    const onPointerDown = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        statusBtnRef.current &&
        !statusBtnRef.current.contains(target) &&
        statusPopoverRef.current &&
        !statusPopoverRef.current.contains(target)
      ) {
        setStatusTooltipPinned(false);
        setStatusTooltipHover(false);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    document.addEventListener('mousedown', onPointerDown);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      document.removeEventListener('mousedown', onPointerDown);
    };
  }, [statusTooltipOpen]);
  const pageSize = 50;

  const toggleSort = (key: SortKey) => {
    const nextDir: 'asc' | 'desc' = sortKey === key ? (sortDir === 'asc' ? 'desc' : 'asc') : 'asc';
    setSortKey(key);
    setSortDir(nextDir);
    if (tab === 'queue' && onQueueSortFromHeader) {
      const mapping = SORT_KEY_TO_QUEUE_SORT[key];
      if (mapping) {
        onQueueSortFromHeader(mapping[nextDir]);
      }
    }
  };

  const filteredJobs = useMemo(
    () => (nodeFilter === 'all' ? jobs : jobs.filter((j) => (j.node_id || 'local') === nodeFilter)),
    [jobs, nodeFilter],
  );

  const sortedJobs = useMemo(() => {
    if (!sortKey) return filteredJobs;
    const copy = [...filteredJobs];
    const dir = sortDir === 'asc' ? 1 : -1;
    copy.sort((a, b) => {
      if (tab === 'queue' && (a.priority ?? 0) !== (b.priority ?? 0)) {
        return (b.priority ?? 0) - (a.priority ?? 0);
      }
      switch (sortKey) {
        case 'file':
          return dir * a.file_path.localeCompare(b.file_path);
        case 'library':
          return dir * (a.library_name || '').localeCompare(b.library_name || '');
        case 'codec':
          return dir * (a.video_codec || '').localeCompare(b.video_codec || '');
        case 'resolution':
          return dir * (a.resolution || '').localeCompare(b.resolution || '');
        case 'tasks': {
          const ta = getWorkerCriteriaBadges(a).map((x) => x.label).join(',');
          const tb = getWorkerCriteriaBadges(b).map((x) => x.label).join(',');
          return dir * ta.localeCompare(tb);
        }
        case 'fps':
          return dir * ((a.fps ?? 0) - (b.fps ?? 0));
        case 'progress':
          return dir * ((a.progress_percent ?? 0) - (b.progress_percent ?? 0));
        case 'eta': {
          const ea = a.eta_sec && a.eta_sec > 0 ? a.eta_sec : Number.MAX_SAFE_INTEGER;
          const eb = b.eta_sec && b.eta_sec > 0 ? b.eta_sec : Number.MAX_SAFE_INTEGER;
          return dir * (ea - eb);
        }
        case 'status': {
          const sa = tab === 'active' ? (a.stage || 'Running') : (a.failure_status || a.error_summary || 'Failed');
          const sb = tab === 'active' ? (b.stage || 'Running') : (b.failure_status || b.error_summary || 'Failed');
          return dir * sa.localeCompare(sb);
        }
        case 'bottleneck':
          return dir * (a.bottleneck || '').localeCompare(b.bottleneck || '');
        case 'original':
          return dir * (a.original_size_bytes - b.original_size_bytes);
        case 'output':
          return dir * ((a.output_size_bytes ?? a.original_size_bytes) - (b.output_size_bytes ?? b.original_size_bytes));
        case 'ratio': {
          const sa = a.output_size_bytes && a.original_size_bytes > 0 ? 1 - a.output_size_bytes / a.original_size_bytes : -Number.MAX_SAFE_INTEGER;
          const sb = b.output_size_bytes && b.original_size_bytes > 0 ? 1 - b.output_size_bytes / b.original_size_bytes : -Number.MAX_SAFE_INTEGER;
          return dir * (sa - sb);
        }
        case 'time':
          return dir * (new Date(a.finished_at || a.queued_at).getTime() - new Date(b.finished_at || b.queued_at).getTime());
        default:
          return 0;
      }
    });
    return copy;
  }, [filteredJobs, sortKey, sortDir]);

  const groupByNode = tab === 'active';
  const getNodeLabel = (nodeId?: string) => {
    const key = nodeId || 'local';
    if (key === 'local') return nodeLabels[key] || 'Host (local)';
    return nodeLabels[key] || key;
  };

  const nodeStats = useMemo(() => {
    const map = new Map<string, { totalFps: number; bottleneck: string }>();
    if (!groupByNode) return map;
    for (const job of sortedJobs) {
      const key = job.node_id || 'local';
      const cur = map.get(key) ?? { totalFps: 0, bottleneck: '' };
      if (job.fps && job.fps > 0) {
        cur.totalFps += job.fps;
      }
      if (!cur.bottleneck && job.bottleneck) {
        cur.bottleneck = job.bottleneck;
      }
      map.set(key, cur);
    }
    return map;
  }, [groupByNode, sortedJobs]);

  const displayJobs = useMemo(() => {
    if (!groupByNode) return sortedJobs;
    const groups = new Map<string, EnrichedJob[]>();
    for (const job of sortedJobs) {
      const key = job.node_id || 'local';
      const list = groups.get(key);
      if (list) {
        list.push(job);
      } else {
        groups.set(key, [job]);
      }
    }
    const keys = Array.from(groups.keys()).sort((a, b) => {
      if (a === 'local') return -1;
      if (b === 'local') return 1;
      return getNodeLabel(a).localeCompare(getNodeLabel(b));
    });
    const out: EnrichedJob[] = [];
    for (const k of keys) {
      out.push(...(groups.get(k) ?? []));
    }
    return out;
  }, [groupByNode, sortedJobs, nodeLabels]);

  const load = (showSpinner = false) => {
    const seq = ++fetchSeqRef.current;
    if (showSpinner) setLoading(true);
    api.jobsByTab(tab, mode, searchQuery)
      .then((data) => {
        if (seq === fetchSeqRef.current) setJobs(data);
      })
      .catch(() => {})
      .finally(() => {
        if (showSpinner && seq === fetchSeqRef.current) setLoading(false);
      });
  };

  useEffect(() => {
    const key = `${tab}:${mode}:${searchQuery}`;
    const tabKey = `${tab}:${mode}`;
    const tabChanged = prevTabModeRef.current !== key;
    const switchedTabOrMode = prevTabOnlyRef.current !== tabKey;
    prevTabModeRef.current = key;
    prevTabOnlyRef.current = tabKey;
    if (tabChanged) {
      preservedHeightRef.current = containerRef.current?.offsetHeight ?? 0;
      setPageIndex(0);
    }
    if (switchedTabOrMode) {
      if (isTimeSortedTab(tab)) {
        setSortKey('time');
        setSortDir('desc');
      } else if (tab === 'active') {
        setSortKey('progress');
        setSortDir('desc');
      }
    }
    if (tab === 'queue') {
      const mapped = queueSortToHeaderSort(queueSort);
      if (mapped) {
        setSortKey(mapped.key);
        setSortDir(mapped.dir);
      } else {
        setSortKey(null);
      }
    }
    load(tabChanged || jobs.length === 0);
    const timer = setInterval(() => {
      load(false);
    }, 2000);
    return () => clearInterval(timer);
  }, [tab, mode, refreshKey, searchQuery]);

  useEffect(() => {
    if (tab !== 'queue') return;
    const mapped = queueSortToHeaderSort(queueSort);
    if (mapped) {
      setSortKey(mapped.key);
      setSortDir(mapped.dir);
    } else if (queueSort === 'none') {
      setSortKey(null);
    }
  }, [tab, queueSort]);

  const handleRequeue = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    fetchSeqRef.current++;
    await api.requeueJob(id);
    load(false);
  };

  const handleCancel = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    fetchSeqRef.current++;
    setJobs((prev) => prev.filter((j) => j.id !== id));
    await api.cancelJob(id);
    load(false);
  };

  const handleIgnore = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    fetchSeqRef.current++;
    setJobs((prev) => prev.filter((j) => j.id !== id));
    await api.ignoreJob(id);
    load(false);
  };

  const handleBump = async (e: React.MouseEvent, id: string, reset = false) => {
    e.stopPropagation();
    fetchSeqRef.current++;
    await api.prioritizeJobs([id], reset);
    load(false);
  };

  const totalPages = Math.max(1, Math.ceil(displayJobs.length / pageSize));
  const safePage = Math.min(pageIndex, totalPages - 1);
  const pagedJobs = useMemo(
    () => displayJobs.slice(safePage * pageSize, (safePage + 1) * pageSize),
    [displayJobs, safePage],
  );

  if (loading) {
    return (
      <div
        ref={containerRef}
        style={preservedHeightRef.current ? { minHeight: `${preservedHeightRef.current}px` } : undefined}
        className="p-6 text-sm text-neutral-400"
      >
        Loading...
      </div>
    );
  }
  if (filteredJobs.length === 0) {
    return <div ref={containerRef} className="p-6 text-center text-sm text-neutral-500">No jobs in {tab}.</div>;
  }

  const hasCustomWidths = Object.keys(colWidths).some((k) => k.startsWith(`${tab}:`));

  const resetTabColWidths = () => {
    setColWidths((prev) => {
      const next: Record<string, number> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(`${tab}:`)) next[k] = v;
      }
      try {
        localStorage.setItem('squisharr_job_col_widths', JSON.stringify(next));
      } catch {
        // ignore storage errors
      }
      return next;
    });
  };

  const startResize = (colKey: string, e: React.MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const rowEl = headerRowRef.current;
    const snapshot: Record<string, number> = { ...colWidths };
    if (rowEl) {
      rowEl.querySelectorAll<HTMLTableCellElement>('th[data-col-key]').forEach((th) => {
        const k = th.dataset.colKey;
        if (k && !snapshot[k]) {
          snapshot[k] = Math.round(th.getBoundingClientRect().width);
        }
      });
    }
    const startX = e.clientX;
    const startWidth = snapshot[colKey] ?? 140;
    let latest = snapshot;

    const onMove = (ev: MouseEvent) => {
      const nextWidth = Math.max(64, Math.round(startWidth + (ev.clientX - startX)));
      latest = { ...snapshot, [colKey]: nextWidth };
      setColWidths(latest);
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
      try {
        localStorage.setItem('squisharr_job_col_widths', JSON.stringify(latest));
      } catch {
        // ignore storage errors
      }
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const renderSortHeader = (key: SortKey, label: string, extraClass = '', afterLabel?: React.ReactNode) => {
    const active = sortKey === key;
    const colKey = `${tab}:${key}`;
    const width = colWidths[colKey];
    return (
      <th
        data-col-key={colKey}
        style={width ? { width: `${width}px` } : undefined}
        onClick={() => toggleSort(key)}
        className={`relative cursor-pointer select-none px-4 py-3 transition-colors hover:text-neutral-200 ${extraClass}`}
      >
        <span className="inline-flex items-center gap-1 pr-2">
          {label}
          {active ? (
            sortDir === 'asc' ? <ArrowUp className="h-3 w-3 text-sky-400" /> : <ArrowDown className="h-3 w-3 text-sky-400" />
          ) : (
            <ArrowUpDown className="h-3 w-3 opacity-35" />
          )}
          {afterLabel}
        </span>
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label={`Resize ${label} column`}
          title="Drag to resize · Double-click to reset"
          onMouseDown={(e) => startResize(colKey, e)}
          onClick={(e) => e.stopPropagation()}
          onDoubleClick={(e) => {
            e.stopPropagation();
            resetTabColWidths();
          }}
          className="group/resizer absolute right-0 top-0 bottom-0 z-10 flex w-3 cursor-col-resize select-none items-center justify-center"
        >
          <span className="h-4 w-0.5 rounded-full bg-neutral-700 transition-colors group-hover/resizer:bg-sky-400" />
        </div>
      </th>
    );
  };

  const statusHelpButton = (
    <button
      ref={statusBtnRef}
      type="button"
      aria-label="Job status explanations"
      aria-expanded={statusTooltipOpen}
      onMouseEnter={() => {
        updateStatusTooltipPos();
        setStatusTooltipHover(true);
      }}
      onMouseLeave={() => setStatusTooltipHover(false)}
      onClick={(e) => {
        e.stopPropagation();
        updateStatusTooltipPos();
        setStatusTooltipPinned((p) => !p);
      }}
      className="ml-0.5 inline-flex items-center justify-center rounded-full text-neutral-500 transition-colors hover:text-sky-400 focus:text-sky-400 focus:outline-none"
    >
      <HelpCircle className="h-3.5 w-3.5" />
    </button>
  );

  return (
    <div ref={containerRef} className="overflow-x-auto">
      <table className={`w-full text-left text-sm ${hasCustomWidths ? 'table-fixed' : ''}`}>
        <thead className="border-b border-neutral-800/80 bg-black text-xs uppercase text-neutral-400">
          <tr ref={headerRowRef}>
            {tab === 'queue' && onToggleSelectAll && (
              <th className="w-9 px-3 py-3">
                <input
                  type="checkbox"
                  aria-label="Select all visible queued jobs"
                  checked={pagedJobs.length > 0 && pagedJobs.every((j) => selectedIds?.includes(j.id))}
                  onChange={() => onToggleSelectAll(pagedJobs.map((j) => j.id))}
                  className="h-3.5 w-3.5 rounded border-neutral-700 bg-black accent-sky-500"
                />
              </th>
            )}
            {tab === 'active' && (
              <th
                ref={squishThRef}
                data-col-key="active:compression"
                style={colWidths['active:compression'] ? { width: `${colWidths['active:compression']}px` } : undefined}
                title="Live space squished"
                className="relative w-16 px-2.5 py-3 text-left whitespace-nowrap"
              >
                Squish
              </th>
            )}
            {tab === 'success' && renderSortHeader('ratio', 'Squish', 'w-16 px-2.5 whitespace-nowrap')}
            {renderSortHeader('file', 'File', tab === 'active' ? 'px-3 max-w-[220px]' : '')}
            {tab === 'queue' && renderSortHeader('library', 'Library')}
            {tab !== 'active' && renderSortHeader('codec', 'Codec')}
            {tab !== 'active' && renderSortHeader('resolution', 'Resolution')}
            {renderSortHeader('tasks', 'Tasks', tab === 'active' ? 'px-3' : '')}
            {tab === 'active' && renderSortHeader('status', 'Status', 'w-px whitespace-nowrap px-3', statusHelpButton)}
            {tab === 'active' && renderSortHeader('fps', 'FPS', 'w-px whitespace-nowrap px-2.5')}
            {tab === 'active' && renderSortHeader('eta', 'ETA', 'w-px whitespace-nowrap px-2.5')}
            {tab === 'failures' && renderSortHeader('status', 'Status', '', statusHelpButton)}
            {renderSortHeader(tab === 'complete' ? 'output' : 'original', tab === 'success' ? 'Original' : 'Size', tab === 'active' ? 'w-px whitespace-nowrap px-2.5' : '')}
            {tab === 'active' && renderSortHeader('progress', 'Done', 'w-px whitespace-nowrap px-2.5')}
            {tab === 'success' && renderSortHeader('output', 'After')}
            {(tab === 'success' || tab === 'failures' || tab === 'complete') && renderSortHeader('time', 'Time')}
            <th
              data-col-key={`${tab}:actions`}
              style={colWidths[`${tab}:actions`] ? { width: `${colWidths[`${tab}:actions`]}px` } : undefined}
              className="relative px-4 py-3 text-right"
            >
              Actions
            </th>
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-800/60">
          {pagedJobs.map((job, idx) => {
            const nodeKey = job.node_id || 'local';
            const prevNodeKey = idx > 0 ? pagedJobs[idx - 1].node_id || 'local' : null;
            const showNodeGroupRow = groupByNode && nodeKey !== prevNodeKey;
            const stLower = (job.stage || '').toLowerCase();
            const isIOStage =
              tab === 'active' &&
              (stLower.includes('copy') ||
                stLower.includes('move') ||
                stLower.includes('waiting for i/o') ||
                stLower.includes('queued for server') ||
                stLower.includes('sending') ||
                stLower.includes('verifying') ||
                stLower.includes('health check'));
            const effectiveWorkerType = isIOStage ? 'io' : job.worker_type;

            const workerBorderClass =
              tab === 'active'
                ? effectiveWorkerType === 'gpu'
                  ? 'border-l-2 border-l-emerald-500'
                  : effectiveWorkerType === 'cpu'
                    ? 'border-l-2 border-l-amber-500'
                    : 'border-l-2 border-l-sky-500'
                : '';

            const workerRowClass =
              tab === 'active'
                ? effectiveWorkerType === 'gpu'
                  ? 'bg-emerald-500/[0.015] hover:bg-emerald-500/[0.05]'
                  : effectiveWorkerType === 'cpu'
                    ? 'bg-amber-500/[0.015] hover:bg-amber-500/[0.05]'
                    : 'bg-sky-500/[0.015] hover:bg-sky-500/[0.05]'
                : 'hover:bg-neutral-900/60';

            const rowPct = Math.min(100, Math.max(0, job.progress_percent ?? 0));
            const rowFillRgba =
              effectiveWorkerType === 'gpu'
                ? 'rgba(16, 185, 129, 0.16)'
                : effectiveWorkerType === 'cpu'
                  ? 'rgba(245, 158, 11, 0.16)'
                  : 'rgba(14, 165, 233, 0.16)';
            const activeRowStyle =
              tab === 'active'
                ? {
                    backgroundImage: `linear-gradient(to right, transparent ${squishColWidth}px, ${rowFillRgba} ${squishColWidth}px, ${rowFillRgba} calc(${squishColWidth}px + (100% - ${squishColWidth}px) * ${rowPct} / 100), transparent calc(${squishColWidth}px + (100% - ${squishColWidth}px) * ${rowPct} / 100))`,
                  }
                : undefined;
            const isTranscoding =
              tab === 'active' &&
              (stLower === '' ||
                stLower.includes('transcod') ||
                stLower.includes('encoding') ||
                (typeof job.compression_ratio === 'number' && job.compression_ratio > 0));

            return (
            <Fragment key={job.id}>
              {showNodeGroupRow && (() => {
                const ns = nodeStats.get(nodeKey);
                const bn = ns?.bottleneck || '';
                const totalFps = ns?.totalFps ?? 0;
                return (
                  <tr className="border-y border-neutral-800/80 bg-neutral-900/90">
                    <td colSpan={4} className="px-2.5 py-1">
                      <TerminalTicker
                        text={nodeStatusReasons[nodeKey] || 'Running'}
                        prefix={`${getNodeLabel(nodeKey)}>`}
                        testId={`node-status-ticker-${nodeKey}`}
                        className="max-w-full border-0 bg-transparent px-0 py-0 text-[11px] font-normal"
                      />
                    </td>
                    <td className="px-2.5 py-1 font-mono text-[11px] font-semibold text-neutral-200 whitespace-nowrap">
                      {totalFps > 0 ? Math.round(totalFps) : '—'}
                    </td>
                    <td colSpan={4} className="px-4 py-1 text-right whitespace-nowrap">
                      {bn === 'gpu' ? (
                        <span title="GPU / Encoder bottleneck" aria-label="GPU bottleneck" className="inline-flex items-center gap-1 rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] font-medium text-emerald-300">
                          <Zap className="h-3 w-3" /> GPU Bottleneck
                        </span>
                      ) : bn === 'cpu' ? (
                        <span title="CPU bottleneck" aria-label="CPU bottleneck" className="inline-flex items-center gap-1 rounded border border-amber-500/30 bg-amber-500/10 px-1.5 py-0.5 text-[10px] font-medium text-amber-300">
                          <Cpu className="h-3 w-3" /> CPU Bottleneck
                        </span>
                      ) : bn === 'io' ? (
                        <span title="I/O bottleneck" aria-label="I/O bottleneck" className="inline-flex items-center gap-1 rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium text-sky-300">
                          <HardDrive className="h-3 w-3" /> I/O Bottleneck
                        </span>
                      ) : null}
                    </td>
                  </tr>
                );
              })()}
              <tr
                onClick={() => onOpenHistory(job.file_id, job.file_path)}
                style={activeRowStyle}
                className={`cursor-pointer transition-colors ${workerRowClass}`}
              >
              {tab === 'queue' && onToggleSelect && (
                <td className="w-9 px-3 py-3" onClick={(e) => e.stopPropagation()}>
                  <input
                    type="checkbox"
                    aria-label={`Select ${job.file_path}`}
                    checked={Boolean(selectedIds?.includes(job.id))}
                    onChange={() => onToggleSelect(job.id)}
                    className="h-3.5 w-3.5 rounded border-neutral-700 bg-black accent-sky-500"
                  />
                </td>
              )}
              {tab === 'active' && (
                <td className="w-16 bg-black px-2.5 py-1.5 font-mono text-xs whitespace-nowrap">
                  {isTranscoding ? (
                    <ViseCompressionBadge ratio={job.compression_ratio} maxRatio={maxRatioByLibrary[job.library_id]} pill={false} />
                  ) : (
                    <span className="text-xs text-neutral-600">—</span>
                  )}
                </td>
              )}
              {tab === 'success' && (() => {
                const hasSizes = Boolean(job.output_size_bytes && job.original_size_bytes > 0);
                const r = hasSizes ? job.output_size_bytes! / job.original_size_bytes : 1;
                return (
                  <td className="w-16 px-2.5 py-3 font-mono whitespace-nowrap">
                    {hasSizes ? (
                      <ViseCompressionBadge ratio={r} maxRatio={maxRatioByLibrary[job.library_id]} pill={false} />
                    ) : (
                      <span className="text-neutral-500">—</span>
                    )}
                  </td>
                );
              })()}
              <td className={`${hasCustomWidths ? 'overflow-hidden' : tab === 'active' ? 'max-w-[220px]' : 'max-w-xs'} ${tab === 'active' ? 'px-3 py-1.5' : 'px-4 py-3'} ${workerBorderClass} font-medium text-neutral-200`} title={job.file_path}>
                <div className="flex items-center gap-2 min-w-0">
                  {tab === 'queue' && job.worker_type === 'gpu' && (
                    <span title="GPU job" className="shrink-0 text-emerald-400">
                      <Zap className="h-3.5 w-3.5" />
                    </span>
                  )}
                  {tab === 'queue' && job.worker_type === 'cpu' && (
                    <span title="CPU job" className="shrink-0 text-amber-400">
                      <Cpu className="h-3.5 w-3.5" />
                    </span>
                  )}
                  {tab === 'queue' && job.worker_type === 'io' && (
                    <span title="I/O job" className="shrink-0 text-sky-400">
                      <HardDrive className="h-3.5 w-3.5" />
                    </span>
                  )}
                  {tab !== 'queue' && getBackfillType(job) === 'cpu' && (
                    <span title="CPU Backfill: GPU task running on an idle CPU worker" className="shrink-0 text-amber-400">
                      <Cpu className="h-3.5 w-3.5" />
                    </span>
                  )}
                  {tab !== 'queue' && getBackfillType(job) === 'gpu' && (
                    <span title="GPU Backfill: CPU task running on an idle GPU worker" className="shrink-0 text-emerald-400">
                      <Zap className="h-3.5 w-3.5" />
                    </span>
                  )}
                  <span className="truncate">
                    {job.file_path.split(/[\\/]/).pop() || job.file_path}
                  </span>
                  {tab === 'queue' && (job.priority ?? 0) > 0 && (
                    <button
                      type="button"
                      onClick={(e) => handleBump(e, job.id, true)}
                      title="Prioritized (click to reset priority)"
                      className="shrink-0 rounded border border-sky-500/40 bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-medium text-sky-300 hover:bg-sky-500/25"
                    >
                      Priority
                    </button>
                  )}
                </div>
              </td>
              {tab === 'queue' && (
                <td className="px-4 py-3 text-xs text-neutral-300 whitespace-nowrap">
                  {job.library_name || '—'}
                </td>
              )}
              {tab !== 'active' && (
                <>
                  <td className="px-4 py-3 font-mono text-xs text-neutral-300 whitespace-nowrap">
                    {job.video_codec ? job.video_codec.toUpperCase() : '—'}
                  </td>
                  <td className="px-4 py-3 font-mono text-xs text-neutral-300 whitespace-nowrap">
                    {job.resolution || '—'}
                  </td>
                </>
              )}
              <td className={`${tab === 'active' ? 'min-w-[260px] px-3 py-1.5' : 'min-w-[160px] px-4 py-3'} text-xs`}>
                <div className="flex flex-wrap items-center gap-1.5">
                  {getWorkerCriteriaBadges(job).map((badge, idx) => {
                    const toneClass =
                      badge.tone === 'gpu'
                        ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                        : badge.tone === 'cpu'
                          ? 'border-amber-500/30 bg-amber-500/10 text-amber-300'
                          : 'border-sky-500/30 bg-sky-500/10 text-sky-300';
                    return (
                      <span
                        key={`${badge.label}-${idx}`}
                        title={badge.title}
                        className={`inline-block rounded-md border px-1.5 py-0.5 font-sans text-[11px] font-medium ${toneClass}`}
                      >
                        {badge.label}
                      </span>
                    );
                  })}
                  {getWorkerCriteriaBadges(job).length === 0 && (
                    job.id.startsWith('file-') ? (
                      <span className="inline-block rounded-md border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-sans text-[11px] font-medium text-emerald-300">
                        Compliant
                      </span>
                    ) : (
                      <span className="text-neutral-500">—</span>
                    )
                  )}
                </div>
              </td>
              {tab === 'active' && (
                <td className="w-px px-3 py-1.5 text-xs text-neutral-300 whitespace-nowrap">
                  {job.stage || 'Running'}
                </td>
              )}
              {tab === 'active' && (
                <td className="w-px px-2.5 py-1.5 font-mono text-xs text-neutral-300 whitespace-nowrap">
                  {job.fps && job.fps > 0 ? Math.round(job.fps) : '—'}
                </td>
              )}
              {tab === 'active' && (
                <td className="w-px px-2.5 py-1.5 font-mono text-xs text-neutral-300 whitespace-nowrap">
                  {job.eta_sec && job.eta_sec > 0 ? formatDurationSec(job.eta_sec) : '—'}
                </td>
              )}
              {tab === 'failures' && (
                <td className="px-4 py-3 text-xs text-rose-300">
                  {job.failure_status || job.error_summary || 'Failed'}
                </td>
              )}
              <td className={`${tab === 'active' ? 'w-px px-2.5 py-1.5 text-xs whitespace-nowrap' : 'px-4 py-3'} text-neutral-300`}>
                {formatBytes(tab === 'complete' ? (job.output_size_bytes ?? job.original_size_bytes) : job.original_size_bytes)}
              </td>
              {tab === 'active' && (
                <td className="w-px px-2.5 py-1.5 font-mono text-xs whitespace-nowrap">
                  <span className="font-semibold text-neutral-100">{rowPct.toFixed(1)}%</span>
                </td>
              )}
              {tab === 'success' && (
                <td className={`px-4 py-3 ${
                  job.output_size_bytes && job.output_size_bytes > job.original_size_bytes
                    ? 'text-amber-400'
                    : job.output_size_bytes
                      ? 'text-emerald-400'
                      : 'text-neutral-500'
                }`}>
                  {job.output_size_bytes ? formatBytes(job.output_size_bytes) : '—'}
                </td>
              )}
              {(tab === 'success' || tab === 'failures' || tab === 'complete') && (
                <td className="whitespace-nowrap px-4 py-3 text-xs text-neutral-400">
                  {new Date(job.finished_at || job.queued_at).toLocaleString()}
                </td>
              )}
              <td className={`px-4 ${tab === 'active' ? 'py-1.5' : 'py-3'} text-right`}>
                <div className="inline-flex items-center gap-2">
                  {tab === 'queue' && (
                    <button
                      onClick={(e) => handleBump(e, job.id, false)}
                      title="Bump to top of queue"
                      aria-label="Bump to top of queue"
                      className="inline-flex items-center rounded-md bg-sky-500/15 p-1.5 text-sky-300 hover:bg-sky-500/25"
                    >
                      <ArrowUpToLine className="h-3.5 w-3.5" />
                    </button>
                  )}
                  {tab === 'failures' && (
                    <>
                      <button
                        onClick={(e) => handleRequeue(e, job.id)}
                        title="Requeue"
                        aria-label="Requeue"
                        className="inline-flex items-center rounded-md bg-sky-500/15 p-1.5 text-sky-300 hover:bg-sky-500/25"
                      >
                        <RotateCcw className="h-3.5 w-3.5" />
                      </button>
                      <button
                        onClick={(e) => handleIgnore(e, job.id)}
                        title="Ignore"
                        aria-label="Ignore"
                        className="inline-flex items-center rounded-md bg-neutral-800 p-1.5 text-neutral-300 hover:bg-neutral-700"
                      >
                        <EyeOff className="h-3.5 w-3.5" />
                      </button>
                    </>
                  )}
                  {(tab === 'queue' || tab === 'success' || tab === 'complete') && (
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        setVideoErr('');
                        setStreamMode('native');
                        setCompatLoading(false);
                        setPlayingFile({ fileId: job.file_id, filePath: job.file_path });
                      }}
                      className="inline-flex items-center rounded-md bg-sky-500/15 p-1.5 text-sky-300 hover:bg-sky-500/25"
                      title="Play Video"
                      aria-label="Play Video"
                    >
                      <Play className="h-3.5 w-3.5" />
                    </button>
                  )}
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      onOpenHistory(job.file_id, job.file_path);
                    }}
                    className="inline-flex items-center rounded-md bg-neutral-800/80 p-1.5 text-neutral-300 hover:bg-neutral-700"
                    title="View Per-File Job History"
                    aria-label="View Per-File Job History"
                  >
                    <History className="h-3.5 w-3.5" />
                  </button>
                  {tab === 'active' && (
                    <button
                      onClick={(e) => handleCancel(e, job.id)}
                      className="inline-flex items-center rounded-md bg-rose-500/15 p-1.5 text-rose-300 hover:bg-rose-500/25"
                      title="Cancel"
                      aria-label="Cancel"
                    >
                      <XCircle className="h-3.5 w-3.5" />
                    </button>
                  )}
                  {tab === 'failures' && mode !== 'test' && (
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        setDeleteErr('');
                        setDeleteTarget(job);
                      }}
                      title="Delete source file"
                      aria-label="Delete source file"
                      className="inline-flex items-center rounded-md bg-rose-500/15 p-1.5 text-rose-300 hover:bg-rose-500/25"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </td>
            </tr>
            </Fragment>
            );
          })}
        </tbody>
      </table>
      {totalPages > 1 && (
        <div className="flex items-center justify-between border-t border-neutral-800/80 px-4 py-2.5 text-xs text-neutral-400">
          <span>
            Showing {safePage * pageSize + 1}–{Math.min((safePage + 1) * pageSize, sortedJobs.length)} of {sortedJobs.length}
          </span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={safePage === 0}
              onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
              className="rounded-md border border-neutral-800 bg-black px-2.5 py-1 text-neutral-300 hover:bg-neutral-900 disabled:opacity-40"
            >
              Prev
            </button>
            <span>
              Page {safePage + 1} / {totalPages}
            </span>
            <button
              type="button"
              disabled={safePage >= totalPages - 1}
              onClick={() => setPageIndex((p) => Math.min(totalPages - 1, p + 1))}
              className="rounded-md border border-neutral-800 bg-black px-2.5 py-1 text-neutral-300 hover:bg-neutral-900 disabled:opacity-40"
            >
              Next
            </button>
          </div>
        </div>
      )}
      {statusTooltipOpen && statusTooltipPos && (
        <div
          ref={statusPopoverRef}
          role="tooltip"
          onMouseEnter={() => setStatusTooltipHover(true)}
          onMouseLeave={() => setStatusTooltipHover(false)}
          style={{ top: statusTooltipPos.top, left: statusTooltipPos.left }}
          className="fixed z-50 w-80 rounded-xl border border-neutral-800 bg-neutral-950/95 p-3.5 text-xs normal-case font-normal leading-relaxed text-neutral-300 shadow-2xl ring-1 ring-white/5 backdrop-blur-sm"
        >
          <div className="mb-2 font-semibold text-white">
            {tab === 'failures' ? 'Failure Statuses' : 'Job Stages'}
          </div>
          {tab === 'failures' ? (
            <ul className="space-y-1.5 text-[11px] text-neutral-300">
              <li><span className="font-medium text-amber-300">Rejected (size guardrail):</span> Transcode finished, but the output exceeded the profile&apos;s max size ratio, so your original was kept.</li>
              <li><span className="font-medium text-rose-300">Probe / Verification failed:</span> FFprobe could not verify the output streams or duration.</li>
              <li><span className="font-medium text-rose-300">FFmpeg error:</span> Encoding failed mid-job (open the row or Log to see details).</li>
              <li><span className="font-medium text-neutral-200">Interrupted / Cancelled:</span> Stopped by a server restart, node disconnect, or manual cancel.</li>
            </ul>
          ) : (
            <ul className="space-y-1.5 text-[11px] text-neutral-300">
              <li><span className="font-medium text-sky-300">Copy to cache:</span> Copying the source file into local cache before encoding.</li>
              <li><span className="font-medium text-sky-300">Sending to node:</span> Streaming the source file to a remote worker node.</li>
              <li><span className="font-medium text-emerald-300">Transcoding / Running:</span> FFmpeg is actively encoding the media.</li>
              <li><span className="font-medium text-sky-300">Waiting for I/O:</span> Encode finished; queued behind this node&apos;s upload worker.</li>
              <li><span className="font-medium text-sky-300">Sending to server:</span> Remote node is uploading the finished encode back to the server.</li>
              <li><span className="font-medium text-sky-300">Health check (output):</span> Running a thorough FFmpeg decode check on the finished output.</li>
              <li><span className="font-medium text-sky-300">Queued for server:</span> Uploaded; queued behind the server&apos;s dedicated delivery worker.</li>
              <li><span className="font-medium text-sky-300">Verifying output (ffprobe):</span> Server is checking streams, duration, and size guardrails with FFprobe.</li>
              <li><span className="font-medium text-sky-300">Move to library:</span> Server is delivering the verified file to your library and replacing the original.</li>
            </ul>
          )}
        </div>
      )}

      {deleteTarget && (
        <div
          onClick={(e) => {
            if (e.target === e.currentTarget) setDeleteTarget(null);
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4"
          role="dialog"
          aria-modal="true"
          aria-label="Delete Source File"
        >
          <div className="w-full max-w-md space-y-4 rounded-xl border border-rose-500/30 bg-neutral-950 p-5 shadow-2xl">
            <h3 className="text-sm font-semibold text-rose-300">Permanently Delete Source File?</h3>
            <p className="text-xs text-neutral-300">
              This will permanently delete the original media file from disk and remove its job history. This action cannot be undone.
            </p>
            <div className="rounded-lg border border-neutral-800 bg-black px-3 py-2 font-mono text-xs text-neutral-200 break-all">
              {deleteTarget.file_path}
            </div>
            {deleteErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{deleteErr}</p>}
            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                onClick={() => setDeleteTarget(null)}
                className="rounded-lg bg-neutral-800 px-3 py-2 text-xs text-neutral-300 hover:bg-neutral-700"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={async () => {
                  try {
                    fetchSeqRef.current++;
                    await api.deleteJobSource(deleteTarget.id);
                    setJobs((prev) => prev.filter((j) => j.id !== deleteTarget.id));
                    setDeleteTarget(null);
                    load(false);
                  } catch (err) {
                    setDeleteErr(err instanceof Error ? err.message : 'Failed to delete source file');
                  }
                }}
                className="rounded-lg bg-rose-600 px-4 py-2 text-xs font-semibold text-white hover:bg-rose-500"
              >
                Delete File
              </button>
            </div>
          </div>
        </div>
      )}

      {playingFile && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/85 p-4 backdrop-blur-sm"
          role="dialog"
          aria-modal="true"
          aria-label="Video Player"
          onClick={() => setPlayingFile(null)}
        >
          <div
            className="w-full max-w-4xl rounded-xl border border-neutral-800 bg-neutral-950 p-4 shadow-2xl space-y-3"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <h3 className="truncate text-sm font-semibold text-white">
                  {playingFile.filePath.split(/[/\\]/).pop() || playingFile.filePath}
                </h3>
                <p className="truncate font-mono text-[11px] text-neutral-500">{playingFile.filePath}</p>
              </div>
              <button
                type="button"
                onClick={() => setPlayingFile(null)}
                aria-label="Close Video Player"
                className="rounded-lg p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            {videoErr ? (
              <div className="rounded-lg border border-rose-500/30 bg-rose-500/10 p-4 text-xs text-rose-300">
                {videoErr}
              </div>
            ) : (
              <div className="space-y-2">
                {compatLoading && (
                  <div className="rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-xs text-sky-300">
                    {streamMode === 'remux'
                      ? 'Remuxing video to browser-compatible MP4 (no re-encode)...'
                      : 'Transcoding to browser-compatible H.264 MP4...'}
                  </div>
                )}
                <video
                  key={`${playingFile.fileId}-${streamMode}`}
                  src={
                    streamMode === 'native'
                      ? `/api/files/${playingFile.fileId}/stream`
                      : streamMode === 'remux'
                        ? `/api/files/${playingFile.fileId}/stream?compat=1&hevc=1`
                        : `/api/files/${playingFile.fileId}/stream?compat=1`
                  }
                  controls
                  autoPlay
                  playsInline
                  onCanPlay={() => setCompatLoading(false)}
                  onError={() => {
                    if (streamMode === 'native') {
                      const v = document.createElement('video');
                      const canHevc =
                        v.canPlayType('video/mp4; codecs="hvc1.1.6.L93.B0"') !== '' ||
                        v.canPlayType('video/mp4; codecs="hev1.1.6.L93.B0"') !== '';
                      setStreamMode(canHevc ? 'remux' : 'transcode');
                      setCompatLoading(true);
                      return;
                    }
                    if (streamMode === 'remux') {
                      setStreamMode('transcode');
                      setCompatLoading(true);
                      return;
                    }
                    setCompatLoading(false);
                    setVideoErr(
                      'Browser could not play this file natively (it may use an unsupported container or audio/video codec, or the file may no longer exist on disk).',
                    );
                  }}
                  className="max-h-[75vh] w-full rounded-lg bg-black"
                />
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
