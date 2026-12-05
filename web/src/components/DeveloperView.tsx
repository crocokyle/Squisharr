import { useEffect, useState } from 'react';
import { Code2, Download, FileText, Copy, Check, RefreshCw, Activity } from 'lucide-react';
import { copyToClipboard } from '../utils/clipboard';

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
  const [copiedSigs, setCopiedSigs] = useState(false);

  const [logsLoading, setLogsLoading] = useState(false);
  const [logsErr, setLogsErr] = useState('');
  const [logsInfo, setLogsInfo] = useState('');

  const [pprofBusy, setPprofBusy] = useState<'' | 'cpu' | 'heap' | 'goroutine'>('');
  const [pprofInfo, setPprofInfo] = useState('');
  const [pprofErr, setPprofErr] = useState('');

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

  const handleAccessSignatures = async (mode: 'download' | 'copy') => {
    setSigErr('');
    setSigBusy(true);
    try {
      const res = await fetch(mode === 'download' ? '/api/dev/library-signatures?download=1' : '/api/dev/library-signatures');
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || `HTTP ${res.status}`);
      }
      const text = await res.text();
      if (mode === 'copy') {
        if (await copyToClipboard(text)) {
          setCopiedSigs(true);
          setTimeout(() => setCopiedSigs(false), 2000);
        }
      } else {
        triggerDownload('squisharr-library-signatures.json', text, 'application/json');
      }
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

  const handleDownloadPprof = async (kind: 'cpu' | 'heap' | 'goroutine') => {
    setPprofErr('');
    setPprofInfo('');
    setPprofBusy(kind);
    try {
      const url =
        kind === 'cpu'
          ? '/api/dev/pprof/profile?seconds=10'
          : kind === 'heap'
            ? '/api/dev/pprof/heap'
            : '/api/dev/pprof/goroutine?debug=1';
      const filename =
        kind === 'cpu'
          ? 'squisharr-cpu-10s.pprof'
          : kind === 'heap'
            ? 'squisharr-heap.pprof'
            : 'squisharr-goroutines.txt';
      const res = await fetch(url);
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const blob = await res.blob();
      const objUrl = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = objUrl;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      URL.revokeObjectURL(objUrl);
      setPprofInfo(`Downloaded ${filename}.`);
    } catch (err) {
      setPprofErr(err instanceof Error ? err.message : 'Failed to capture profile');
    } finally {
      setPprofBusy('');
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
              deduplicated across all libraries so Copy JSON and Export read directly from disk.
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
              onClick={() => handleAccessSignatures('copy')}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-40"
            >
              {copiedSigs ? <Check className="h-3.5 w-3.5 text-emerald-400" /> : <Copy className="h-3.5 w-3.5 text-sky-400" />}
              {copiedSigs ? 'Copied' : 'Copy JSON'}
            </button>
            <button
              type="button"
              disabled={!sigStatus?.available || isGenerating || sigBusy}
              onClick={() => handleAccessSignatures('download')}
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
              Capture a 10-second Go CPU profile, heap allocation profile, or live goroutine stack dump. Inspect{' '}
              <span className="font-mono text-neutral-200">.pprof</span> files with{' '}
              <span className="font-mono text-neutral-200">go tool pprof -http=:8081 squisharr-cpu-10s.pprof</span>.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={pprofBusy !== ''}
              onClick={() => handleDownloadPprof('cpu')}
              className="inline-flex items-center gap-1.5 rounded-lg bg-amber-500/20 px-3.5 py-1.5 text-xs font-semibold text-amber-200 hover:bg-amber-500/30 disabled:opacity-50"
            >
              <Download className="h-3.5 w-3.5" />
              {pprofBusy === 'cpu' ? 'Sampling 10s...' : '10s CPU Profile (.pprof)'}
            </button>
            <button
              type="button"
              disabled={pprofBusy !== ''}
              onClick={() => handleDownloadPprof('goroutine')}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-50"
            >
              <Download className="h-3.5 w-3.5" />
              {pprofBusy === 'goroutine' ? 'Dumping...' : 'Goroutine Stacks (.txt)'}
            </button>
            <button
              type="button"
              disabled={pprofBusy !== ''}
              onClick={() => handleDownloadPprof('heap')}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-50"
            >
              <Download className="h-3.5 w-3.5" />
              {pprofBusy === 'heap' ? 'Downloading...' : 'Heap Profile (.pprof)'}
            </button>
          </div>
        </div>
        {pprofInfo && (
          <p className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs text-emerald-300">
            {pprofInfo}
          </p>
        )}
        {pprofErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{pprofErr}</p>}
      </section>
    </div>
  );
}
