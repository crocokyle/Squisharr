import { useEffect, useState } from 'react';
import { Code2, Download, FileText, RefreshCw, Activity, Cpu, RotateCcw } from 'lucide-react';

interface AutoScalePoolSnapshot {
  target: number;
  learned_cap: number;
  learned_age_sec?: number;
  burn_ema: Record<string, number>;
}

interface PairArmStats {
  active_gpu: number;
  active_cpu: number;
  samples: number;
  total_burn_ema: number;
  gpu_burn_ema: number;
  cpu_burn_ema: number;
  io_wait_ema: number;
  last_seen: string;
}

interface AutoScaleNodeSnapshot {
  node_id: string;
  hostname?: string;
  initialized: boolean;
  target: { gpu: number; cpu: number; io: number };
  gpu: AutoScalePoolSnapshot;
  cpu: AutoScalePoolSnapshot;
  io: AutoScalePoolSnapshot;
  pair_arms?: PairArmStats[];
  hypothetical_best?: PairArmStats;
  updated_at?: string;
}

interface AutoScaleResponse {
  intelligent_queuing: boolean;
  constants: {
    scale_up_cooldown_sec: number;
    scale_down_cooldown_sec: number;
    burn_reprobe_ttl_sec: number;
    burn_min_gain_ratio: number;
  };
  nodes: AutoScaleNodeSnapshot[];
}

interface SignatureStatus {
  active: boolean;
  done: boolean;
  available: boolean;
  processed: number;
  total: number;
  unique_count: number;
  generated_at?: string;
  error?: string;
}

export function DeveloperView() {
  const [sigStatus, setSigStatus] = useState<SignatureStatus | null>(null);
  const [sigBusy, setSigBusy] = useState(false);
  const [sigErr, setSigErr] = useState('');

  const [logsLoading, setLogsLoading] = useState(false);
  const [logsErr, setLogsErr] = useState('');
  const [logsInfo, setLogsInfo] = useState('');

  const [pprofBusy, setPprofBusy] = useState(false);
  const [pprofInfo, setPprofInfo] = useState('');
  const [pprofErr, setPprofErr] = useState('');

  const [autoScale, setAutoScale] = useState<AutoScaleResponse | null>(null);
  const [autoScaleBusy, setAutoScaleBusy] = useState(false);
  const [autoScaleErr, setAutoScaleErr] = useState('');

  const fetchAutoScale = async () => {
    setAutoScaleErr('');
    try {
      const res = await fetch('/api/dev/autoscale');
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      setAutoScale((await res.json()) as AutoScaleResponse);
    } catch (err) {
      setAutoScaleErr(err instanceof Error ? err.message : 'Failed to load auto-scaler state');
    }
  };

  const fetchSigStatus = async () => {
    try {
      const res = await fetch('/api/dev/library-signatures/status');
      if (!res.ok) return;
      const st = (await res.json()) as SignatureStatus;
      setSigStatus(st);
      if (st.error) setSigErr(st.error);
    } catch {
      // ignore transient poll errors
    }
  };

  useEffect(() => {
    void fetchSigStatus();
    void fetchAutoScale();
  }, []);

  useEffect(() => {
    if (!sigStatus?.active) return;
    const t = setInterval(() => {
      void fetchSigStatus();
    }, 250);
    return () => clearInterval(t);
  }, [sigStatus?.active]);

  const triggerDownload = (filename: string, content: string, mimeType: string) => {
    const blob = new Blob([content], { type: mimeType });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  };

  const handleGenerateSignatures = async () => {
    setSigErr('');
    setSigBusy(true);
    try {
      const res = await fetch('/api/dev/library-signatures/generate', { method: 'POST' });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || `HTTP ${res.status}`);
      }
      const st = (await res.json()) as SignatureStatus;
      setSigStatus(st);
    } catch (err) {
      setSigErr(err instanceof Error ? err.message : 'Failed to start signature generation');
    } finally {
      setSigBusy(false);
    }
  };

  const handleExportSignatures = async () => {
    setSigErr('');
    setSigBusy(true);
    try {
      const res = await fetch('/api/dev/library-signatures?download=1');
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || `HTTP ${res.status}`);
      }
      const text = await res.text();
      triggerDownload('squisharr-library-signatures.json', text, 'application/json');
    } catch (err) {
      setSigErr(err instanceof Error ? err.message : 'Failed to read generated signatures');
    } finally {
      setSigBusy(false);
    }
  };

  const handleExportFailureLogs = async () => {
    setLogsErr('');
    setLogsInfo('');
    setLogsLoading(true);
    try {
      const res = await fetch('/api/dev/failure-logs');
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || `HTTP ${res.status}`);
      }
      const text = await res.text();
      triggerDownload('squisharr-failure-logs.txt', text, 'text/plain;charset=utf-8');
      const match = text.match(/^# Total Failures:\s*(\d+)/m);
      setLogsInfo(match ? `Exported ${match[1]} failure log(s) into a single file.` : 'Failure logs exported.');
    } catch (err) {
      setLogsErr(err instanceof Error ? err.message : 'Failed to export failure logs');
    } finally {
      setLogsLoading(false);
    }
  };

  const handleDownloadPprofBundle = async () => {
    setPprofErr('');
    setPprofInfo('');
    setPprofBusy(true);
    try {
      const res = await fetch('/api/dev/pprof/bundle');
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const text = await res.text();
      triggerDownload('squisharr-server-profile.txt', text, 'text/plain;charset=utf-8');
      setPprofInfo('Downloaded squisharr-server-profile.txt (runtime, goroutines, heap, and 10s CPU profile).');
    } catch (err) {
      setPprofErr(err instanceof Error ? err.message : 'Failed to capture profile');
    } finally {
      setPprofBusy(false);
    }
  };

  const isGenerating = Boolean(sigStatus?.active);
  const sigPct =
    sigStatus && sigStatus.total > 0
      ? Math.min(100, Math.round((sigStatus.processed / sigStatus.total) * 100))
      : 0;

  return (
    <div className="space-y-6">
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <Code2 className="h-4 w-4 text-sky-400" />
              Unique Library Signatures
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Generates and caches un-obfuscated <span className="font-mono text-neutral-200">ffprobe</span> stream and container signatures
              deduplicated across all libraries so Export reads directly from disk.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={isGenerating || sigBusy}
              onClick={handleGenerateSignatures}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 px-3.5 py-1.5 text-xs font-semibold text-black hover:bg-sky-400 disabled:opacity-50"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${isGenerating ? 'animate-spin' : ''}`} />
              {isGenerating ? 'Generating...' : sigStatus?.available ? 'Regenerate Signatures' : 'Generate Signatures'}
            </button>
            <button
              type="button"
              disabled={!sigStatus?.available || isGenerating || sigBusy}
              onClick={handleExportSignatures}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-40"
            >
              <Download className="h-3.5 w-3.5 text-sky-400" />
              Export Signatures (.json)
            </button>
          </div>
        </div>

        {isGenerating && sigStatus && (
          <div className="space-y-1.5 rounded-lg border border-neutral-800/80 bg-black/60 p-3">
            <div className="flex items-center justify-between text-xs text-neutral-300">
              <span>Generating unique library signatures...</span>
              <span className="font-mono text-neutral-400">
                {sigStatus.total > 0
                  ? `${sigStatus.processed} / ${sigStatus.total} files (${sigPct}%)`
                  : 'Preparing...'}
              </span>
            </div>
            <div
              className="h-2 w-full overflow-hidden rounded-full bg-neutral-800"
              role="progressbar"
              aria-label="Signature generation progress"
              aria-valuenow={sigPct}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div
                className="h-full rounded-full bg-sky-500 transition-all duration-200"
                style={{ width: `${sigStatus.total > 0 ? sigPct : 100}%` }}
              />
            </div>
          </div>
        )}

        {!isGenerating && sigStatus?.available && (
          <p className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-neutral-300">
            Ready: <span className="font-mono font-semibold text-sky-300">{sigStatus.unique_count}</span> unique signature(s) across{' '}
            <span className="font-mono font-semibold text-white">{sigStatus.total}</span> probed media file(s)
            {sigStatus.generated_at ? ` · generated ${new Date(sigStatus.generated_at).toLocaleString()}` : ''}.
          </p>
        )}
        {sigErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{sigErr}</p>}
      </section>

      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <FileText className="h-4 w-4 text-rose-400" />
              Export All Failure Logs
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Combines every failed job&apos;s metadata, FFmpeg command, error summary, and full execution log into a single{' '}
              <span className="font-mono text-neutral-200">.txt</span> file.
            </p>
          </div>
          <button
            type="button"
            disabled={logsLoading}
            onClick={handleExportFailureLogs}
            className="inline-flex items-center gap-1.5 rounded-lg bg-rose-500/20 px-3.5 py-1.5 text-xs font-semibold text-rose-200 hover:bg-rose-500/30 disabled:opacity-50"
          >
            <Download className="h-3.5 w-3.5" />
            {logsLoading ? 'Exporting...' : 'Export Failure Logs (.txt)'}
          </button>
        </div>
        {logsInfo && (
          <p className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-emerald-300">
            {logsInfo}
          </p>
        )}
        {logsErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{logsErr}</p>}
      </section>

      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <Activity className="h-4 w-4 text-amber-400" />
              Server Profiling (pprof)
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Captures runtime memory stats, goroutine stacks, heap allocations, and a 10-second CPU profile into a single{' '}
              <span className="font-mono text-neutral-200">.txt</span> file.
            </p>
          </div>
          <button
            type="button"
            disabled={pprofBusy}
            onClick={handleDownloadPprofBundle}
            className="inline-flex items-center gap-1.5 rounded-lg bg-amber-500/20 px-3.5 py-1.5 text-xs font-semibold text-amber-200 hover:bg-amber-500/30 disabled:opacity-50"
          >
            <Download className="h-3.5 w-3.5" />
            {pprofBusy ? 'Sampling 10s...' : 'Capture Server Profile (.txt)'}
          </button>
        </div>
        {pprofInfo && (
          <p className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-emerald-300">
            {pprofInfo}
          </p>
        )}
        {pprofErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{pprofErr}</p>}
      </section>

      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <Cpu className="h-4 w-4 text-emerald-400" />
              Auto-Scaler / Bandit Weights
            </h2>
            <p className="mt-1 text-xs text-neutral-400">
              Persisted per-node worker targets, knee-detection caps, and burn-rate EMA curves by concurrency level.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => void fetchAutoScale()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs font-semibold text-neutral-200 hover:border-neutral-700"
            >
              <RefreshCw className="h-3.5 w-3.5" />
              Refresh
            </button>
            <button
              type="button"
              onClick={() => {
                if (autoScale) {
                  triggerDownload('squisharr-autoscale-weights.json', JSON.stringify(autoScale, null, 2), 'application/json');
                }
              }}
              disabled={!autoScale}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-500/20 px-3 py-1.5 text-xs font-semibold text-emerald-200 hover:bg-emerald-500/30 disabled:opacity-50"
            >
              <Download className="h-3.5 w-3.5" />
              Export JSON
            </button>
            <button
              type="button"
              disabled={autoScaleBusy}
              onClick={async () => {
                setAutoScaleBusy(true);
                setAutoScaleErr('');
                try {
                  const res = await fetch('/api/dev/autoscale/reset', { method: 'POST' });
                  if (!res.ok) throw new Error(`HTTP ${res.status}`);
                  await fetchAutoScale();
                } catch (err) {
                  setAutoScaleErr(err instanceof Error ? err.message : 'Failed to reset weights');
                } finally {
                  setAutoScaleBusy(false);
                }
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-rose-500/20 px-3 py-1.5 text-xs font-semibold text-rose-200 hover:bg-rose-500/30 disabled:opacity-50"
            >
              <RotateCcw className="h-3.5 w-3.5" />
              Reset Weights
            </button>
          </div>
        </div>

        {autoScaleErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{autoScaleErr}</p>}

        {autoScale && autoScale.nodes.length === 0 ? (
          <p className="rounded-lg border border-dashed border-neutral-800/80 px-3 py-4 text-center text-xs text-neutral-500">
            No auto-scaler samples recorded yet.
          </p>
        ) : (
          <div className="grid gap-3 md:grid-cols-2">
            {(autoScale?.nodes ?? []).map((n) => (
              <div key={n.node_id} className="rounded-lg border border-neutral-800/80 bg-black/50 p-3.5 space-y-2.5">
                <div className="flex items-center justify-between gap-2">
                  <div className="min-w-0">
                    <span className="text-xs font-semibold text-white">{n.hostname || n.node_id}</span>
                    {n.hostname && n.hostname !== n.node_id && (
                      <span className="ml-2 font-mono text-[11px] text-neutral-500">{n.node_id}</span>
                    )}
                  </div>
                  <span className="font-mono text-[11px] text-sky-300">
                    Target {n.target.gpu}G / {n.target.cpu}C / {n.target.io}I
                  </span>
                </div>
                {(['gpu', 'cpu', 'io'] as const).map((poolKey) => {
                  const p = n[poolKey];
                  const entries = Object.entries(p.burn_ema || {}).sort((a, b) => Number(a[0]) - Number(b[0]));
                  if (entries.length === 0 && p.learned_cap === 0) return null;
                  return (
                    <div key={poolKey} className="rounded border border-neutral-800/60 bg-neutral-950/70 px-2.5 py-2 text-[11px]">
                      <div className="flex items-center justify-between text-neutral-300">
                        <span className="font-semibold uppercase">{poolKey}</span>
                        <span className="text-neutral-400">
                          target={p.target}
                          {p.learned_cap > 0 ? ` · knee=${p.learned_cap} (${Math.round(p.learned_age_sec ?? 0)}s ago)` : ''}
                        </span>
                      </div>
                      {entries.length > 0 && (
                        <div className="mt-1 flex flex-wrap gap-2 font-mono text-neutral-400">
                          {entries.map(([w, val], idx) => {
                            const prevVal = idx > 0 ? entries[idx - 1][1] : 0;
                            const deltaPct = prevVal > 0 ? ((val - prevVal) / prevVal) * 100 : null;
                            return (
                              <span key={w} className="rounded bg-black px-1.5 py-0.5">
                                {w}w: {val.toFixed(1)}
                                {deltaPct !== null && (
                                  <span className={deltaPct >= 8 ? 'text-emerald-400' : 'text-amber-400'}>
                                    {' '}({deltaPct >= 0 ? '+' : ''}{deltaPct.toFixed(1)}%)
                                  </span>
                                )}
                              </span>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  );
                })}
                {(n.pair_arms?.length ?? 0) > 0 && (
                  <div className="rounded border border-neutral-800/60 bg-neutral-950/70 px-2.5 py-2 text-[11px] space-y-1.5">
                    <div className="flex flex-wrap items-center justify-between gap-2 text-neutral-300">
                      <span className="font-semibold">Empirical (G, C) Arms</span>
                      {n.hypothetical_best && (
                        <span className="font-mono text-emerald-400">
                          Best: {n.hypothetical_best.active_gpu}G+{n.hypothetical_best.active_cpu}C ({n.hypothetical_best.total_burn_ema.toFixed(1)}x)
                        </span>
                      )}
                    </div>
                    <div className="flex flex-wrap gap-1.5 font-mono text-neutral-400">
                      {(n.pair_arms ?? []).map((arm) => {
                        const isBest =
                          n.hypothetical_best &&
                          arm.active_gpu === n.hypothetical_best.active_gpu &&
                          arm.active_cpu === n.hypothetical_best.active_cpu;
                        return (
                          <span
                            key={`${arm.active_gpu}G+${arm.active_cpu}C`}
                            className={`rounded px-1.5 py-0.5 ${isBest ? 'bg-emerald-500/15 text-emerald-300 border border-emerald-500/30' : 'bg-black'}`}
                          >
                            {arm.active_gpu}G+{arm.active_cpu}C: {arm.total_burn_ema.toFixed(1)}x (n={arm.samples}, io={arm.io_wait_ema.toFixed(0)}%)
                          </span>
                        );
                      })}
                    </div>
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
