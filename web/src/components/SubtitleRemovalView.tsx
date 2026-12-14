import { useEffect, useState } from 'react';
import { CheckCircle2, Eraser, Loader2, RefreshCw, Search, AlertCircle } from 'lucide-react';
import { api, formatBytes } from '../api';

interface LibraryFileItem {
  id: number;
  library_id: number;
  library_name: string;
  filename: string;
  path: string;
  size_bytes: number;
  status: string;
}

export function SubtitleRemovalView() {
  const [sidecarUrl, setSidecarUrl] = useState('');
  const [savingUrl, setSavingUrl] = useState(false);
  const [checkingHealth, setCheckingHealth] = useState(false);
  const [health, setHealth] = useState<{
    configured: boolean;
    reachable: boolean;
    node_vsr_ready?: boolean;
    node_vsr_enabled?: boolean;
    url?: string;
    error?: string;
    details?: { model?: string; detector?: string; device?: string; vsr_ready?: boolean };
  } | null>(null);

  const [query, setQuery] = useState('');
  const [files, setFiles] = useState<LibraryFileItem[]>([]);
  const [loadingFiles, setLoadingFiles] = useState(false);
  const [selectedFileId, setSelectedFileId] = useState<number | null>(null);
  const [queuing, setQueuing] = useState(false);
  const [message, setMessage] = useState<{ kind: 'ok' | 'err'; text: string } | null>(null);

  const refreshHealth = async () => {
    setCheckingHealth(true);
    try {
      const h = await api.vsrHealth();
      setHealth(h);
    } catch {
      setHealth(null);
    } finally {
      setCheckingHealth(false);
    }
  };

  useEffect(() => {
    api.getSettings()
      .then((s) => {
        setSidecarUrl(s.vsr_sidecar_url || '');
      })
      .catch(() => {});
    refreshHealth();
  }, []);

  useEffect(() => {
    const t = setTimeout(() => {
      setLoadingFiles(true);
      api.searchLibraryFiles(query, 50)
        .then((list) => setFiles(list || []))
        .catch(() => setFiles([]))
        .finally(() => setLoadingFiles(false));
    }, 200);
    return () => clearTimeout(t);
  }, [query]);

  const handleSaveUrl = async (e: React.FormEvent) => {
    e.preventDefault();
    setSavingUrl(true);
    setMessage(null);
    try {
      const res = await api.updateSettings({ vsr_sidecar_url: sidecarUrl.trim() });
      setSidecarUrl(res.vsr_sidecar_url || '');
      await refreshHealth();
      setMessage({ kind: 'ok', text: 'Saved VSR sidecar URL.' });
    } catch (err) {
      setMessage({ kind: 'err', text: err instanceof Error ? err.message : 'Failed to save sidecar URL' });
    } finally {
      setSavingUrl(false);
    }
  };

  const handleEnqueue = async () => {
    if (!selectedFileId) return;
    setQueuing(true);
    setMessage(null);
    try {
      const res = await api.enqueueVSR(selectedFileId);
      setMessage({
        kind: 'ok',
        text: `Queued "${res.filename}" for subtitle detection & STTN removal (Job ${res.job_id.slice(0, 8)}).`,
      });
    } catch (err) {
      setMessage({ kind: 'err', text: err instanceof Error ? err.message : 'Failed to queue subtitle removal' });
    } finally {
      setQueuing(false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="flex items-center gap-2 text-base font-semibold text-white">
              <Eraser className="h-4 w-4 text-purple-400" />
              Burned-In Subtitle Removal (VSR)
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Uses <span className="text-neutral-200">YaoFANGUK/video-subtitle-remover</span> (Apache 2.0) with{' '}
              <span className="text-neutral-200">PaddleOCR</span> detection + <span className="text-neutral-200">STTN</span> (MIT) inpainting.
              Jobs verify burned-in subtitles exist first, fail early if none are detected, and are automatically bumped to the top of the queue.
            </p>
            <p className="mt-1.5 text-xs text-sky-300/90">
              Tip: You can install VSR directly on your remote nodes from{' '}
              <span className="font-medium text-sky-200">Settings → Nodes → Node Settings</span> (recommended for GPU nodes) instead of running a separate sidecar container.
            </p>
          </div>
          {health && (
            <span
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium ${
                health.reachable || health.node_vsr_ready
                  ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                  : health.node_vsr_enabled
                    ? 'border-sky-500/30 bg-sky-500/10 text-sky-300'
                    : 'border-neutral-700 bg-neutral-900 text-neutral-400'
              }`}
            >
              <span
                className={`h-2 w-2 rounded-full ${
                  health.reachable || health.node_vsr_ready
                    ? 'bg-emerald-400'
                    : health.node_vsr_enabled
                      ? 'bg-sky-400'
                      : 'bg-neutral-500'
                }`}
              />
              {health.reachable
                ? `Connected (${health.details?.model?.toUpperCase() || 'STTN'} · ${health.details?.device || 'cpu'})`
                : health.node_vsr_ready
                  ? 'Remote Node VSR Ready'
                  : health.node_vsr_enabled
                    ? 'Remote Node VSR Installing...'
                    : health.configured
                      ? 'Sidecar Unreachable'
                      : 'Not Configured'}
            </span>
          )}
        </div>

        <form onSubmit={handleSaveUrl} className="mt-4 flex flex-wrap items-center gap-2">
          <input
            type="url"
            value={sidecarUrl}
            onChange={(e) => setSidecarUrl(e.target.value)}
            placeholder="http://squisharr-vsr:8090"
            className="min-w-[260px] flex-1 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs text-white placeholder-neutral-600 focus:border-sky-500 focus:outline-none"
          />
          <button
            type="submit"
            disabled={savingUrl}
            className="rounded-lg bg-sky-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
          >
            {savingUrl ? 'Saving...' : 'Save URL'}
          </button>
          <button
            type="button"
            onClick={refreshHealth}
            disabled={checkingHealth}
            className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-neutral-900 px-3 py-2 text-xs font-medium text-neutral-300 hover:bg-neutral-800"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${checkingHealth ? 'animate-spin' : ''}`} />
            Test
          </button>
        </form>
      </div>

      <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h3 className="text-sm font-semibold text-white">Select Library File</h3>
            <p className="text-xs text-neutral-400">
              Search any scanned file in your libraries and queue a special subtitle-removal job.
            </p>
          </div>
          <button
            type="button"
            disabled={!selectedFileId || queuing}
            onClick={handleEnqueue}
            className="inline-flex items-center gap-2 rounded-lg bg-purple-600 px-4 py-2 text-xs font-semibold text-white hover:bg-purple-500 disabled:cursor-not-allowed disabled:opacity-40"
          >
            {queuing ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Eraser className="h-3.5 w-3.5" />}
            Queue Subtitle Removal
          </button>
        </div>

        {message && (
          <div
            className={`mt-3 flex items-center gap-2 rounded-lg border px-3 py-2 text-xs ${
              message.kind === 'ok'
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                : 'border-rose-500/30 bg-rose-500/10 text-rose-300'
            }`}
          >
            {message.kind === 'ok' ? <CheckCircle2 className="h-4 w-4 shrink-0" /> : <AlertCircle className="h-4 w-4 shrink-0" />}
            <span>{message.text}</span>
          </div>
        )}

        <div className="relative mt-4">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-3.5 w-3.5 text-neutral-500" />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search library files by name or path..."
            className="w-full rounded-lg border border-neutral-800 bg-black py-2 pl-9 pr-3 text-xs text-white placeholder-neutral-600 focus:border-sky-500 focus:outline-none"
          />
        </div>

        <div className="mt-3 max-h-80 overflow-y-auto rounded-lg border border-neutral-800/80 bg-black/50 divide-y divide-neutral-900">
          {loadingFiles ? (
            <div className="p-4 text-center text-xs text-neutral-500">Searching files...</div>
          ) : files.length === 0 ? (
            <div className="p-4 text-center text-xs text-neutral-500">No matching library files found.</div>
          ) : (
            files.map((f) => {
              const selected = selectedFileId === f.id;
              return (
                <button
                  key={f.id}
                  type="button"
                  onClick={() => setSelectedFileId(f.id)}
                  className={`flex w-full items-center justify-between gap-3 px-3 py-2 text-left text-xs transition-colors ${
                    selected ? 'bg-purple-500/15 text-white' : 'text-neutral-300 hover:bg-neutral-900/70'
                  }`}
                >
                  <div className="min-w-0 flex-1">
                    <div className="truncate font-medium">{f.filename}</div>
                    <div className="truncate font-mono text-[10px] text-neutral-500">{f.path}</div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2 text-[11px] text-neutral-400">
                    <span className="rounded bg-neutral-900 px-1.5 py-0.5">{f.library_name || `Lib ${f.library_id}`}</span>
                    <span className="font-mono">{formatBytes(f.size_bytes)}</span>
                  </div>
                </button>
              );
            })
          )}
        </div>
      </div>
    </div>
  );
}
