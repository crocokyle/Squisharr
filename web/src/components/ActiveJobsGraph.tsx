import { useEffect, useMemo, useState } from 'react';
import { HardDrive, Monitor, Server } from 'lucide-react';
import { api, EnrichedJob, RemoteNode, formatBytes } from '../api';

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
  from: { x: number; y: number };
  to: { x: number; y: number };
  t: number; // 0..1
  label: string;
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

  // SVG coordinate system: 1000 x 540
  const serverPos = { x: 500, y: 280 };
  const diskPos = { x: 500, y: 470 };

  const remotePositions = useMemo(() => {
    const count = remoteNodes.length;
    if (count === 0) return {} as Record<string, { x: number; y: number }>;
    const map: Record<string, { x: number; y: number }> = {};
    if (count === 1) {
      map[remoteNodes[0].id] = { x: 500, y: 85 };
      return map;
    }
    if (count === 2) {
      map[remoteNodes[0].id] = { x: 185, y: 120 };
      map[remoteNodes[1].id] = { x: 815, y: 120 };
      return map;
    }
    // Spread across an arc above/around the Server node
    const rx = 355;
    const ry = 180;
    remoteNodes.forEach((rn, idx) => {
      const frac = idx / (count - 1);
      const angle = Math.PI * (0.94 - frac * 0.88);
      map[rn.id] = {
        x: Math.round(serverPos.x + Math.cos(angle) * rx),
        y: Math.round(serverPos.y - Math.sin(angle) * ry),
      };
    });
    return map;
  }, [remoteNodes]);

  const { serverJobs, nodeJobs, edgeFlows } = useMemo(() => {
    const srv: EnrichedJob[] = [];
    const byNode: Record<string, EnrichedJob[]> = {};
    const flows: EdgeFlow[] = [];

    for (const j of filteredJobs) {
      const nid = j.node_id || 'local';
      const st = (j.stage || '').toLowerCase();
      const pct = Math.max(0.05, Math.min(0.95, (j.progress_percent || 0) / 100));

      if (st.includes('move to library')) {
        flows.push({
          job: j,
          from: serverPos,
          to: diskPos,
          t: pct,
          label: `${baseName(j.file_path)} (${Math.round(j.progress_percent || 0)}%)`,
        });
        continue;
      }

      if (st.includes('sending to server') && nid !== 'local' && remotePositions[nid]) {
        flows.push({
          job: j,
          from: remotePositions[nid],
          to: serverPos,
          t: pct,
          label: `${baseName(j.file_path)} (${Math.round(j.progress_percent || 0)}%)`,
        });
        continue;
      }

      if ((st.includes('sending to node') || st.includes('copy to cache')) && nid !== 'local' && remotePositions[nid]) {
        flows.push({
          job: j,
          from: serverPos,
          to: remotePositions[nid],
          t: pct,
          label: `${baseName(j.file_path)} (${Math.round(j.progress_percent || 0)}%)`,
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
  }, [filteredJobs, remotePositions]);

  const renderJobChip = (job: EnrichedJob) => {
    const ratio = job.compression_ratio;
    const pct = Math.max(0, Math.min(100, job.progress_percent || 0));
    const st = (job.stage || '').toLowerCase();
    const isTranscoding =
      st === '' ||
      st.includes('transcod') ||
      st.includes('encoding') ||
      (typeof ratio === 'number' && ratio > 0);
    return (
      <button
        key={job.id}
        type="button"
        onClick={() => onOpenHistory(job.file_id, job.file_path)}
        title={`${job.file_path} — ${job.stage || 'Running'}${
          ratio && ratio > 0
            ? ` (projected ~${formatBytes(job.projected_size_bytes ?? 0)} vs ${formatBytes(job.original_size_bytes)})`
            : ''
        }`}
        className="relative flex w-full items-center justify-between gap-2 overflow-hidden rounded-lg border border-neutral-800/90 bg-black/85 px-2.5 py-1.5 text-left text-[11px] transition-colors hover:border-neutral-600"
      >
        <div
          aria-hidden="true"
          className={`pointer-events-none absolute inset-y-0 left-0 transition-[width] duration-500 ${progressFillClass(job)}`}
          style={{ width: `${pct}%` }}
        />
        <span className="relative z-10 flex min-w-0 items-center gap-1.5">
          <span className={`h-2 w-2 shrink-0 rounded-full ${workerDotClass(job)}`} />
          <span className="truncate font-medium text-neutral-100">{baseName(job.file_path)}</span>
        </span>
        <span className="relative z-10 flex shrink-0 items-center gap-1.5 font-mono text-[10px]">
          {isTranscoding ? <ViseCompressionBadge ratio={ratio} /> : null}
          <span className="min-w-[2.2rem] text-right font-semibold text-neutral-200">{pct.toFixed(0)}%</span>
        </span>
      </button>
    );
  };

  return (
    <div className="relative w-full overflow-x-auto p-4">
      <style>{`
        @keyframes squisharrViseLeft {
          0%, 100% { transform: translateX(0px); }
          50% { transform: translateX(0.9px); }
        }
        @keyframes squisharrViseRight {
          0%, 100% { transform: translateX(0px); }
          50% { transform: translateX(-0.9px); }
        }
        @keyframes squisharrViseFile {
          0%, 100% { transform: scaleX(1) scaleY(1); }
          50% { transform: scaleX(0.9) scaleY(1.06); }
        }
        .vise-jaw-left { animation: squisharrViseLeft 1.6s ease-in-out infinite; }
        .vise-jaw-right { animation: squisharrViseRight 1.6s ease-in-out infinite; }
        .vise-file { transform-origin: 18px 9px; animation: squisharrViseFile 1.6s ease-in-out infinite; }
      `}</style>
      <div className="relative mx-auto min-w-[740px] max-w-[1040px]" style={{ height: '540px' }}>
        <svg viewBox="0 0 1000 540" className="h-full w-full">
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

          {/* Server <-> Library Disk edge */}
          <line
            x1={serverPos.x}
            y1={serverPos.y}
            x2={diskPos.x}
            y2={diskPos.y}
            stroke={edgeFlows.some((f) => f.to === diskPos) ? '#38bdf8' : '#262626'}
            strokeWidth={edgeFlows.some((f) => f.to === diskPos) ? 2.5 : 1.75}
            className={edgeFlows.some((f) => f.to === diskPos) ? 'flow-line' : ''}
          />

          {/* Server <-> Remote Node edges */}
          {remoteNodes.map((rn) => {
            const pos = remotePositions[rn.id];
            if (!pos) return null;
            const activeOnEdge = edgeFlows.some(
              (f) => (f.from.x === pos.x && f.from.y === pos.y) || (f.to.x === pos.x && f.to.y === pos.y),
            );
            return (
              <line
                key={rn.id}
                x1={serverPos.x}
                y1={serverPos.y}
                x2={pos.x}
                y2={pos.y}
                stroke={activeOnEdge ? '#38bdf8' : '#262626'}
                strokeWidth={activeOnEdge ? 2.5 : 1.75}
                className={activeOnEdge ? 'flow-line' : ''}
              />
            );
          })}

          {/* Animated transfer dots along edges */}
          {edgeFlows.map((f, idx) => {
            const x = f.from.x + (f.to.x - f.from.x) * f.t;
            const y = f.from.y + (f.to.y - f.from.y) * f.t;
            return (
              <g key={f.job.id} style={{ transition: 'transform 0.5s ease' }}>
                <circle cx={x} cy={y} r={9} fill="#0ea5e9" fillOpacity={0.22}>
                  <animate attributeName="r" values="7;12;7" dur="1.4s" repeatCount="indefinite" />
                </circle>
                <circle cx={x} cy={y} r={5} fill="#38bdf8" stroke="#000" strokeWidth={1.5} />
                <text
                  x={x + 12}
                  y={y + 4 + (idx % 2 === 0 ? 0 : 12)}
                  fill="#e5e5e5"
                  fontSize="11"
                  fontFamily="ui-monospace, monospace"
                >
                  {f.label.length > 34 ? f.label.slice(0, 33) + '…' : f.label}
                </text>
              </g>
            );
          })}
        </svg>

        {/* Central Server Node */}
        <div
          className="absolute -translate-x-1/2 -translate-y-1/2 w-64 rounded-xl border border-neutral-700/90 bg-neutral-950/95 p-3 shadow-xl"
          style={{ left: `${(serverPos.x / 1000) * 100}%`, top: `${(serverPos.y / 540) * 100}%` }}
        >
          <div className="mb-2 flex items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1.5 text-xs font-semibold text-white">
              <Server className="h-3.5 w-3.5 text-sky-400" />
              Server
            </span>
            <span className="font-mono text-[10px] text-neutral-400">{serverJobs.length} active</span>
          </div>
          {serverJobs.length === 0 ? (
            <p className="text-[11px] text-neutral-500">Idle</p>
          ) : (
            <div className="max-h-40 space-y-1.5 overflow-y-auto pr-0.5">{serverJobs.map(renderJobChip)}</div>
          )}
        </div>

        {/* Bottom Library Disk Node */}
        <div
          className="absolute -translate-x-1/2 -translate-y-1/2 w-48 rounded-xl border border-neutral-800 bg-neutral-950/95 px-3 py-2.5 text-center shadow-lg"
          style={{ left: `${(diskPos.x / 1000) * 100}%`, top: `${(diskPos.y / 540) * 100}%` }}
        >
          <div className="flex items-center justify-center gap-1.5 text-xs font-semibold text-neutral-200">
            <HardDrive className="h-4 w-4 text-sky-400" />
            Library Disk
          </div>
          <p className="mt-0.5 text-[10px] text-neutral-500">
            {edgeFlows.filter((f) => f.to === diskPos).length > 0
              ? `${edgeFlows.filter((f) => f.to === diskPos).length} moving to library`
              : 'Ready'}
          </p>
        </div>

        {/* Remote Nodes */}
        {remoteNodes.map((rn) => {
          const pos = remotePositions[rn.id];
          if (!pos) return null;
          const rJobs = nodeJobs[rn.id] ?? [];
          return (
            <div
              key={rn.id}
              className="absolute -translate-x-1/2 -translate-y-1/2 w-64 rounded-xl border border-neutral-800 bg-neutral-950/95 p-3 shadow-xl"
              style={{ left: `${(pos.x / 1000) * 100}%`, top: `${(pos.y / 540) * 100}%` }}
            >
              <div className="mb-2 flex items-center justify-between gap-2">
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
                <div className="max-h-40 space-y-1.5 overflow-y-auto pr-0.5">{rJobs.map(renderJobChip)}</div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
