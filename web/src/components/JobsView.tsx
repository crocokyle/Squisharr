import { useEffect, useRef, useState } from 'react';
import { RotateCcw, EyeOff, History, XCircle } from 'lucide-react';
import { api, EnrichedJob, formatBytes, formatDurationSec } from '../api';

interface TableProps {
  tab: 'queue' | 'active' | 'success' | 'failures';
  mode?: 'live' | 'test';
  refreshKey?: number;
  onOpenHistory: (fileId: number, filePath: string) => void;
}

function JobTable({ tab, mode = 'live', refreshKey = 0, onOpenHistory }: TableProps) {
  const [jobs, setJobs] = useState<EnrichedJob[]>([]);
  const [loading, setLoading] = useState(true);
  const fetchSeqRef = useRef(0);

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
    load(true);
    if (tab !== 'active' && mode !== 'test') return;
    const timer = setInterval(() => {
      load(false);
    }, 2000);
    return () => clearInterval(timer);
  }, [tab, mode, refreshKey]);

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

  if (loading) {
    return <div className="p-6 text-sm text-neutral-400">Loading...</div>;
  }
  if (jobs.length === 0) {
    return <div className="p-6 text-center text-sm text-neutral-500">No jobs in {tab}.</div>;
  }

  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left text-sm">
        <thead className="border-b border-neutral-800/80 bg-black text-xs uppercase text-neutral-400">
          <tr>
            <th className="px-4 py-3">File</th>
            <th className="px-4 py-3">Worker</th>
            {tab === 'active' && <th className="px-4 py-3">Progress</th>}
            {tab === 'failures' && <th className="px-4 py-3">Status</th>}
            <th className="px-4 py-3">Original</th>
            {tab === 'success' && <th className="px-4 py-3">Output</th>}
            {tab === 'success' && <th className="px-4 py-3">Ratio</th>}
            <th className="px-4 py-3">Time</th>
            <th className="px-4 py-3 text-right">Actions</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-800/60">
          {jobs.map((job) => {
            const workerRowClass =
              tab === 'active'
                ? job.worker_type === 'gpu'
                  ? 'border-l-2 border-l-emerald-500 bg-emerald-500/[0.06] hover:bg-emerald-500/[0.12]'
                  : job.worker_type === 'cpu'
                    ? 'border-l-2 border-l-amber-500 bg-amber-500/[0.06] hover:bg-amber-500/[0.12]'
                    : 'border-l-2 border-l-sky-500 bg-sky-500/[0.06] hover:bg-sky-500/[0.12]'
                : 'hover:bg-neutral-900/60';

            const workerBadgeClass =
              job.worker_type === 'gpu'
                ? 'bg-emerald-500/15 text-emerald-400'
                : job.worker_type === 'cpu'
                  ? 'bg-amber-500/15 text-amber-400'
                  : 'bg-sky-500/15 text-sky-400';

            const progressBarClass =
              job.worker_type === 'gpu'
                ? 'bg-emerald-500'
                : job.worker_type === 'cpu'
                  ? 'bg-amber-500'
                  : 'bg-sky-500';

            return (
            <tr
              key={job.id}
              onClick={() => onOpenHistory(job.file_id, job.file_path)}
              className={`cursor-pointer transition-colors ${workerRowClass}`}
            >
              <td className="max-w-xs truncate px-4 py-3 font-medium text-neutral-200" title={job.file_path}>
                {job.file_path}
              </td>
              <td className="px-4 py-3 font-mono text-xs">
                <span className={`inline-block rounded-md px-2 py-0.5 font-semibold ${workerBadgeClass}`}>
                  {job.worker_type.toUpperCase()}
                </span>
              </td>
              {tab === 'active' && (
                <td className="min-w-[180px] px-4 py-3">
                  <div className="flex items-center justify-between text-[11px] text-neutral-300 mb-1">
                    <span>{(job.progress_percent ?? 0).toFixed(1)}%</span>
                    <span className="font-mono text-neutral-400">
                      {job.fps ? `${job.fps.toFixed(0)} fps` : ''}{job.speed ? ` · ${job.speed}` : ''}{job.eta_sec && job.eta_sec > 0 ? ` · ETA ${formatDurationSec(job.eta_sec)}` : ''}
                    </span>
                  </div>
                  <div className="h-2 w-full overflow-hidden rounded-full bg-neutral-800">
                    <div
                      className={`h-full rounded-full transition-all duration-300 ${progressBarClass}`}
                      style={{ width: `${Math.min(100, Math.max(2, job.progress_percent ?? 0))}%` }}
                    />
                  </div>
                </td>
              )}
              {tab === 'failures' && (
                <td className="px-4 py-3 text-xs text-rose-300">
                  {job.failure_status || job.error_summary || 'Failed'}
                </td>
              )}
              <td className="px-4 py-3 text-neutral-300">{formatBytes(job.original_size_bytes)}</td>
              {tab === 'success' && (
                <td className={`px-4 py-3 ${
                  job.output_size_bytes && job.output_size_bytes > job.original_size_bytes
                    ? 'text-amber-400'
                    : 'text-emerald-400'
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
              <td className="px-4 py-3 text-xs text-neutral-400">
                {new Date(job.finished_at || job.queued_at).toLocaleString()}
              </td>
              <td className="px-4 py-3 text-right">
                <div className="inline-flex items-center gap-2">
                  {tab === 'active' && (
                    <button
                      onClick={(e) => handleCancel(e, job.id)}
                      className="inline-flex items-center gap-1 rounded-md bg-rose-500/15 px-2.5 py-1 text-xs font-medium text-rose-300 hover:bg-rose-500/25"
                    >
                      <XCircle className="h-3.5 w-3.5" /> Cancel
                    </button>
                  )}
                  {tab === 'failures' && (
                    <>
                      <button
                        onClick={(e) => handleRequeue(e, job.id)}
                        className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
                      >
                        <RotateCcw className="h-3.5 w-3.5" /> Requeue
                      </button>
                      <button
                        onClick={(e) => handleIgnore(e, job.id)}
                        className="inline-flex items-center gap-1 rounded-md bg-neutral-800 px-2.5 py-1 text-xs font-medium text-neutral-300 hover:bg-neutral-700"
                      >
                        <EyeOff className="h-3.5 w-3.5" /> Ignore
                      </button>
                    </>
                  )}
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      onOpenHistory(job.file_id, job.file_path);
                    }}
                    className="inline-flex items-center gap-1 rounded-md bg-neutral-800/80 px-2 py-1 text-xs text-neutral-300 hover:bg-neutral-700"
                    title="View Per-File Job History"
                  >
                    <History className="h-3.5 w-3.5" />
                  </button>
                </div>
              </td>
            </tr>
            );
          })}
        </tbody>
      </table>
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
  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
      <div className="flex items-center justify-between border-b border-neutral-800/80 px-5 py-3.5">
        <h2 className="text-sm font-semibold uppercase tracking-wider text-neutral-300">
          {mode === 'test' ? 'Active Test Transcodes' : 'Active Transcodes'}
        </h2>
      </div>
      <JobTable tab="active" mode={mode} refreshKey={refreshKey} onOpenHistory={onOpenHistory} />
    </div>
  );
}

export function JobTabsCard({
  mode = 'live',
  refreshKey = 0,
  onOpenHistory,
}: {
  mode?: 'live' | 'test';
  refreshKey?: number;
  onOpenHistory: (fileId: number, filePath: string) => void;
}) {
  const [subTab, setSubTab] = useState<'queue' | 'success' | 'failures'>('queue');
  const [localRefresh, setLocalRefresh] = useState(0);

  const handleRequeueAll = async () => {
    await api.requeueAll(mode === 'test');
    setLocalRefresh((k) => k + 1);
  };

  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-neutral-800/80 px-5 py-3">
        <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
          {([
            { id: 'queue', label: mode === 'test' ? 'Test Queue' : 'Queue' },
            { id: 'success', label: mode === 'test' ? 'Test Success' : 'Success' },
            { id: 'failures', label: mode === 'test' ? 'Test Failures' : 'Failures' },
          ] as const).map(({ id, label }) => (
            <button
              key={id}
              onClick={() => setSubTab(id)}
              className={`rounded-md px-3 py-1.5 font-medium transition-colors ${
                subTab === id
                  ? 'bg-sky-500/20 text-sky-300'
                  : 'text-neutral-400 hover:text-neutral-200'
              }`}
            >
              {label}
            </button>
          ))}
        </div>
        <div className="flex items-center gap-3">
          {subTab === 'success' && (
            <span className="text-xs text-neutral-500">
              {mode === 'test'
                ? 'Written to custom test output directory (originals untouched)'
                : 'Replaced in-place automatically (no staging area)'}
            </span>
          )}
          {subTab === 'failures' && (
            <button
              onClick={handleRequeueAll}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
            >
              <RotateCcw className="h-3.5 w-3.5" /> Requeue All
            </button>
          )}
        </div>
      </div>
      <JobTable tab={subTab} mode={mode} refreshKey={refreshKey + localRefresh} onOpenHistory={onOpenHistory} />
    </div>
  );
}
