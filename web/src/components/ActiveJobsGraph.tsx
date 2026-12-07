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
        .listJobs('running', mode, 200)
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

  // SVG coordinate system: 1000 x 520
  const serverPos = { x: 500, y: 270 };
  const diskPos = { x: 500, y: 455 };

  const remotePositions = useMemo(() => {
    const count = remoteNodes.length;
    if (count === 0) return {} as Record<string, { x: number; y: number }>;
    const map: Record<string, { x: number; y: number }> = {};
    if (count === 1) {
      map[remoteNodes[0].id] = { x: 500, y: 85 };
      return map;
    }
    // Spread across an arc above/around the Server node
    const rx = 340;
    const ry = 175;
    remoteNodes.forEach((rn, idx) => {
      const frac = count === 1 ? 0.5 : idx / (count - 1);
      const angle = Math.PI * (0.92 - frac * 0.84); // 165 deg (left) to 15 deg (right)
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
        className="flex w-full items-center justify-between gap-2 rounded-md border border-neutral-800/80 bg-black/80 px-2 py-1 text-left text-[11px] hover:border-neutral-700"
      >
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={`h-2 w-2 shrink-0 rounded-full ${workerDotClass(job)}`} />
          <span className="truncate text-neutral-200">{baseName(job.file_path)}</span>
        </span>
        <span className="flex shrink-0 items-center gap-1.5 font-mono text-[10px]">
          {ratio && ratio > 0 ? (
            <span
              className={`rounded px-1 py-0.5 ${
                ratio <= 1 ? 'bg-emerald-500/15 text-emerald-300' : 'bg-amber-500/15 text-amber-300'
              }`}
            >
              ~{(ratio * 100).toFixed(0)}%
            </span>
          ) : null}
          <span className="text-neutral-400">{(job.progress_percent || 0).toFixed(0)}%</span>
        </span>
      </button>
    );
  };

  return (
    <div className="relative w-full overflow-x-auto p-4">
      <div className="relative mx-auto min-w-[740px] max-w-[1000px]" style={{ height: '520px' }}>
        <svg viewBox="0 0 1000 520" className="h-full w-full">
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
          className="absolute -translate-x-1/2 -translate-y-1/2 w-56 rounded-xl border border-neutral-700/90 bg-neutral-950/95 p-3 shadow-xl"
          style={{ left: `${(serverPos.x / 1000) * 100}%`, top: `${(serverPos.y / 520) * 100}%` }}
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
            <div className="max-h-24 space-y-1 overflow-y-auto pr-0.5">{serverJobs.map(renderJobChip)}</div>
          )}
        </div>

        {/* Bottom Library Disk Node */}
        <div
          className="absolute -translate-x-1/2 -translate-y-1/2 w-44 rounded-xl border border-neutral-800 bg-neutral-950/95 px-3 py-2.5 text-center shadow-lg"
          style={{ left: `${(diskPos.x / 1000) * 100}%`, top: `${(diskPos.y / 520) * 100}%` }}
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
              className="absolute -translate-x-1/2 -translate-y-1/2 w-56 rounded-xl border border-neutral-800 bg-neutral-950/95 p-3 shadow-xl"
              style={{ left: `${(pos.x / 1000) * 100}%`, top: `${(pos.y / 520) * 100}%` }}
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
                <div className="max-h-24 space-y-1 overflow-y-auto pr-0.5">{rJobs.map(renderJobChip)}</div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
