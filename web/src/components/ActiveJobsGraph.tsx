import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { HardDrive, Monitor, RotateCcw, Server, ZoomIn, ZoomOut } from 'lucide-react';
import { api, EnrichedJob, Library, RemoteNode, formatBytes, formatDurationSec } from '../api';

type Point = { x: number; y: number };
type Size = { w: number; h: number };

const STAGE_W = 1000;
const STAGE_H = 540;
const DEFAULT_NODE_WIDTH = 340;
const DEFAULT_LIST_MAX_H = 118; // ~3 visible job rows with scrollbar past 3
const POSITIONS_STORAGE_KEY = 'squisharr_graph_positions_v1';
const SIZES_STORAGE_KEY = 'squisharr_graph_sizes_v1';
const HEIGHT_STORAGE_KEY = 'squisharr_graph_height_v1';

function loadSavedHeight(): number {
  try {
    const raw = localStorage.getItem(HEIGHT_STORAGE_KEY);
    if (raw) {
      const n = Number(raw);
      if (Number.isFinite(n) && n >= 320 && n <= 1200) return n;
    }
  } catch {
    // ignore storage errors
  }
  return STAGE_H;
}

function loadSavedPositions(): Record<string, Point> {
  try {
    const raw = localStorage.getItem(POSITIONS_STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === 'object') return parsed as Record<string, Point>;
  } catch {
    // ignore storage errors
  }
  return {};
}

function loadSavedSizes(): Record<string, Size> {
  try {
    const raw = localStorage.getItem(SIZES_STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === 'object') return parsed as Record<string, Size>;
  } catch {
    // ignore storage errors
  }
  return {};
}

function clipSegmentToBorders(fromPos: Point, fromSize: Size, toPos: Point, toSize: Size): { start: Point; end: Point } {
  const dx = toPos.x - fromPos.x;
  const dy = toPos.y - fromPos.y;
  if (Math.hypot(dx, dy) < 1) {
    return { start: fromPos, end: toPos };
  }
  const pad = 2;
  const hw1 = Math.max(10, fromSize.w / 2 + pad);
  const hh1 = Math.max(10, fromSize.h / 2 + pad);
  const hw2 = Math.max(10, toSize.w / 2 + pad);
  const hh2 = Math.max(10, toSize.h / 2 + pad);

  const tExit1 = 1 / Math.max(Math.abs(dx) / hw1, Math.abs(dy) / hh1);
  const tExit2 = 1 / Math.max(Math.abs(dx) / hw2, Math.abs(dy) / hh2);

  if (tExit1 + tExit2 >= 0.96) {
    const mid = { x: (fromPos.x + toPos.x) / 2, y: (fromPos.y + toPos.y) / 2 };
    return { start: mid, end: mid };
  }
  return {
    start: { x: fromPos.x + dx * tExit1, y: fromPos.y + dy * tExit1 },
    end: { x: toPos.x - dx * tExit2, y: toPos.y - dy * tExit2 },
  };
}

function baseName(path: string): string {
  const parts = path.split(/[/\\]/);
  return parts[parts.length - 1] || path;
}

function workerDotClass(job: EnrichedJob): string {
  const st = (job.stage || '').toLowerCase();
  if (
    st.includes('copy') ||
    st.includes('move') ||
    st.includes('waiting for i/o') ||
    st.includes('queued for server') ||
    st.includes('sending') ||
    st.includes('verifying') ||
    st.includes('health check') ||
    job.worker_type === 'io'
  ) {
    return 'bg-sky-400';
  }
  return job.worker_type === 'gpu' ? 'bg-emerald-400' : 'bg-amber-400';
}

function progressFillClass(job: EnrichedJob): string {
  const st = (job.stage || '').toLowerCase();
  if (
    st.includes('copy') ||
    st.includes('move') ||
    st.includes('waiting for i/o') ||
    st.includes('queued for server') ||
    st.includes('sending') ||
    st.includes('verifying') ||
    st.includes('health check') ||
    job.worker_type === 'io'
  ) {
    return 'bg-sky-500/20';
  }
  return job.worker_type === 'gpu' ? 'bg-emerald-500/20' : 'bg-amber-500/20';
}

function ViseCompressionBadge({ ratio }: { ratio?: number }) {
  const hasRatio = typeof ratio === 'number' && ratio > 0;
  const pctText = hasRatio ? `${(ratio * 100).toFixed(0)}%` : '…';
  const ratioColor = !hasRatio
    ? 'text-neutral-300'
    : ratio <= 1
      ? 'text-emerald-400'
      : 'text-amber-400';

  return (
    <span
      className="inline-flex shrink-0 items-center gap-1 rounded bg-black/55 px-1.5 py-0.5 ring-1 ring-white/10"
      title={hasRatio ? `Live compression ratio: ${pctText} of original size` : 'Measuring live compression ratio'}
    >
      <svg
        viewBox="0 0 36 26"
        className="h-4 w-5 shrink-0"
        aria-hidden="true"
      >
        {/* Vise base & threaded screw */}
        <rect x="4" y="20" width="9" height="3" rx="1" fill="#3b82f6" />
        <rect x="5" y="18" width="7" height="2" rx="0.5" fill="#94a3b8" />
        <rect x="7" y="16" width="21" height="2.6" rx="1" fill="#94a3b8" />
        <line x1="11" y1="16" x2="10" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="15" y1="16" x2="14" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="19" y1="16" x2="18" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="23" y1="16" x2="22" y2="18.6" stroke="#475569" strokeWidth="1" />
        {/* Screw handle */}
        <rect x="29.5" y="12" width="2" height="10" rx="1" fill="#cbd5e1" />

        {/* Left & right vise jaws (animated gentle squeeze) */}
        <g className="vise-jaw-left">
          <path d="M7 8h4v10H6.5C5.5 14 5.5 11 7 8z" fill="#3b82f6" />
          <rect x="10.5" y="6.5" width="2" height="7" rx="0.6" fill="#94a3b8" />
        </g>
        <g className="vise-jaw-right">
          <path d="M25 8h4c1.5 3 1.5 6 0.5 10H25V8z" fill="#3b82f6" />
          <rect x="23.5" y="6.5" width="2" height="7" rx="0.6" fill="#94a3b8" />
        </g>

        {/* Squeezed filmstrip file */}
        <g className="vise-file">
          <path
            d="M12.5 3.5C16 4.6 20 4.6 23.5 3.5V14.5C20 13.4 16 13.4 12.5 14.5Z"
            fill="#bae6fd"
            stroke="#1e3a5f"
            strokeWidth="1"
          />
          {/* Film perforations */}
          <rect x="14" y="4.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="17.3" y="5.1" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="20.7" y="4.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="14" y="11.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="17.3" y="11.5" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="20.7" y="11.8" width="1.3" height="1.3" fill="#1e3a5f" />
          {/* Cute squeezed >< face */}
          <path d="M15.2 7.8l1.6 1-1.6 1" fill="none" stroke="#1e3a5f" strokeWidth="1" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M20.8 7.8l-1.6 1 1.6 1" fill="none" stroke="#1e3a5f" strokeWidth="1" strokeLinecap="round" strokeLinejoin="round" />
        </g>
      </svg>
      <span className={`font-mono text-[10px] font-semibold ${ratioColor}`}>{pctText}</span>
    </span>
  );
}

type EdgeFlow = {
  job: EnrichedJob;
  fromId: string;
  toId: string;
  from: Point;
  to: Point;
  t: number; // 0..1 along border-clipped segment
  fileLabel: string;
  pctLabel: string;
};

export function ActiveJobsGraph({
  mode = 'live',
  refreshKey = 0,
  nodeFilter = 'all',
  nodes = [],
  onOpenHistory,
}: {
  mode?: 'live' | 'test';
  refreshKey?: number;
  nodeFilter?: string;
  nodes?: RemoteNode[];
  onOpenHistory: (fileId: number, filePath: string) => void;
}) {
  const [jobs, setJobs] = useState<EnrichedJob[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [customPositions, setCustomPositions] = useState<Record<string, Point>>(loadSavedPositions);
  const [customSizes, setCustomSizes] = useState<Record<string, Size>>(loadSavedSizes);
  const [viewportHeight, setViewportHeight] = useState<number>(loadSavedHeight);
  const [nodeSizes, setNodeSizes] = useState<Record<string, Size>>({});
  const [zoom, setZoom] = useState(1);
  const [pan, setPan] = useState<Point>({ x: 0, y: 0 });
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const nodeElsRef = useRef<Record<string, HTMLDivElement | null>>({});
  const dragRef = useRef<
    | { kind: 'node'; id: string; startClientX: number; startClientY: number; origPos: Point; zoom: number }
    | { kind: 'resize'; id: string; startClientX: number; startClientY: number; origPos: Point; origSize: Size; zoom: number }
    | { kind: 'viewport'; startClientY: number; origHeight: number }
    | { kind: 'pan'; startClientX: number; startClientY: number; origPan: Point }
    | null
  >(null);

  const measureNodeEl = useCallback((id: string, el: HTMLDivElement | null) => {
    if (!el) return;
    const w = el.offsetWidth;
    const h = el.offsetHeight;
    if (w <= 0 || h <= 0) return;
    setNodeSizes((prev) => {
      const cur = prev[id];
      if (cur && cur.w === w && cur.h === h) return prev;
      return { ...prev, [id]: { w, h } };
    });
  }, []);

  const observerRef = useRef<ResizeObserver | null>(null);
  useEffect(() => {
    const ro = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const id = (entry.target as HTMLElement).dataset.nodeId;
        if (id) measureNodeEl(id, entry.target as HTMLDivElement);
      }
    });
    observerRef.current = ro;
    for (const [id, el] of Object.entries(nodeElsRef.current)) {
      if (el) {
        ro.observe(el);
        measureNodeEl(id, el);
      }
    }
    return () => ro.disconnect();
  }, [measureNodeEl]);

  const setNodeRef = useCallback(
    (id: string) => (el: HTMLDivElement | null) => {
      const prev = nodeElsRef.current[id];
      if (prev && observerRef.current) observerRef.current.unobserve(prev);
      nodeElsRef.current[id] = el;
      if (el) {
        if (observerRef.current) observerRef.current.observe(el);
        measureNodeEl(id, el);
      }
    },
    [measureNodeEl],
  );

  // Persist custom positions & sizes
  useEffect(() => {
    try {
      localStorage.setItem(POSITIONS_STORAGE_KEY, JSON.stringify(customPositions));
    } catch {
      // ignore storage errors
    }
  }, [customPositions]);

  useEffect(() => {
    try {
      localStorage.setItem(SIZES_STORAGE_KEY, JSON.stringify(customSizes));
    } catch {
      // ignore storage errors
    }
  }, [customSizes]);

  useEffect(() => {
    try {
      localStorage.setItem(HEIGHT_STORAGE_KEY, String(viewportHeight));
    } catch {
      // ignore storage errors
    }
  }, [viewportHeight]);

  // Smooth wheel zoom centered on cursor
  useEffect(() => {
    const vp = viewportRef.current;
    if (!vp) return;
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      const rect = vp.getBoundingClientRect();
      const cx = e.clientX - rect.left;
      const cy = e.clientY - rect.top;
      const factor = e.deltaY < 0 ? 1.12 : 1 / 1.12;
      setZoom((prevZoom) => {
        const nextZoom = Math.max(0.5, Math.min(2.2, +(prevZoom * factor).toFixed(3)));
        const scaleRatio = nextZoom / prevZoom;
        setPan((prevPan) => ({
          x: cx - (cx - prevPan.x) * scaleRatio,
          y: cy - (cy - prevPan.y) * scaleRatio,
        }));
        return nextZoom;
      });
    };
    vp.addEventListener('wheel', onWheel, { passive: false });
    return () => vp.removeEventListener('wheel', onWheel);
  }, []);

  // Global pointer move/up for node dragging & viewport panning
  useEffect(() => {
    const onMove = (e: PointerEvent) => {
      const drag = dragRef.current;
      if (!drag) return;
      const dy = e.clientY - drag.startClientY;
      if (drag.kind === 'viewport') {
        const nextHeight = Math.max(320, Math.min(1200, Math.round(drag.origHeight + dy)));
        setViewportHeight(nextHeight);
        return;
      }
      const dx = e.clientX - drag.startClientX;
      if (drag.kind === 'node') {
        setCustomPositions((prev) => ({
          ...prev,
          [drag.id]: {
            x: Math.round(drag.origPos.x + dx / drag.zoom),
            y: Math.round(drag.origPos.y + dy / drag.zoom),
          },
        }));
      } else if (drag.kind === 'resize') {
        const nextW = Math.max(220, Math.min(760, Math.round(drag.origSize.w + dx / drag.zoom)));
        const nextH = Math.max(96, Math.min(520, Math.round(drag.origSize.h + dy / drag.zoom)));
        const dw = nextW - drag.origSize.w;
        const dh = nextH - drag.origSize.h;
        setCustomSizes((prev) => ({
          ...prev,
          [drag.id]: { w: nextW, h: nextH },
        }));
        setCustomPositions((prev) => ({
          ...prev,
          [drag.id]: {
            x: Math.round(drag.origPos.x + dw / 2),
            y: Math.round(drag.origPos.y + dh / 2),
          },
        }));
      } else {
        setPan({
          x: Math.round(drag.origPan.x + dx),
          y: Math.round(drag.origPan.y + dy),
        });
      }
    };
    const onUp = () => {
      dragRef.current = null;
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
    return () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
    };
  }, []);

  useEffect(() => {
    let cancelled = false;
    const load = () => {
      api
        .jobsByTab('active', mode)
        .then((data) => {
          if (!cancelled) setJobs(data);
        })
        .catch(() => {});
    };
    api
      .listLibraries()
      .then((libs) => {
        if (!cancelled) setLibraries(libs.filter((l) => l.enabled));
      })
      .catch(() => {});
    load();
    const timer = setInterval(load, 2000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [mode, refreshKey]);

  const filteredJobs = useMemo(
    () => (nodeFilter === 'all' ? jobs : jobs.filter((j) => (j.node_id || 'local') === nodeFilter)),
    [jobs, nodeFilter],
  );

  // Remote nodes to display around the central Server.
  const remoteNodes = useMemo(() => {
    if (mode === 'test') return [] as { id: string; label: string; online: boolean; paused?: boolean }[];
    const seen = new Map<string, { id: string; label: string; online: boolean; paused?: boolean }>();
    for (const n of nodes) {
      if (n.is_local) continue;
      if (nodeFilter !== 'all' && n.node_id !== nodeFilter) continue;
      seen.set(n.node_id, {
        id: n.node_id,
        label: n.hostname || n.node_id,
        online: n.online,
        paused: n.paused,
      });
    }
    for (const j of filteredJobs) {
      const nid = j.node_id || 'local';
      if (nid === 'local' || seen.has(nid)) continue;
      seen.set(nid, { id: nid, label: nid, online: true });
    }
    return Array.from(seen.values());
  }, [nodes, filteredJobs, nodeFilter, mode]);

  const defaultServerPos: Point = { x: 500, y: 280 };

  const diskNodes = useMemo(() => {
    if (libraries.length === 0) {
      return [{ id: 'disk', libraryId: 0, label: 'Library Disk' }];
    }
    return libraries.map((l) => ({
      id: `disk:${l.id}`,
      libraryId: l.id,
      label: l.name,
    }));
  }, [libraries]);

  const defaultDiskPositions = useMemo(() => {
    const count = diskNodes.length;
    const map: Record<string, Point> = {};
    if (count === 1) {
      map[diskNodes[0].id] = { x: 500, y: 470 };
      return map;
    }
    if (count === 2) {
      map[diskNodes[0].id] = { x: 375, y: 470 };
      map[diskNodes[1].id] = { x: 625, y: 470 };
      return map;
    }
    const span = Math.min(720, (count - 1) * 230);
    const startX = 500 - span / 2;
    diskNodes.forEach((dn, idx) => {
      const frac = idx / (count - 1);
      map[dn.id] = {
        x: Math.round(startX + frac * span),
        y: 470,
      };
    });
    return map;
  }, [diskNodes]);

  const diskPositions = useMemo(() => {
    const map: Record<string, Point> = {};
    for (const dn of diskNodes) {
      map[dn.id] = customPositions[dn.id] ?? defaultDiskPositions[dn.id];
    }
    return map;
  }, [diskNodes, customPositions, defaultDiskPositions]);

  const defaultRemotePositions = useMemo(() => {
    const count = remoteNodes.length;
    if (count === 0) return {} as Record<string, Point>;
    const map: Record<string, Point> = {};
    if (count === 1) {
      map[remoteNodes[0].id] = { x: 500, y: 85 };
      return map;
    }
    if (count === 2) {
      map[remoteNodes[0].id] = { x: 205, y: 120 };
      map[remoteNodes[1].id] = { x: 795, y: 120 };
      return map;
    }
    const rx = 355;
    const ry = 180;
    remoteNodes.forEach((rn, idx) => {
      const frac = idx / (count - 1);
      const angle = Math.PI * (0.94 - frac * 0.88);
      map[rn.id] = {
        x: Math.round(defaultServerPos.x + Math.cos(angle) * rx),
        y: Math.round(defaultServerPos.y - Math.sin(angle) * ry),
      };
    });
    return map;
  }, [remoteNodes]);

  const serverPos = customPositions.local ?? defaultServerPos;

  const remotePositions = useMemo(() => {
    const map: Record<string, Point> = {};
    for (const rn of remoteNodes) {
      map[rn.id] = customPositions[rn.id] ?? defaultRemotePositions[rn.id];
    }
    return map;
  }, [remoteNodes, customPositions, defaultRemotePositions]);

  const getSize = useCallback(
    (id: string): Size => {
      if (nodeSizes[id]) return nodeSizes[id];
      return id === 'disk' || id.startsWith('disk:') ? { w: 192, h: 64 } : { w: DEFAULT_NODE_WIDTH, h: 96 };
    },
    [nodeSizes],
  );

  const diskEdges = useMemo(() => {
    const map: Record<string, { start: Point; end: Point }> = {};
    for (const dn of diskNodes) {
      const pos = diskPositions[dn.id];
      if (!pos) continue;
      map[dn.id] = clipSegmentToBorders(serverPos, getSize('local'), pos, getSize(dn.id));
    }
    return map;
  }, [diskNodes, diskPositions, serverPos, getSize]);

  const remoteEdges = useMemo(() => {
    const map: Record<string, { start: Point; end: Point }> = {};
    for (const rn of remoteNodes) {
      const pos = remotePositions[rn.id];
      if (!pos) continue;
      map[rn.id] = clipSegmentToBorders(serverPos, getSize('local'), pos, getSize(rn.id));
    }
    return map;
  }, [remoteNodes, remotePositions, serverPos, getSize]);

  const { serverJobs, nodeJobs, edgeFlows } = useMemo(() => {
    const srv: EnrichedJob[] = [];
    const byNode: Record<string, EnrichedJob[]> = {};
    const flows: EdgeFlow[] = [];

    for (const j of filteredJobs) {
      const nid = j.node_id || 'local';
      const st = (j.stage || '').toLowerCase();
      const pct = Math.max(0.05, Math.min(0.95, (j.progress_percent || 0) / 100));
      const pctLabel = `${Math.round(j.progress_percent || 0)}%`;
      const fileLabel = baseName(j.file_path);

      if (st.includes('move to library')) {
        const targetDisk = diskNodes.find((dn) => dn.libraryId === j.library_id) ?? diskNodes[0];
        const seg = targetDisk ? diskEdges[targetDisk.id] : undefined;
        if (targetDisk && seg) {
          flows.push({
            job: j,
            fromId: 'local',
            toId: targetDisk.id,
            from: seg.start,
            to: seg.end,
            t: pct,
            fileLabel,
            pctLabel,
          });
          continue;
        }
      }

      if (st.includes('sending to server') && nid !== 'local' && remoteEdges[nid]) {
        flows.push({
          job: j,
          fromId: nid,
          toId: 'local',
          from: remoteEdges[nid].end,
          to: remoteEdges[nid].start,
          t: pct,
          fileLabel,
          pctLabel,
        });
        continue;
      }

      if ((st.includes('sending to node') || st.includes('copy to cache')) && nid !== 'local' && remoteEdges[nid]) {
        flows.push({
          job: j,
          fromId: 'local',
          toId: nid,
          from: remoteEdges[nid].start,
          to: remoteEdges[nid].end,
          t: pct,
          fileLabel,
          pctLabel,
        });
        continue;
      }

      if (nid === 'local') {
        srv.push(j);
      } else {
        if (!byNode[nid]) byNode[nid] = [];
        byNode[nid].push(j);
      }
    }
    return { serverJobs: srv, nodeJobs: byNode, edgeFlows: flows };
  }, [filteredJobs, diskNodes, diskEdges, remoteEdges]);

  const startNodeDrag = (id: string, origPos: Point) => (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    if ((e.target as HTMLElement).closest('button,[data-resize-handle]')) return;
    e.stopPropagation();
    dragRef.current = {
      kind: 'node',
      id,
      startClientX: e.clientX,
      startClientY: e.clientY,
      origPos,
      zoom,
    };
  };

  const startResize = (id: string, origPos: Point) => (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.stopPropagation();
    const el = nodeElsRef.current[id];
    const origSize: Size = {
      w: customSizes[id]?.w ?? el?.offsetWidth ?? DEFAULT_NODE_WIDTH,
      h: customSizes[id]?.h ?? el?.offsetHeight ?? 140,
    };
    dragRef.current = {
      kind: 'resize',
      id,
      startClientX: e.clientX,
      startClientY: e.clientY,
      origPos,
      origSize,
      zoom,
    };
  };

  const adjustZoom = (factor: number) => {
    const vp = viewportRef.current;
    const cx = vp ? vp.clientWidth / 2 : STAGE_W / 2;
    const cy = vp ? vp.clientHeight / 2 : STAGE_H / 2;
    setZoom((prevZoom) => {
      const nextZoom = Math.max(0.5, Math.min(2.2, +(prevZoom * factor).toFixed(3)));
      const scaleRatio = nextZoom / prevZoom;
      setPan((prevPan) => ({
        x: cx - (cx - prevPan.x) * scaleRatio,
        y: cy - (cy - prevPan.y) * scaleRatio,
      }));
      return nextZoom;
    });
  };

  const resetView = () => {
    setZoom(1);
    setPan({ x: 0, y: 0 });
    setCustomPositions({});
    setCustomSizes({});
    setViewportHeight(STAGE_H);
    try {
      localStorage.removeItem(POSITIONS_STORAGE_KEY);
      localStorage.removeItem(SIZES_STORAGE_KEY);
      localStorage.removeItem(HEIGHT_STORAGE_KEY);
    } catch {
      // ignore
    }
  };

  const renderJobChip = (job: EnrichedJob, cardWidth: number) => {
    const ratio = job.compression_ratio;
    const pct = Math.max(0, Math.min(100, job.progress_percent || 0));
    const st = (job.stage || '').toLowerCase();
    const isTranscoding =
      st === '' ||
      st.includes('transcod') ||
      st.includes('encoding') ||
      (typeof ratio === 'number' && ratio > 0);
    const showFPS = cardWidth >= 320;
    const showETA = cardWidth >= 390;
    const showStage = cardWidth >= 460;
    const showSize = cardWidth >= 530;
    const fpsText =
      job.fps && job.fps > 0
        ? `${Math.round(job.fps)} fps`
        : job.speed && job.speed.trim() !== ''
          ? job.speed
          : '';
    const etaText = job.eta_sec && job.eta_sec > 0 ? formatDurationSec(job.eta_sec) : '';
    return (
      <div key={job.id} className="flex items-stretch gap-1.5">
        {isTranscoding ? (
          <div className="flex shrink-0 items-center">
            <ViseCompressionBadge ratio={ratio} />
          </div>
        ) : null}
        <button
          type="button"
          onClick={() => onOpenHistory(job.file_id, job.file_path)}
          title={`${job.file_path} — ${job.stage || 'Running'}${
            ratio && ratio > 0
              ? ` (projected ~${formatBytes(job.projected_size_bytes ?? 0)} vs ${formatBytes(job.original_size_bytes)})`
              : ''
          }`}
          className="relative flex min-w-0 flex-1 items-center justify-between gap-2 overflow-hidden rounded-lg border border-neutral-800/90 bg-black/85 px-2.5 py-1.5 text-left text-[11px] transition-colors hover:border-neutral-600"
        >
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute inset-y-0 left-0 transition-[width] duration-500 ${progressFillClass(job)}`}
            style={{ width: `${pct}%` }}
          />
          <span className="relative z-10 flex min-w-0 flex-1 items-center gap-1.5">
            <span className={`h-2 w-2 shrink-0 rounded-full ${workerDotClass(job)}`} />
            <span className="truncate font-medium text-neutral-100">{baseName(job.file_path)}</span>
          </span>
          <span className="relative z-10 flex shrink-0 items-center gap-2 font-mono text-[10px]">
            {showStage && job.stage ? (
              <span className="max-w-[7rem] truncate text-neutral-400">{job.stage}</span>
            ) : null}
            {showFPS && fpsText ? (
              <span className="w-14 text-right text-neutral-300">{fpsText}</span>
            ) : null}
            {showETA && etaText ? (
              <span className="w-14 text-right text-neutral-400">{etaText}</span>
            ) : null}
            {showSize && job.original_size_bytes > 0 ? (
              <span className="w-16 text-right text-neutral-400">{formatBytes(job.original_size_bytes)}</span>
            ) : null}
            <span className="min-w-[2.2rem] text-right font-semibold text-neutral-200">{pct.toFixed(0)}%</span>
          </span>
        </button>
      </div>
    );
  };

  return (
    <div
      ref={viewportRef}
      onPointerDown={(e) => {
        if (e.button !== 0) return;
        if ((e.target as HTMLElement).closest('[data-graph-control],[data-node-id],[data-viewport-resize]')) return;
        dragRef.current = { kind: 'pan', startClientX: e.clientX, startClientY: e.clientY, origPan: pan };
      }}
      style={{ height: viewportHeight }}
      className="relative w-full cursor-grab overflow-hidden select-none active:cursor-grabbing"
    >
      <style>{`
        @keyframes squisharrViseLeft {
          0%, 100% { transform: translateX(0px); }
          50% { transform: translateX(4.2px); }
        }
        @keyframes squisharrViseRight {
          0%, 100% { transform: translateX(0px); }
          50% { transform: translateX(-4.2px); }
        }
        @keyframes squisharrViseFile {
          0%, 100% { transform: scaleX(1) scaleY(1); }
          50% { transform: scaleX(0.24) scaleY(1.22); }
        }
        .vise-jaw-left { animation: squisharrViseLeft 1.6s ease-in-out infinite; }
        .vise-jaw-right { animation: squisharrViseRight 1.6s ease-in-out infinite; }
        .vise-file { transform-origin: 18px 9px; animation: squisharrViseFile 1.6s ease-in-out infinite; }
      `}</style>

      {/* Zoom & layout controls */}
      <div
        data-graph-control="true"
        className="absolute right-3 top-3 z-20 inline-flex items-center gap-1 rounded-lg border border-neutral-800 bg-neutral-950/90 p-1 text-xs shadow-lg backdrop-blur"
      >
        <button
          type="button"
          onClick={() => adjustZoom(1 / 1.15)}
          title="Zoom out"
          aria-label="Zoom out"
          className="rounded p-1 text-neutral-400 hover:bg-neutral-800 hover:text-white"
        >
          <ZoomOut className="h-3.5 w-3.5" />
        </button>
        <span className="min-w-[3rem] text-center font-mono text-[11px] text-neutral-300">
          {Math.round(zoom * 100)}%
        </span>
        <button
          type="button"
          onClick={() => adjustZoom(1.15)}
          title="Zoom in"
          aria-label="Zoom in"
          className="rounded p-1 text-neutral-400 hover:bg-neutral-800 hover:text-white"
        >
          <ZoomIn className="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          onClick={resetView}
          title="Reset layout & zoom"
          aria-label="Reset layout"
          className="rounded p-1 text-neutral-400 hover:bg-neutral-800 hover:text-white"
        >
          <RotateCcw className="h-3.5 w-3.5" />
        </button>
      </div>

      <div
        className="relative mx-auto"
        style={{
          width: STAGE_W,
          height: STAGE_H,
          transform: `translate(${pan.x}px, ${pan.y}px) scale(${zoom})`,
          transformOrigin: '0 0',
        }}
      >
        <svg viewBox="0 0 1000 540" className="h-full w-full overflow-visible">
          <defs>
            <style>{`
              @keyframes squisharrDash {
                to { stroke-dashoffset: -24; }
              }
              .flow-line {
                stroke-dasharray: 6 6;
                animation: squisharrDash 1.2s linear infinite;
              }
            `}</style>
          </defs>

          {/* Server <-> Library Disk edges (clipped to card borders) */}
          {diskNodes.map((dn) => {
            const seg = diskEdges[dn.id];
            if (!seg) return null;
            const activeOnEdge = edgeFlows.some((f) => f.toId === dn.id);
            return (
              <line
                key={dn.id}
                x1={seg.start.x}
                y1={seg.start.y}
                x2={seg.end.x}
                y2={seg.end.y}
                stroke={activeOnEdge ? '#38bdf8' : '#262626'}
                strokeWidth={activeOnEdge ? 2.5 : 1.75}
                className={activeOnEdge ? 'flow-line' : ''}
              />
            );
          })}

          {/* Server <-> Remote Node edges (clipped to card borders) */}
          {remoteNodes.map((rn) => {
            const seg = remoteEdges[rn.id];
            if (!seg) return null;
            const activeOnEdge = edgeFlows.some((f) => f.fromId === rn.id || f.toId === rn.id);
            return (
              <line
                key={rn.id}
                x1={seg.start.x}
                y1={seg.start.y}
                x2={seg.end.x}
                y2={seg.end.y}
                stroke={activeOnEdge ? '#38bdf8' : '#262626'}
                strokeWidth={activeOnEdge ? 2.5 : 1.75}
                className={activeOnEdge ? 'flow-line' : ''}
              />
            );
          })}

          {/* Animated transfer dots along border-clipped edges */}
          {edgeFlows.map((f, idx) => {
            const x = f.from.x + (f.to.x - f.from.x) * f.t;
            const y = f.from.y + (f.to.y - f.from.y) * f.t;
            const yOffset = idx % 2 === 0 ? 0 : 12;
            return (
              <g key={f.job.id} style={{ transition: 'transform 0.5s ease' }}>
                <circle cx={x} cy={y} r={9} fill="#0ea5e9" fillOpacity={0.22}>
                  <animate attributeName="r" values="7;12;7" dur="1.4s" repeatCount="indefinite" />
                </circle>
                <circle cx={x} cy={y} r={5} fill="#38bdf8" stroke="#000" strokeWidth={1.5} />
                <text
                  x={x - 11}
                  y={y + 4 + yOffset}
                  textAnchor="end"
                  fill="#38bdf8"
                  fontSize="11"
                  fontWeight="600"
                  fontFamily="ui-monospace, monospace"
                >
                  {f.pctLabel}
                </text>
                <text
                  x={x + 11}
                  y={y + 4 + yOffset}
                  textAnchor="start"
                  fill="#e5e5e5"
                  fontSize="11"
                  fontFamily="ui-monospace, monospace"
                >
                  {f.fileLabel.length > 30 ? f.fileLabel.slice(0, 29) + '…' : f.fileLabel}
                </text>
              </g>
            );
          })}
        </svg>

        {/* Central Server Node */}
        <div
          ref={setNodeRef('local')}
          data-node-id="local"
          onPointerDown={startNodeDrag('local', serverPos)}
          className="group absolute -translate-x-1/2 -translate-y-1/2 flex cursor-grab flex-col rounded-xl border border-neutral-700/90 bg-neutral-950/95 p-3 shadow-xl active:cursor-grabbing"
          style={{
            left: serverPos.x,
            top: serverPos.y,
            width: customSizes.local?.w ?? DEFAULT_NODE_WIDTH,
            minHeight: customSizes.local?.h,
          }}
        >
          <div className="mb-2 flex shrink-0 items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1.5 text-xs font-semibold text-white">
              <Server className="h-3.5 w-3.5 text-sky-400" />
              Server
            </span>
            <span className="font-mono text-[10px] text-neutral-400">{serverJobs.length} active</span>
          </div>
          {serverJobs.length === 0 ? (
            <p className="text-[11px] text-neutral-500">Idle</p>
          ) : (
            <div
              className="space-y-1.5 overflow-y-auto pr-0.5"
              style={{
                maxHeight: customSizes.local?.h ? Math.max(DEFAULT_LIST_MAX_H, customSizes.local.h - 48) : DEFAULT_LIST_MAX_H,
              }}
            >
              {serverJobs.map((j) => renderJobChip(j, customSizes.local?.w ?? DEFAULT_NODE_WIDTH))}
            </div>
          )}
          <div
            data-resize-handle="true"
            onPointerDown={startResize('local', serverPos)}
            title="Drag to resize node card"
            className="absolute bottom-0.5 right-0.5 h-4 w-4 cursor-nwse-resize text-neutral-600 transition-colors hover:text-sky-400"
          >
            <svg viewBox="0 0 12 12" className="h-full w-full" aria-hidden="true">
              <path d="M10 4L4 10M10 7.5L7.5 10" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
            </svg>
          </div>
        </div>

        {/* Bottom Library Disk Nodes (one per enabled library) */}
        {diskNodes.map((dn) => {
          const pos = diskPositions[dn.id];
          if (!pos) return null;
          const movingCount = edgeFlows.filter((f) => f.toId === dn.id).length;
          return (
            <div
              key={dn.id}
              ref={setNodeRef(dn.id)}
              data-node-id={dn.id}
              onPointerDown={startNodeDrag(dn.id, pos)}
              className="absolute -translate-x-1/2 -translate-y-1/2 w-48 cursor-grab rounded-xl border border-neutral-800 bg-neutral-950/95 px-3 py-2.5 text-center shadow-lg active:cursor-grabbing"
              style={{ left: pos.x, top: pos.y }}
            >
              <div className="flex items-center justify-center gap-1.5 text-xs font-semibold text-neutral-200">
                <HardDrive className="h-4 w-4 shrink-0 text-sky-400" />
                <span className="truncate">{dn.label}</span>
              </div>
              <p className="mt-0.5 text-[10px] text-neutral-500">
                {movingCount > 0 ? `${movingCount} moving to library` : 'Ready'}
              </p>
            </div>
          );
        })}

        {/* Remote Nodes */}
        {remoteNodes.map((rn) => {
          const pos = remotePositions[rn.id];
          if (!pos) return null;
          const rJobs = nodeJobs[rn.id] ?? [];
          const rWidth = customSizes[rn.id]?.w ?? DEFAULT_NODE_WIDTH;
          const rHeight = customSizes[rn.id]?.h;
          return (
            <div
              key={rn.id}
              ref={setNodeRef(rn.id)}
              data-node-id={rn.id}
              onPointerDown={startNodeDrag(rn.id, pos)}
              className="group absolute -translate-x-1/2 -translate-y-1/2 flex cursor-grab flex-col rounded-xl border border-neutral-800 bg-neutral-950/95 p-3 shadow-xl active:cursor-grabbing"
              style={{ left: pos.x, top: pos.y, width: rWidth, minHeight: rHeight }}
            >
              <div className="mb-2 flex shrink-0 items-center justify-between gap-2">
                <span className="inline-flex min-w-0 items-center gap-1.5 text-xs font-semibold text-white">
                  <Monitor className="h-3.5 w-3.5 shrink-0 text-emerald-400" />
                  <span className="truncate">{rn.label}</span>
                </span>
                <span className="shrink-0 font-mono text-[10px] text-neutral-400">
                  {rn.paused ? 'paused' : `${rJobs.length} active`}
                </span>
              </div>
              {rJobs.length === 0 ? (
                <p className="text-[11px] text-neutral-500">{rn.paused ? 'Paused' : 'Idle'}</p>
              ) : (
                <div
                  className="space-y-1.5 overflow-y-auto pr-0.5"
                  style={{
                    maxHeight: rHeight ? Math.max(DEFAULT_LIST_MAX_H, rHeight - 48) : DEFAULT_LIST_MAX_H,
                  }}
                >
                  {rJobs.map((j) => renderJobChip(j, rWidth))}
                </div>
              )}
              <div
                data-resize-handle="true"
                onPointerDown={startResize(rn.id, pos)}
                title="Drag to resize node card"
                className="absolute bottom-0.5 right-0.5 h-4 w-4 cursor-nwse-resize text-neutral-600 transition-colors hover:text-sky-400"
              >
                <svg viewBox="0 0 12 12" className="h-full w-full" aria-hidden="true">
                  <path d="M10 4L4 10M10 7.5L7.5 10" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
                </svg>
              </div>
            </div>
          );
        })}
      </div>

      {/* Bottom vertical resize handle for the entire graph viewport */}
      <div
        data-viewport-resize="true"
        onPointerDown={(e) => {
          if (e.button !== 0) return;
          e.stopPropagation();
          dragRef.current = { kind: 'viewport', startClientY: e.clientY, origHeight: viewportHeight };
        }}
        title="Drag to resize Active Jobs graph height"
        className="group/vresize absolute inset-x-0 bottom-0 z-20 flex h-3 cursor-ns-resize items-center justify-center bg-gradient-to-t from-neutral-900/80 to-transparent hover:from-sky-950/70"
      >
        <div className="h-1 w-12 rounded-full bg-neutral-700 transition-colors group-hover/vresize:bg-sky-400" />
      </div>
    </div>
  );
}
