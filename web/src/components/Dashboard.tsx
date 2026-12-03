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
import { Cpu, HardDrive, Zap, Minus, Plus, Clock, Database } from 'lucide-react';
import { api, DashboardStats, formatBytes, formatDurationSec, WorkerCounts } from '../api';

interface DashboardProps {
  mode?: 'live' | 'test';
  refreshKey?: number;
  onStats?: (stats: DashboardStats) => void;
}

export function Dashboard({ mode = 'live', refreshKey = 0, onStats }: DashboardProps) {
  const [granularity, setGranularity] = useState<'minute' | 'hourly' | 'daily' | 'weekly'>('minute');
  const [showSavedGB, setShowSavedGB] = useState(true);
  const [stats, setStats] = useState<DashboardStats | null>(null);

  const load = () => {
    api.dashboardStats(granularity, mode)
      .then((s) => {
        setStats(s);
        onStats?.(s);
      })
      .catch(() => {});
  };

  useEffect(() => {
    load();
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, [granularity, mode, refreshKey]);

  const adjustWorker = async (key: 'gpu' | 'cpu' | 'io', delta: number) => {
    if (!stats) return;
    const next: WorkerCounts = {
      ...stats.workers,
      [key]: Math.max(0, stats.workers[key] + delta),
    };
    const updated = await api.setWorkers(next, mode);
    setStats({ ...stats, workers: updated });
  };

  const totalQueued = stats?.queue_buckets.reduce((acc, b) => acc + b.queued_count, 0) ?? 0;

  const formatSignedBytes = (bytes: number) => {
    if (bytes < 0) return `-${formatBytes(Math.abs(bytes))}`;
    return formatBytes(bytes);
  };

  return (
    <div className="space-y-6">
      <div className="grid gap-4 md:grid-cols-5">
        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
          <div className="flex items-center gap-2 text-xs font-medium uppercase text-neutral-400">
            <Clock className="h-4 w-4 text-sky-400" /> Global Queue ETA
          </div>
          <div className="mt-2 text-2xl font-bold text-white">
            {stats ? formatDurationSec(stats.estimated_eta_sec) : '—'}
          </div>
          <div className="mt-1 text-xs text-neutral-500">{totalQueued} queued files</div>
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

        {([
          { key: 'gpu', label: 'GPU Workers', icon: Zap, color: 'text-emerald-400' },
          { key: 'cpu', label: 'CPU Workers', icon: Cpu, color: 'text-amber-400' },
          { key: 'io', label: 'I/O Workers', icon: HardDrive, color: 'text-sky-400' },
        ] as const).map(({ key, label, icon: Icon, color }) => {
          const bucket = stats?.queue_buckets.find((b) => b.worker_type === key);
          return (
            <div key={key} className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="flex items-center gap-2 whitespace-nowrap text-xs font-medium uppercase text-neutral-400">
                  <Icon className={`h-4 w-4 shrink-0 ${color}`} /> {label}
                </span>
                <div className="flex items-center gap-1.5">
                  <button
                    onClick={() => adjustWorker(key, -1)}
                    aria-label={`Decrease ${label}`}
                    title={`Decrease ${label}`}
                    className="rounded-md border border-neutral-800 bg-black p-1 text-neutral-300 hover:bg-neutral-900"
                  >
                    <Minus className="h-3.5 w-3.5" />
                  </button>
                  <span className="w-6 text-center font-mono text-sm font-semibold text-white">
                    {stats?.workers[key] ?? 0}
                  </span>
                  <button
                    onClick={() => adjustWorker(key, 1)}
                    aria-label={`Increase ${label}`}
                    title={`Increase ${label}`}
                    className="rounded-md border border-neutral-800 bg-black p-1 text-neutral-300 hover:bg-neutral-900"
                  >
                    <Plus className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
              <div className="mt-2 text-xs text-neutral-400">
                Backlog: {bucket?.queued_count ?? 0} ({formatBytes(bucket?.queued_bytes)})
              </div>
            </div>
          );
        })}
      </div>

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

        <div className="h-64 w-full">
          <ResponsiveContainer width="100%" height="100%">
            <LineChart data={stats?.throughput ?? []}>
              <CartesianGrid strokeDasharray="3 3" stroke="#171717" />
              <XAxis dataKey="bucket" stroke="#737373" fontSize={12} />
              <YAxis yAxisId="left" stroke="#38bdf8" fontSize={12} />
              {showSavedGB && <YAxis yAxisId="right" orientation="right" stroke="#34d399" fontSize={12} />}
              <Tooltip
                contentStyle={{ backgroundColor: '#000000', borderColor: '#262626', fontSize: '12px' }}
              />
              <Line yAxisId="left" type="monotone" dataKey="count" name="Transcodes" stroke="#38bdf8" strokeWidth={2} dot={false} />
              {showSavedGB && (
                <Line yAxisId="right" type="monotone" dataKey="saved_gb" name="Saved (GB)" stroke="#34d399" strokeWidth={2} dot={false} />
              )}
            </LineChart>
          </ResponsiveContainer>
        </div>
      </div>
    </div>
  );
}
