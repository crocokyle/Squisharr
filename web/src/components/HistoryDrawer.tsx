import { useEffect, useState } from 'react';
import { X, ChevronDown, ChevronRight, Terminal, Copy, Check } from 'lucide-react';
import { api, formatBytes, Job } from '../api';
import { copyToClipboard } from '../utils/clipboard';
import { BeforeAfterSlider } from './BeforeAfterSlider';

interface Props {
  fileId: number | null;
  filePath: string;
  mode?: 'live' | 'test';
  onClose: () => void;
}

export function HistoryDrawer({ fileId, filePath, mode = 'live', onClose }: Props) {
  const [jobs, setJobs] = useState<Job[]>([]);
  const [nodeNames, setNodeNames] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(false);
  const [expandedLogId, setExpandedLogId] = useState<string | null>(null);
  const [logsByJob, setLogsByJob] = useState<Record<string, string>>({});
  const [failedLogsByJob, setFailedLogsByJob] = useState<Record<string, string>>({});
  const [copiedKey, setCopiedKey] = useState<string>('');
  const [copyingAll, setCopyingAll] = useState(false);

  useEffect(() => {
    if (fileId === null) return;
    setLoading(true);
    api.fileHistory(fileId, mode)
      .then(setJobs)
      .finally(() => setLoading(false));
    api.listNodes()
      .then((list) => {
        const map: Record<string, string> = {};
        for (const n of list) {
          map[n.node_id] = n.hostname || (n.is_local ? 'Host (local)' : n.node_id);
        }
        setNodeNames(map);
      })
      .catch(() => {});
  }, [fileId, mode]);

  if (fileId === null) return null;

  const ensureJobLog = async (jobId: string): Promise<string> => {
    if (logsByJob[jobId]) return logsByJob[jobId];
    try {
      const res = await api.jobLog(jobId);
      setLogsByJob((prev) => ({ ...prev, [jobId]: res.log }));
      setFailedLogsByJob((prev) => {
        if (!(jobId in prev)) return prev;
        const next = { ...prev };
        delete next[jobId];
        return next;
      });
      return res.log;
    } catch {
      const fallback = '(Log unavailable or pruned by retention policy)';
      setFailedLogsByJob((prev) => ({ ...prev, [jobId]: fallback }));
      return fallback;
    }
  };

  const toggleLog = async (jobId: string) => {
    if (expandedLogId === jobId) {
      setExpandedLogId(null);
      return;
    }
    setExpandedLogId(jobId);
    await ensureJobLog(jobId);
  };

  const handleCopyLogs = async (job: Job) => {
    const logText = await ensureJobLog(job.id);
    const parts: string[] = [`Job ID: ${job.id}`];
    if (job.ffmpeg_command) parts.push(`# FFmpeg Command\n${job.ffmpeg_command}`);
    parts.push(`# Logs\n${logText}`);
    const text = parts.join('\n\n');
    if (text && (await copyToClipboard(text))) {
      const key = `${job.id}:log`;
      setCopiedKey(key);
      setTimeout(() => setCopiedKey((cur) => (cur === key ? '' : cur)), 2000);
    }
  };

  const handleCopyAll = async () => {
    if (jobs.length === 0 || copyingAll) return;
    setCopyingAll(true);
    try {
      const sections = await Promise.all(
        jobs.map(async (job, idx) => {
          const logText = await ensureJobLog(job.id);
          const nodeName = nodeNames[job.node_id] || job.node_id;
          const header = `=== Attempt #${idx + 1} (${job.status.toUpperCase()} · ${job.worker_type.toUpperCase()} · ${nodeName} · Profile v${job.profile_version} · ${new Date(job.queued_at).toLocaleString()}) ===`;
          const meta = `Job ID: ${job.id} | Original: ${formatBytes(job.original_size_bytes)} | Output: ${job.output_size_bytes ? formatBytes(job.output_size_bytes) : '—'} | Duration: ${(job.duration_ms / 1000).toFixed(1)}s | Exit Code: ${job.exit_code ?? '—'}`;
          const parts = [header, meta];
          if (job.error_summary) parts.push(`Error: ${job.error_summary}`);
          if (job.ffmpeg_command) parts.push(`# FFmpeg Command\n${job.ffmpeg_command}`);
          parts.push(`# Logs\n${logText}`);
          return parts.join('\n\n');
        }),
      );
      const fullText = `File: ${filePath}\n\n${sections.join('\n\n' + '-'.repeat(60) + '\n\n')}`;
      if (await copyToClipboard(fullText)) {
        setCopiedKey('all');
        setTimeout(() => setCopiedKey((cur) => (cur === 'all' ? '' : cur)), 2000);
      }
    } finally {
      setCopyingAll(false);
    }
  };

  return (
    <div
      onClick={onClose}
      className="fixed inset-0 z-50 flex justify-end bg-black/80 backdrop-blur-xs"
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className="flex h-full w-full max-w-2xl flex-col border-l border-neutral-800 bg-black shadow-2xl"
      >
        <div className="flex items-center justify-between gap-3 border-b border-neutral-800 px-6 py-4">
          <div className="min-w-0 flex-1">
            <h2 className="text-lg font-semibold text-white">
              {mode === 'test' ? 'Test Mode File Job History' : 'File Job History'}
            </h2>
            <p className="truncate text-xs text-slate-400" title={filePath}>{filePath}</p>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            {!loading && jobs.length > 0 && (
              <button
                type="button"
                onClick={handleCopyAll}
                disabled={copyingAll}
                title="Copy logs and commands for all job attempts"
                className="inline-flex items-center gap-1.5 rounded-md border border-neutral-800 bg-neutral-900 px-2.5 py-1.5 text-[11px] font-medium text-neutral-200 hover:bg-neutral-800 disabled:opacity-50"
              >
                {copiedKey === 'all' ? (
                  <>
                    <Check className="h-3.5 w-3.5 text-emerald-400" /> Copied All
                  </>
                ) : (
                  <>
                    <Copy className="h-3.5 w-3.5" /> {copyingAll ? 'Copying...' : 'Copy All Logs'}
                  </>
                )}
              </button>
            )}
            <button
              onClick={onClose}
              aria-label="Close job history"
              title="Close"
              className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-800 hover:text-white"
            >
              <X className="h-5 w-5" />
            </button>
          </div>
        </div>

        <div className="flex-1 space-y-3 overflow-y-auto p-6">
          {loading && <p className="text-sm text-slate-400">Loading job history...</p>}
          {!loading && jobs.length === 0 && (
            <p className="text-sm text-slate-400">No job attempts recorded for this file yet.</p>
          )}
          {jobs.map((job) => {
            const isExpanded = expandedLogId === job.id;
            return (
              <div key={job.id} className="rounded-xl border border-neutral-800 bg-neutral-950 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className={`rounded-full px-2.5 py-0.5 text-xs font-medium uppercase ${
                      job.status === 'success' ? 'bg-emerald-500/15 text-emerald-400' :
                      job.status === 'failed' ? 'bg-rose-500/15 text-rose-400' :
                      job.status === 'running' ? 'bg-sky-500/15 text-sky-400' :
                      'bg-slate-700/60 text-slate-300'
                    }`}>
                      {job.status}
                    </span>
                    <span className="text-xs font-mono text-slate-400">{job.worker_type.toUpperCase()} · {nodeNames[job.node_id] || job.node_id}</span>
                    <span className="text-xs text-slate-500">Profile v{job.profile_version}</span>
                  </div>
                  <span className="text-xs text-slate-400">{new Date(job.queued_at).toLocaleString()}</span>
                </div>

                <div className="mt-3 grid grid-cols-2 gap-2 text-xs text-slate-300 sm:grid-cols-4">
                  <div><span className="text-slate-500">Original:</span> {formatBytes(job.original_size_bytes)}</div>
                  <div><span className="text-slate-500">Output:</span> {job.output_size_bytes ? formatBytes(job.output_size_bytes) : '—'}</div>
                  <div><span className="text-slate-500">Duration:</span> {(job.duration_ms / 1000).toFixed(1)}s</div>
                  <div><span className="text-slate-500">Exit Code:</span> {job.exit_code ?? '—'}</div>
                </div>

                {job.error_summary && (
                  <p className="mt-2 rounded-lg bg-rose-950/40 px-3 py-1.5 text-xs text-rose-300">
                    {job.error_summary}
                  </p>
                )}

                {job.status === 'success' && job.has_preview && (
                  <BeforeAfterSlider
                    jobId={job.id}
                    timestampSec={job.preview_ts_sec}
                    verificationJson={job.verification_json}
                  />
                )}

                {job.ffmpeg_command && (
                  <pre className="mt-2 overflow-x-auto rounded-lg border border-neutral-800/80 bg-black p-2 text-[11px] text-neutral-400">
                    {job.ffmpeg_command}
                  </pre>
                )}

                <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
                  <button
                    onClick={() => toggleLog(job.id)}
                    className="flex items-center gap-1.5 text-xs font-medium text-sky-400 hover:text-sky-300"
                  >
                    {isExpanded ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                    <Terminal className="h-3.5 w-3.5" />
                    {isExpanded ? 'Hide FFmpeg & Orchestration Logs' : 'View FFmpeg & Orchestration Logs'}
                  </button>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => handleCopyLogs(job)}
                      title="Copy job ID, FFmpeg command, and logs"
                      className="inline-flex items-center gap-1 rounded-md border border-neutral-800 bg-black px-2 py-1 text-[11px] text-neutral-300 hover:bg-neutral-900 hover:text-white"
                    >
                      {copiedKey === `${job.id}:log` ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
                      {copiedKey === `${job.id}:log` ? 'Copied' : 'Copy Logs'}
                    </button>
                  </div>
                </div>

                {isExpanded && (
                  <pre className="mt-2 max-h-72 overflow-auto rounded-lg border border-slate-800 bg-black/80 p-3 font-mono text-[11px] leading-relaxed text-slate-300 whitespace-pre-wrap">
                    {logsByJob[job.id] ?? failedLogsByJob[job.id] ?? 'Loading log...'}
                  </pre>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
