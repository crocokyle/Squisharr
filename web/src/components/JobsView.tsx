import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { RotateCcw, EyeOff, History, XCircle, Cpu, Zap, HardDrive, Trash2, ArrowUp, ArrowDown, ArrowUpDown, HelpCircle } from 'lucide-react';
import { api, EnrichedJob, formatBytes, formatDurationSec, JobStatusCounts, RemoteNode } from '../api';

interface TableProps {
  tab: 'queue' | 'active' | 'success' | 'failures';
  mode?: 'live' | 'test';
  refreshKey?: number;
  nodeFilter?: string;
  nodeLabels?: Record<string, string>;
  queueSort?: string;
  onQueueSortFromHeader?: (nextSort: string) => void;
  onOpenHistory: (fileId: number, filePath: string) => void;
}

interface TaskDiffItem {
  type: 'video_transcode' | 'audio_filter' | 'subtitle_filter' | 'container_remux';
  target_codec?: string;
  target_height?: number;
  tonemap_sdr?: boolean;
  preserve_hdr10?: boolean;
  max_channels?: number;
  target_format?: string;
  strip_all?: boolean;
}

function getBackfillType(job: EnrichedJob): 'cpu' | 'gpu' | null {
  let tasks: TaskDiffItem[] = [];
  try {
    const parsed = JSON.parse(job.task_diff_json || '[]');
    if (Array.isArray(parsed)) tasks = parsed;
  } catch {
    return null;
  }
  const hasVideo = tasks.some((t) => t.type === 'video_transcode');
  if (hasVideo && job.worker_type === 'cpu') return 'cpu';
  if (!hasVideo && job.worker_type === 'gpu') return 'gpu';
  return null;
}

function getWorkerCriteriaBadges(job: EnrichedJob): { label: string; title: string; tone: 'gpu' | 'cpu' | 'io' }[] {
  const badges: { label: string; title: string; tone: 'gpu' | 'cpu' | 'io' }[] = [];
  let tasks: TaskDiffItem[] = [];
  try {
    const parsed = JSON.parse(job.task_diff_json || '[]');
    if (Array.isArray(parsed)) tasks = parsed;
  } catch {
    return badges;
  }

  for (const t of tasks) {
    if (t.type === 'video_transcode') {
      if (t.target_codec) {
        badges.push({
          label: 'video codec',
          title: `Target Video: ${t.target_codec.toUpperCase()} (GPU video transcode)`,
          tone: 'gpu',
        });
      }
      if (t.target_height && t.target_height > 0) {
        badges.push({
          label: 'resolution',
          title: `Scale video to ${t.target_height}p (GPU video transcode)`,
          tone: 'gpu',
        });
      }
      if (t.tonemap_sdr) {
        badges.push({
          label: 'hdr → sdr',
          title: 'HDR/Dolby Vision tonemapping to SDR required',
          tone: 'gpu',
        });
      } else if (t.preserve_hdr10) {
        badges.push({
          label: 'hdr10',
          title: 'Preserving HDR10 metadata during video transcode',
          tone: 'gpu',
        });
      }
    } else if (t.type === 'audio_filter') {
      const codecReencode = t.target_codec && t.target_codec !== 'copy' && t.target_codec !== 'ignore';
      const chReencode = Boolean(t.max_channels && t.max_channels > 0);
      if (codecReencode || chReencode) {
        if (codecReencode) {
          badges.push({
            label: 'audio codec',
            title: `Target Audio: ${t.target_codec!.toUpperCase()} (CPU task if no video transcode)`,
            tone: 'cpu',
          });
        }
        if (chReencode) {
          badges.push({
            label: 'audio channels',
            title: `Max ${t.max_channels}ch audio downmix`,
            tone: 'cpu',
          });
        }
      } else {
        badges.push({
          label: 'audio language',
          title: 'Filtering audio tracks by language (I/O stream copy)',
          tone: 'io',
        });
      }
    } else if (t.type === 'subtitle_filter') {
      if (t.strip_all) {
        badges.push({
          label: 'strip subtitles',
          title: 'Removing all subtitle tracks (I/O stream copy)',
          tone: 'io',
        });
      } else {
        badges.push({
          label: 'subtitle language',
          title: 'Filtering subtitle tracks by language (I/O stream copy)',
          tone: 'io',
        });
        if (t.target_format && t.target_format !== 'copy') {
          badges.push({
            label: 'subtitle format',
            title: `Subtitle Format: ${t.target_format.toUpperCase()}`,
            tone: 'io',
          });
        }
      }
    } else if (t.type === 'container_remux') {
      badges.push({
        label: 'container',
        title: `Target Container: ${(t.target_format || 'remux').toUpperCase()} (I/O stream copy)`,
        tone: 'io',
      });
    }
  }

  return badges;
}

type SortKey = 'file' | 'library' | 'codec' | 'resolution' | 'tasks' | 'fps' | 'progress' | 'eta' | 'status' | 'bottleneck' | 'original' | 'output' | 'ratio' | 'time';

const SORT_KEY_TO_QUEUE_SORT: Partial<Record<SortKey, { asc: string; desc: string }>> = {
  file: { asc: 'filename_asc', desc: 'filename_desc' },
  codec: { asc: 'video_codec_asc', desc: 'video_codec_desc' },
  resolution: { asc: 'resolution_asc', desc: 'resolution_desc' },
  original: { asc: 'size_asc', desc: 'size_desc' },
};

function queueSortToHeaderSort(qs?: string): { key: SortKey; dir: 'asc' | 'desc' } | null {
  switch (qs) {
    case 'filename_asc':
      return { key: 'file', dir: 'asc' };
    case 'filename_desc':
      return { key: 'file', dir: 'desc' };
    case 'video_codec_asc':
      return { key: 'codec', dir: 'asc' };
    case 'video_codec_desc':
      return { key: 'codec', dir: 'desc' };
    case 'resolution_asc':
      return { key: 'resolution', dir: 'asc' };
    case 'resolution_desc':
      return { key: 'resolution', dir: 'desc' };
    case 'size_asc':
      return { key: 'original', dir: 'asc' };
    case 'size_desc':
      return { key: 'original', dir: 'desc' };
    default:
      return null;
  }
}

function JobTable({ tab, mode = 'live', refreshKey = 0, nodeFilter = 'all', nodeLabels = {}, queueSort, onQueueSortFromHeader, onOpenHistory }: TableProps) {
  const [jobs, setJobs] = useState<EnrichedJob[]>([]);
  const [loading, setLoading] = useState(true);
  const [pageIndex, setPageIndex] = useState(0);
  const [sortKey, setSortKey] = useState<SortKey | null>(null);
  const [sortDir, setSortDir] = useState<'asc' | 'desc'>('asc');
  const [deleteTarget, setDeleteTarget] = useState<EnrichedJob | null>(null);
  const [deleteErr, setDeleteErr] = useState('');
  const [statusTooltipHover, setStatusTooltipHover] = useState(false);
  const [statusTooltipPinned, setStatusTooltipPinned] = useState(false);
  const [statusTooltipPos, setStatusTooltipPos] = useState<{ top: number; left: number } | null>(null);
  const statusBtnRef = useRef<HTMLButtonElement | null>(null);
  const statusPopoverRef = useRef<HTMLDivElement | null>(null);
  const fetchSeqRef = useRef(0);
  const headerRowRef = useRef<HTMLTableRowElement | null>(null);
  const [colWidths, setColWidths] = useState<Record<string, number>>(() => {
    try {
      const raw = localStorage.getItem('squisharr_job_col_widths');
      const parsed = raw ? JSON.parse(raw) : {};
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch {
      return {};
    }
  });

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
          return dir * ((a.output_size_bytes ?? 0) - (b.output_size_bytes ?? 0));
        case 'ratio': {
          const ra = a.output_size_bytes && a.original_size_bytes > 0 ? a.output_size_bytes / a.original_size_bytes : Number.MAX_SAFE_INTEGER;
          const rb = b.output_size_bytes && b.original_size_bytes > 0 ? b.output_size_bytes / b.original_size_bytes : Number.MAX_SAFE_INTEGER;
          return dir * (ra - rb);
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
    api.jobsByTab(tab, mode)
      .then((data) => {
        if (seq === fetchSeqRef.current) setJobs(data);
      })
      .catch(() => {})
      .finally(() => {
        if (showSpinner && seq === fetchSeqRef.current) setLoading(false);
      });
  };

  useEffect(() => {
    setPageIndex(0);
    if (tab === 'queue') {
      const mapped = queueSortToHeaderSort(queueSort);
      if (mapped) {
        setSortKey(mapped.key);
        setSortDir(mapped.dir);
      } else {
        setSortKey(null);
      }
    }
    load(true);
    const timer = setInterval(() => {
      load(false);
    }, 2000);
    return () => clearInterval(timer);
  }, [tab, mode, refreshKey]);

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

  const totalPages = Math.max(1, Math.ceil(displayJobs.length / pageSize));
  const safePage = Math.min(pageIndex, totalPages - 1);
  const pagedJobs = useMemo(
    () => displayJobs.slice(safePage * pageSize, (safePage + 1) * pageSize),
    [displayJobs, safePage],
  );

  if (loading) {
    return <div className="p-6 text-sm text-neutral-400">Loading...</div>;
  }
  if (filteredJobs.length === 0) {
    return <div className="p-6 text-center text-sm text-neutral-500">No jobs in {tab}.</div>;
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
    <div className="overflow-x-auto">
      <table className={`w-full text-left text-sm ${hasCustomWidths ? 'table-fixed' : ''}`}>
        <thead className="border-b border-neutral-800/80 bg-black text-xs uppercase text-neutral-400">
          <tr ref={headerRowRef}>
            {renderSortHeader('file', 'File')}
            {tab === 'queue' && renderSortHeader('library', 'Library')}
            {tab !== 'active' && renderSortHeader('codec', 'Codec')}
            {tab !== 'active' && renderSortHeader('resolution', 'Resolution')}
            {renderSortHeader('tasks', 'Tasks')}
            {tab === 'active' && renderSortHeader('status', 'Status', '', statusHelpButton)}
            {tab === 'active' && renderSortHeader('fps', 'FPS')}
            {tab === 'active' && renderSortHeader('progress', 'Progress')}
            {tab === 'active' && renderSortHeader('eta', 'ETA')}
            {tab === 'failures' && renderSortHeader('status', 'Status', '', statusHelpButton)}
            {renderSortHeader('original', tab === 'queue' || tab === 'active' ? 'Size' : 'Original')}
            {(tab === 'success' || tab === 'failures') && renderSortHeader('output', 'After')}
            {tab === 'success' && renderSortHeader('ratio', 'Ratio')}
            {(tab === 'success' || tab === 'failures') && renderSortHeader('time', 'Time')}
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
                stLower.includes('sending') ||
                stLower.includes('verifying') ||
                stLower.includes('health check'));
            const effectiveWorkerType = isIOStage ? 'io' : job.worker_type;

            const workerRowClass =
              tab === 'active'
                ? effectiveWorkerType === 'gpu'
                  ? 'border-l-2 border-l-emerald-500 bg-emerald-500/[0.06] hover:bg-emerald-500/[0.12]'
                  : effectiveWorkerType === 'cpu'
                    ? 'border-l-2 border-l-amber-500 bg-amber-500/[0.06] hover:bg-amber-500/[0.12]'
                    : 'border-l-2 border-l-sky-500 bg-sky-500/[0.06] hover:bg-sky-500/[0.12]'
                : 'hover:bg-neutral-900/60';

            const progressBarClass =
              effectiveWorkerType === 'gpu'
                ? 'bg-emerald-500'
                : effectiveWorkerType === 'cpu'
                  ? 'bg-amber-500'
                  : 'bg-sky-500';

            return (
            <Fragment key={job.id}>
              {showNodeGroupRow && (() => {
                const ns = nodeStats.get(nodeKey);
                const bn = ns?.bottleneck || '';
                const totalFps = ns?.totalFps ?? 0;
                return (
                  <tr className="border-y border-neutral-800/80 bg-neutral-900/90">
                    <td colSpan={3} className="px-4 py-1 text-[11px] font-semibold tracking-wide text-neutral-300">
                      <span className="inline-flex items-center gap-2">
                        <span>{getNodeLabel(nodeKey)}</span>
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
                      </span>
                    </td>
                    <td className="px-4 py-1 font-mono text-[11px] font-semibold text-neutral-200 whitespace-nowrap">
                      {totalFps > 0 ? Math.round(totalFps) : '—'}
                    </td>
                    <td colSpan={4} />
                  </tr>
                );
              })()}
              <tr
                onClick={() => onOpenHistory(job.file_id, job.file_path)}
                className={`cursor-pointer transition-colors ${workerRowClass}`}
              >
              <td className={`${hasCustomWidths ? 'overflow-hidden' : 'max-w-xs'} px-4 ${tab === 'active' ? 'py-1.5' : 'py-3'} font-medium text-neutral-200`} title={job.file_path}>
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
              <td className={`min-w-[160px] px-4 ${tab === 'active' ? 'py-1.5' : 'py-3'} text-xs`}>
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
                    <span className="text-neutral-500">—</span>
                  )}
                </div>
              </td>
              {tab === 'active' && (
                <td className="px-4 py-1.5 text-xs text-neutral-300 whitespace-nowrap">
                  {job.stage || 'Running'}
                </td>
              )}
              {tab === 'active' && (
                <td className="px-4 py-1.5 font-mono text-xs text-neutral-300 whitespace-nowrap">
                  {job.fps && job.fps > 0 ? Math.round(job.fps) : '—'}
                </td>
              )}
              {tab === 'active' && (
                <td className="min-w-[160px] px-4 py-1.5">
                  <div className="relative h-5 w-full overflow-hidden rounded-full bg-neutral-800">
                    <div
                      className={`h-full rounded-full transition-all duration-300 ${progressBarClass}`}
                      style={{ width: `${Math.min(100, Math.max(0, job.progress_percent ?? 0))}%` }}
                    />
                    <span className="absolute inset-0 flex items-center justify-center font-mono text-[11px] font-semibold text-white drop-shadow">
                      {(job.progress_percent ?? 0).toFixed(1)}%
                    </span>
                  </div>
                </td>
              )}
              {tab === 'active' && (
                <td className="px-4 py-1.5 font-mono text-xs text-neutral-300 whitespace-nowrap">
                  {job.eta_sec && job.eta_sec > 0 ? formatDurationSec(job.eta_sec) : '—'}
                </td>
              )}
              {tab === 'failures' && (
                <td className="px-4 py-3 text-xs text-rose-300">
                  {job.failure_status || job.error_summary || 'Failed'}
                </td>
              )}
              <td className={`px-4 ${tab === 'active' ? 'py-1.5 text-xs whitespace-nowrap' : 'py-3'} text-neutral-300`}>
                {formatBytes(job.original_size_bytes)}
              </td>
              {(tab === 'success' || tab === 'failures') && (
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
              {tab === 'success' && (
                <td className={`px-4 py-3 font-mono text-xs ${
                  job.output_size_bytes && job.original_size_bytes > 0 && job.output_size_bytes > job.original_size_bytes
                    ? 'text-amber-400'
                    : 'text-emerald-400'
                }`}>
                  {job.output_size_bytes && job.original_size_bytes > 0
                    ? `${((job.output_size_bytes / job.original_size_bytes) * 100).toFixed(1)}%`
                    : '—'}
                </td>
              )}
              {(tab === 'success' || tab === 'failures') && (
                <td className="whitespace-nowrap px-4 py-3 text-xs text-neutral-400">
                  {new Date(job.finished_at || job.queued_at).toLocaleString()}
                </td>
              )}
              <td className={`px-4 ${tab === 'active' ? 'py-1.5' : 'py-3'} text-right`}>
                <div className="inline-flex items-center gap-2">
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
              <li><span className="font-medium text-sky-300">Sending to server:</span> Remote node is uploading the finished encode back to the server.</li>
              <li><span className="font-medium text-sky-300">Verifying output:</span> Checking streams, duration, and size guardrails with FFprobe.</li>
              <li><span className="font-medium text-sky-300">Move to library:</span> Delivering the verified file to your library and replacing the original.</li>
            </ul>
          )}
        </div>
      )}

      {deleteTarget && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4" role="dialog" aria-modal="true" aria-label="Delete Source File">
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
    </div>
  );
}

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
