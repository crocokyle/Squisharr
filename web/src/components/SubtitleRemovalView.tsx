import { useEffect, useRef, useState } from 'react';
import { CheckCircle2, Crop, Eraser, Loader2, RefreshCw, Search, AlertCircle, X, Zap } from 'lucide-react';
import { api, formatBytes } from '../api';

interface NormRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

function formatNormRect(r: NormRect): string {
  return `${r.x.toFixed(4)},${r.y.toFixed(4)},${r.w.toFixed(4)},${r.h.toFixed(4)}`;
}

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
  const [selectedFileIds, setSelectedFileIds] = useState<Set<number>>(() => new Set());
  const [regionsByFile, setRegionsByFile] = useState<Record<number, NormRect>>({});
  const [regionTarget, setRegionTarget] = useState<LibraryFileItem | null>(null);
  const [draftRect, setDraftRect] = useState<NormRect | null>(null);
  const [dragStart, setDragStart] = useState<{ x: number; y: number } | null>(null);
  const [applyToSelected, setApplyToSelected] = useState(false);
  const [streamMode, setStreamMode] = useState<'native' | 'remux' | 'transcode'>('native');
  const [compatLoading, setCompatLoading] = useState(false);
  const [videoErr, setVideoErr] = useState('');
  const videoBoxRef = useRef<HTMLDivElement | null>(null);
  const [showHeavyConfirm, setShowHeavyConfirm] = useState(false);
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

  const toggleFile = (id: number) => {
    setSelectedFileIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) {
        next.delete(id);
      } else {
        next.add(id);
      }
      return next;
    });
  };

  const allVisibleSelected = files.length > 0 && files.every((f) => selectedFileIds.has(f.id));

  const handleToggleSelectAll = () => {
    setSelectedFileIds((prev) => {
      const next = new Set(prev);
      if (allVisibleSelected) {
        for (const f of files) next.delete(f.id);
      } else {
        for (const f of files) next.add(f.id);
      }
      return next;
    });
  };

  const handleEnqueue = async () => {
    const ids = Array.from(selectedFileIds);
    if (ids.length === 0) return;
    setQueuing(true);
    setMessage(null);
    let okCount = 0;
    let lastRes: { job_id: string; file_id: number; filename: string } | null = null;
    const errors: string[] = [];
    for (const id of ids) {
      try {
        const reg = regionsByFile[id];
        lastRes = await api.enqueueVSR(id, reg ? formatNormRect(reg) : undefined);
        okCount++;
      } catch (err) {
        errors.push(err instanceof Error ? err.message : 'Failed to queue');
      }
    }
    setQueuing(false);
    if (okCount > 0 && errors.length === 0) {
      setSelectedFileIds(new Set());
      if (okCount === 1 && lastRes) {
        setMessage({
          kind: 'ok',
          text: `Queued "${lastRes.filename}" for subtitle removal (Job ${lastRes.job_id.slice(0, 8)}).`,
        });
      } else {
        setMessage({
          kind: 'ok',
          text: `Queued ${okCount} files for subtitle removal.`,
        });
      }
    } else if (okCount > 0) {
      setMessage({
        kind: 'err',
        text: `Queued ${okCount} file(s); ${errors.length} failed (${errors[0]}).`,
      });
    } else {
      setMessage({ kind: 'err', text: errors[0] || 'Failed to queue subtitle removal' });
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
              <span className="rounded-full border border-amber-500/40 bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-amber-300">
                Beta
              </span>
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Uses <span className="text-neutral-200">PaddleOCR</span> (Apache 2.0) detection +{' '}
              <span className="text-neutral-200">RAFT</span> (BSD-3) optical flow +{' '}
              <span className="text-neutral-200">LaMa</span> (Apache 2.0) inpainting.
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
            <h3 className="text-sm font-semibold text-white">Select Library Files</h3>
            <p className="text-xs text-neutral-400">
              Search any scanned files in your libraries and queue subtitle-removal jobs.
            </p>
          </div>
          <button
            type="button"
            disabled={selectedFileIds.size === 0 || queuing}
            onClick={() => setShowHeavyConfirm(true)}
            className="inline-flex items-center gap-2 rounded-lg bg-purple-600 px-4 py-2 text-xs font-semibold text-white hover:bg-purple-500 disabled:cursor-not-allowed disabled:opacity-40"
          >
            {queuing ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Eraser className="h-3.5 w-3.5" />}
            {selectedFileIds.size > 1
              ? `Queue Subtitle Removal (${selectedFileIds.size})`
              : 'Queue Subtitle Removal'}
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

        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={files.length === 0 || loadingFiles}
              onClick={handleToggleSelectAll}
              className="rounded-md border border-neutral-800 bg-neutral-900 px-2.5 py-1 text-[11px] font-medium text-neutral-200 hover:bg-neutral-800 disabled:opacity-40"
            >
              {allVisibleSelected ? `Deselect All (${files.length})` : `Select All (${files.length})`}
            </button>
            {selectedFileIds.size > 0 && (
              <button
                type="button"
                onClick={() => setSelectedFileIds(new Set())}
                className="rounded-md border border-neutral-800 bg-black px-2 py-1 text-[11px] text-neutral-400 hover:text-neutral-200"
              >
                Clear
              </button>
            )}
          </div>
          <span className="text-[11px] text-neutral-400">
            {selectedFileIds.size} selected
          </span>
        </div>

        <div className="mt-2 max-h-80 overflow-y-auto rounded-lg border border-neutral-800/80 bg-black/50 divide-y divide-neutral-900">
          {loadingFiles ? (
            <div className="p-4 text-center text-xs text-neutral-500">Searching files...</div>
          ) : files.length === 0 ? (
            <div className="p-4 text-center text-xs text-neutral-500">No matching library files found.</div>
          ) : (
            files.map((f) => {
              const selected = selectedFileIds.has(f.id);
              const hasRegion = Boolean(regionsByFile[f.id]);
              return (
                <div
                  key={f.id}
                  className={`flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs transition-colors ${
                    selected ? 'bg-purple-500/15 text-white' : 'text-neutral-300 hover:bg-neutral-900/70'
                  }`}
                >
                  <button
                    type="button"
                    onClick={() => toggleFile(f.id)}
                    className="flex min-w-0 flex-1 items-center gap-3 text-left"
                  >
                    <input
                      type="checkbox"
                      checked={selected}
                      readOnly
                      tabIndex={-1}
                      className="h-3.5 w-3.5 shrink-0 accent-purple-500 pointer-events-none"
                    />
                    <div className="min-w-0 flex-1">
                      <div className="truncate font-medium">{f.filename}</div>
                      <div className="truncate font-mono text-[10px] text-neutral-500">{f.path}</div>
                    </div>
                  </button>
                  <div className="flex shrink-0 items-center gap-2 text-[11px] text-neutral-400">
                    <button
                      type="button"
                      onClick={() => {
                        setRegionTarget(f);
                        setDraftRect(regionsByFile[f.id] || null);
                        setDragStart(null);
                        setApplyToSelected(false);
                        setStreamMode('native');
                        setCompatLoading(false);
                        setVideoErr('');
                      }}
                      className={`inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] font-medium transition-colors ${
                        hasRegion
                          ? 'border-purple-500/40 bg-purple-500/15 text-purple-200 hover:bg-purple-500/25'
                          : 'border-neutral-800 bg-neutral-900 text-neutral-300 hover:bg-neutral-800'
                      }`}
                      title="Draw subtitle region box on video frame"
                    >
                      <Crop className="h-3 w-3" />
                      {hasRegion ? 'Region Set' : 'Draw Region'}
                    </button>
                    <span className="rounded bg-neutral-900 px-1.5 py-0.5">{f.library_name || `Lib ${f.library_id}`}</span>
                    <span className="font-mono">{formatBytes(f.size_bytes)}</span>
                  </div>
                </div>
              );
            })
          )}
        </div>
      </div>

      {regionTarget && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/85 p-4 backdrop-blur-sm"
          role="dialog"
          aria-modal="true"
          aria-label="Draw Subtitle Region"
          onClick={() => setRegionTarget(null)}
        >
          <div
            className="w-full max-w-4xl rounded-xl border border-neutral-800 bg-neutral-950 p-4 shadow-2xl space-y-3"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <h3 className="flex items-center gap-2 truncate text-sm font-semibold text-white">
                  <Crop className="h-4 w-4 text-purple-400" />
                  Draw Subtitle Region — {regionTarget.filename}
                </h3>
                <p className="mt-0.5 text-xs text-neutral-400">
                  Scrub to a frame with subtitles, then click and drag a box over the area where subtitles appear.
                </p>
              </div>
              <button
                type="button"
                onClick={() => setRegionTarget(null)}
                aria-label="Close Region Drawer"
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
                <div className="flex justify-center rounded-lg bg-black/90 p-1">
                  <div ref={videoBoxRef} className="relative inline-block max-w-full select-none">
                    <video
                      key={`${regionTarget.id}-${streamMode}`}
                      src={
                        streamMode === 'native'
                          ? `/api/files/${regionTarget.id}/stream`
                          : streamMode === 'remux'
                            ? `/api/files/${regionTarget.id}/stream?compat=1&hevc=1`
                            : `/api/files/${regionTarget.id}/stream?compat=1`
                      }
                      controls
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
                      className="block max-h-[65vh] max-w-full rounded-lg bg-black"
                    />
                    <div
                      className="absolute inset-x-0 top-0 bottom-11 cursor-crosshair"
                      onPointerDown={(e) => {
                        const el = videoBoxRef.current;
                        if (!el) return;
                        e.currentTarget.setPointerCapture(e.pointerId);
                        const rect = el.getBoundingClientRect();
                        const x = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
                        const y = Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height));
                        setDragStart({ x, y });
                        setDraftRect({ x, y, w: 0, h: 0 });
                      }}
                      onPointerMove={(e) => {
                        if (!dragStart) return;
                        const el = videoBoxRef.current;
                        if (!el) return;
                        const rect = el.getBoundingClientRect();
                        const cx = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
                        const cy = Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height));
                        setDraftRect({
                          x: Math.min(dragStart.x, cx),
                          y: Math.min(dragStart.y, cy),
                          w: Math.abs(cx - dragStart.x),
                          h: Math.abs(cy - dragStart.y),
                        });
                      }}
                      onPointerUp={() => {
                        setDragStart(null);
                        setDraftRect((prev) => (prev && prev.w >= 0.02 && prev.h >= 0.02 ? prev : null));
                      }}
                    />
                    {draftRect && draftRect.w > 0 && draftRect.h > 0 && (
                      <div
                        className="pointer-events-none absolute rounded border-2 border-dashed border-purple-400 bg-purple-500/20 shadow-[0_0_0_1px_rgba(0,0,0,0.6)]"
                        style={{
                          left: `${draftRect.x * 100}%`,
                          top: `${draftRect.y * 100}%`,
                          width: `${draftRect.w * 100}%`,
                          height: `${draftRect.h * 100}%`,
                        }}
                      />
                    )}
                  </div>
                </div>
              </div>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
              <div className="flex items-center gap-3 text-xs text-neutral-400">
                {draftRect ? (
                  <span className="font-mono text-purple-300">
                    Box: {Math.round(draftRect.x * 100)}%, {Math.round(draftRect.y * 100)}% ({Math.round(draftRect.w * 100)}% × {Math.round(draftRect.h * 100)}%)
                  </span>
                ) : (
                  <span>No custom region (auto-detect full frame)</span>
                )}
                {selectedFileIds.size > 1 && (
                  <label className="inline-flex cursor-pointer items-center gap-1.5 text-neutral-300">
                    <input
                      type="checkbox"
                      checked={applyToSelected}
                      onChange={(e) => setApplyToSelected(e.target.checked)}
                      className="h-3.5 w-3.5 accent-purple-500"
                    />
                    Apply to all {selectedFileIds.size} selected
                  </label>
                )}
              </div>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => setDraftRect(null)}
                  className="rounded-lg border border-neutral-800 bg-neutral-900 px-3 py-1.5 text-xs font-medium text-neutral-300 hover:bg-neutral-800"
                >
                  Clear Box
                </button>
                <button
                  type="button"
                  onClick={() => {
                    const targetIds = applyToSelected && selectedFileIds.size > 0
                      ? Array.from(selectedFileIds)
                      : [regionTarget.id];
                    setRegionsByFile((prev) => {
                      const next = { ...prev };
                      for (const id of targetIds) {
                        if (draftRect) {
                          next[id] = draftRect;
                        } else {
                          delete next[id];
                        }
                      }
                      return next;
                    });
                    setRegionTarget(null);
                  }}
                  className="rounded-lg bg-purple-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-purple-500"
                >
                  Save Region
                </button>
              </div>
            </div>
          </div>
        </div>
      )}

      {showHeavyConfirm && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/80 p-4 backdrop-blur-sm"
          role="dialog"
          aria-modal="true"
          aria-label="Heavy compute warning"
        >
          <div className="w-full max-w-md rounded-xl border border-amber-500/40 bg-neutral-950 p-5 shadow-2xl space-y-4">
            <div className="flex items-start gap-3">
              <div className="rounded-lg bg-amber-500/15 p-2 text-amber-300">
                <Zap className="h-5 w-5" />
              </div>
              <div>
                <h4 className="text-sm font-semibold text-white">FYI, this is heavy, man.</h4>
                <p className="mt-1 text-xs leading-relaxed text-neutral-300">
                  There&apos;s that word again — <span className="italic text-amber-200">&ldquo;heavy.&rdquo;</span>{' '}
                  AI subtitle removal (PaddleOCR + RAFT + LaMa) takes serious 1.21-gigawatt compute and can keep your GPU/CPU busy for a while on{' '}
                  <span className="font-semibold text-white">
                    {selectedFileIds.size === 1 ? 'this file' : `these ${selectedFileIds.size} files`}
                  </span>
                  .
                </p>
              </div>
            </div>
            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                onClick={() => setShowHeavyConfirm(false)}
                className="rounded-lg border border-neutral-800 bg-neutral-900 px-3.5 py-1.5 text-xs font-medium text-neutral-300 hover:bg-neutral-800"
              >
                Nevermind
              </button>
              <button
                type="button"
                onClick={() => {
                  setShowHeavyConfirm(false);
                  void handleEnqueue();
                }}
                className="inline-flex items-center gap-1.5 rounded-lg bg-amber-500 px-4 py-1.5 text-xs font-semibold text-black hover:bg-amber-400"
              >
                <Zap className="h-3.5 w-3.5" />
                Send It
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
