import { useEffect, useState } from 'react';
import { ArrowUp, Folder, FolderOpen, Loader2, RefreshCw, X } from 'lucide-react';
import { api, BrowseResult } from '../api';

interface FileBrowserModalProps {
  open: boolean;
  nodeId?: string;
  nodeLabel?: string;
  initialPath?: string;
  title?: string;
  onSelect: (path: string) => void;
  onClose: () => void;
}

export function FileBrowserModal({
  open,
  nodeId = 'local',
  nodeLabel,
  initialPath = '',
  title = 'Browse Directory',
  onSelect,
  onClose,
}: FileBrowserModalProps) {
  const [data, setData] = useState<BrowseResult | null>(null);
  const [pathInput, setPathInput] = useState<string>(initialPath);
  const [loading, setLoading] = useState<boolean>(false);
  const [err, setErr] = useState<string>('');

  const loadPath = async (targetPath: string) => {
    setLoading(true);
    setErr('');
    try {
      const res = await api.browseFS(nodeId, targetPath);
      setData(res);
      setPathInput(res.current_path);
    } catch (e) {
      setErr(e instanceof Error ? e.message : 'Failed to browse directory');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (!open) return;
    setPathInput(initialPath);
    void loadPath(initialPath);
  }, [open, nodeId]);

  if (!open) return null;

  const canSelectCurrent = Boolean(data?.current_path || pathInput.trim());

  return (
    <div
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-[60] flex items-center justify-center bg-black/75 p-4"
      role="dialog"
      aria-modal="true"
      aria-label={title}
    >
      <div className="flex w-full max-w-lg flex-col rounded-xl border border-neutral-800 bg-neutral-950 shadow-2xl">
        <div className="flex items-center justify-between border-b border-neutral-800/80 px-5 py-3.5">
          <div className="flex items-center gap-2">
            <FolderOpen className="h-4 w-4 text-sky-400" />
            <h3 className="text-sm font-semibold text-white">{title}</h3>
            <span className="rounded bg-neutral-900 px-2 py-0.5 text-[11px] text-neutral-400">
              {nodeLabel || (nodeId === 'local' ? 'Server' : nodeId)}
              {data?.os ? ` (${data.os})` : ''}
            </span>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close File Browser"
            className="rounded-md p-1 text-neutral-400 hover:bg-neutral-900 hover:text-white"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="space-y-3 p-4">
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void loadPath(pathInput);
            }}
            className="flex items-center gap-2"
          >
            <button
              type="button"
              disabled={loading || !data || (data.parent_path === undefined && data.current_path === '')}
              onClick={() => data && void loadPath(data.parent_path ?? '')}
              title="Parent directory"
              aria-label="Parent directory"
              className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-neutral-800 bg-black text-neutral-300 hover:bg-neutral-900 disabled:opacity-40"
            >
              <ArrowUp className="h-3.5 w-3.5" />
            </button>
            <input
              type="text"
              aria-label="Current path"
              value={pathInput}
              onChange={(e) => setPathInput(e.target.value)}
              placeholder={data?.os === 'windows' ? 'Drives (e.g. C:\\)' : '/'}
              className="h-8 flex-1 rounded-lg border border-neutral-800 bg-black px-3 font-mono text-xs text-white placeholder:text-neutral-600 focus:border-sky-500 focus:outline-none"
            />
            <button
              type="submit"
              disabled={loading}
              className="inline-flex h-8 items-center gap-1 rounded-lg border border-neutral-800 bg-black px-2.5 text-xs text-neutral-300 hover:bg-neutral-900 disabled:opacity-40"
            >
              {loading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
              Go
            </button>
          </form>

          {err && (
            <div className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
              {err}
            </div>
          )}

          <div className="max-h-64 overflow-y-auto rounded-lg border border-neutral-800/80 bg-black/70 divide-y divide-neutral-900">
            {loading && !data ? (
              <div className="flex items-center justify-center gap-2 py-8 text-xs text-neutral-500">
                <Loader2 className="h-4 w-4 animate-spin" /> Loading directories...
              </div>
            ) : data && data.entries.length === 0 ? (
              <div className="py-8 text-center text-xs text-neutral-500">
                No subdirectories in this folder.
              </div>
            ) : (
              data?.entries.map((entry) => (
                <button
                  key={entry.path}
                  type="button"
                  onClick={() => void loadPath(entry.path)}
                  className="flex w-full items-center gap-2.5 px-3 py-2 text-left text-xs text-neutral-200 hover:bg-neutral-900/80"
                >
                  <Folder className="h-3.5 w-3.5 shrink-0 text-sky-400" />
                  <span className="truncate font-mono">{entry.name}</span>
                </button>
              ))
            )}
          </div>
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-neutral-800/80 px-5 py-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg bg-neutral-800 px-3 py-1.5 text-xs text-neutral-300 hover:bg-neutral-700"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!canSelectCurrent}
            onClick={() => {
              const chosen = (data?.current_path || pathInput).trim();
              if (chosen) {
                onSelect(chosen);
                onClose();
              }
            }}
            className="rounded-lg bg-sky-500 px-4 py-1.5 text-xs font-semibold text-black hover:bg-sky-400 disabled:opacity-40"
          >
            Select Folder
          </button>
        </div>
      </div>
    </div>
  );
}
