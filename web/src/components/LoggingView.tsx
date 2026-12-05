import { useEffect, useState } from 'react';
import { FileText, Save } from 'lucide-react';
import { api, formatBytes, LoggingSettings } from '../api';

export function LoggingView() {
  const [settings, setSettings] = useState<LoggingSettings | null>(null);
  const [maxLogsDraft, setMaxLogsDraft] = useState<string>('3');
  const [saving, setSaving] = useState(false);
  const [statusMsg, setStatusMsg] = useState('');
  const [errMsg, setErrMsg] = useState('');

  useEffect(() => {
    api
      .getLoggingSettings()
      .then((res) => {
        setSettings(res);
        setMaxLogsDraft(String(res.max_logs_per_file));
      })
      .catch((err) => {
        setErrMsg(err instanceof Error ? err.message : 'Failed to load logging settings');
      });
  }, []);

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    const parsed = Number.parseInt(maxLogsDraft, 10);
    if (Number.isNaN(parsed) || parsed < 0) {
      setErrMsg('Max recent job logs per file must be 0 or greater.');
      return;
    }
    setSaving(true);
    setErrMsg('');
    setStatusMsg('');
    try {
      const res = await api.updateLoggingSettings({ max_logs_per_file: parsed });
      setSettings(res);
      setMaxLogsDraft(String(res.max_logs_per_file));
      setStatusMsg(
        res.pruned > 0
          ? `Saved. Pruned ${res.pruned} older job log${res.pruned === 1 ? '' : 's'}.`
          : 'Logging settings saved.',
      );
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to save logging settings');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-6">
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-5">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex items-start gap-3">
            <div className="rounded-lg bg-sky-500/15 p-2 text-sky-300">
              <FileText className="h-4 w-4" />
            </div>
            <div>
              <h2 className="text-sm font-semibold text-white">Logging &amp; Retention</h2>
              <p className="mt-0.5 text-xs text-neutral-400">
                Control how many compressed FFmpeg job logs are kept on disk for each media file.
              </p>
            </div>
          </div>
          {settings && (
            <div className="rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-right text-xs">
              <div className="font-mono font-semibold text-neutral-200">
                {settings.log_count} stored log{settings.log_count === 1 ? '' : 's'}
              </div>
              <div className="text-[11px] text-neutral-500">{formatBytes(settings.log_total_bytes)} on disk</div>
            </div>
          )}
        </div>

        <form onSubmit={handleSave} className="space-y-4">
          <div className="max-w-md space-y-1.5">
            <label htmlFor="logging-max-per-file" className="block text-xs font-medium text-neutral-200">
              Max recent job logs per file
            </label>
            <input
              id="logging-max-per-file"
              type="number"
              min={0}
              step={1}
              value={maxLogsDraft}
              onChange={(e) => setMaxLogsDraft(e.target.value)}
              className="w-32 rounded-lg border border-neutral-800 bg-black px-3 py-2 font-mono text-xs text-white focus:border-sky-500 focus:outline-none"
            />
            <p className="text-[11px] text-neutral-500">
              Default is 3. Set to 0 for unlimited. Older log files are automatically pruned when new jobs complete, while job history records remain intact.
            </p>
          </div>

          {statusMsg && (
            <p className="rounded-lg bg-emerald-500/15 px-3 py-2 text-xs text-emerald-300">{statusMsg}</p>
          )}
          {errMsg && (
            <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{errMsg}</p>
          )}

          <div className="flex items-center gap-2 pt-1">
            <button
              type="submit"
              disabled={saving}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500/20 px-3.5 py-2 text-xs font-medium text-sky-300 hover:bg-sky-500/30 disabled:opacity-50"
            >
              <Save className="h-3.5 w-3.5" />
              {saving ? 'Saving...' : 'Save Settings'}
            </button>
          </div>
        </form>
      </section>
    </div>
  );
}
