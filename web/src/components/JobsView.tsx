import { useEffect, useState } from 'react';
import { RotateCcw, EyeOff, History } from 'lucide-react';
import { api, EnrichedJob, formatBytes } from '../api';

interface Props {
  tab: 'queue' | 'active' | 'success' | 'failures';
  onOpenHistory: (fileId: number, filePath: string) => void;
}

export function JobsView({ tab, onOpenHistory }: Props) {
  const [jobs, setJobs] = useState<EnrichedJob[]>([]);
  const [loading, setLoading] = useState(true);

  const load = () => {
    setLoading(true);
    api.jobsByTab(tab)
      .then(setJobs)
      .finally(() => setLoading(false));
  };

  useEffect(() => {
    load();
  }, [tab]);

  const handleRetry = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    await api.retryJob(id);
    load();
  };

  const handleIgnore = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    await api.ignoreJob(id);
    load();
  };

  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
      <div className="flex items-center justify-between border-b border-neutral-800/80 px-5 py-3.5">
        <h2 className="text-sm font-semibold uppercase tracking-wider text-neutral-300">
          {tab === 'queue' && 'Queued Jobs'}
          {tab === 'active' && 'Active Transcodes'}
          {tab === 'success' && 'Completed (In-Place Replaced — No Staging Area)'}
          {tab === 'failures' && 'Failed Jobs'}
        </h2>
        <button onClick={load} className="text-xs text-sky-400 hover:text-sky-300">
          Refresh
        </button>
      </div>

      {loading ? (
        <div className="p-6 text-sm text-slate-400">Loading...</div>
      ) : jobs.length === 0 ? (
        <div className="p-8 text-center text-sm text-slate-500">No jobs in {tab}.</div>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-left text-sm">
            <thead className="border-b border-neutral-800/80 bg-black text-xs uppercase text-neutral-400">
              <tr>
                <th className="px-4 py-3">File</th>
                <th className="px-4 py-3">Worker</th>
                {tab === 'failures' && <th className="px-4 py-3">Status</th>}
                <th className="px-4 py-3">Original</th>
                {tab === 'success' && <th className="px-4 py-3">Output</th>}
                <th className="px-4 py-3">Time</th>
                <th className="px-4 py-3 text-right">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-neutral-800/60">
              {jobs.map((job) => (
                <tr
                  key={job.id}
                  onClick={() => onOpenHistory(job.file_id, job.file_path)}
                  className="cursor-pointer transition-colors hover:bg-neutral-900/60"
                >
                  <td className="max-w-xs truncate px-4 py-3 font-medium text-slate-200" title={job.file_path}>
                    {job.file_path}
                  </td>
                  <td className="px-4 py-3 font-mono text-xs text-slate-400">
                    {job.worker_type.toUpperCase()}
                  </td>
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
                  <td className="px-4 py-3 text-xs text-slate-400">
                    {new Date(job.finished_at || job.queued_at).toLocaleString()}
                  </td>
                  <td className="px-4 py-3 text-right">
                    <div className="inline-flex items-center gap-2">
                      {tab === 'failures' && (
                        <>
                          <button
                            onClick={(e) => handleRetry(e, job.id)}
                            className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
                          >
                            <RotateCcw className="h-3.5 w-3.5" /> Retry
                          </button>
                          <button
                            onClick={(e) => handleIgnore(e, job.id)}
                            className="inline-flex items-center gap-1 rounded-md bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-300 hover:bg-slate-700"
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
                        className="inline-flex items-center gap-1 rounded-md bg-slate-800/80 px-2 py-1 text-xs text-slate-300 hover:bg-slate-700"
                        title="View Per-File Job History"
                      >
                        <History className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
