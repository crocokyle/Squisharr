import { useEffect, useState } from 'react';
import { FlaskConical, RefreshCw } from 'lucide-react';
import { api, formatBytes, Library, TargetProfile, TestSampleResult } from '../api';

export function TestMode() {
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [profiles, setProfiles] = useState<TargetProfile[]>([]);
  const [libraryId, setLibraryId] = useState<number>(0);
  const [profileId, setProfileId] = useState<number>(0);
  const [outputDir, setOutputDir] = useState<string>('/cache/test-output');
  const [seenIds, setSeenIds] = useState<number[]>([]);
  const [samples, setSamples] = useState<TestSampleResult[]>([]);
  const [sigStats, setSigStats] = useState<{ unique_signatures: number; probed_files: number } | null>(null);
  const [running, setRunning] = useState(false);
  const [errMsg, setErrMsg] = useState('');

  useEffect(() => {
    Promise.all([api.listLibraries(), api.listProfiles()]).then(([l, p]) => {
      setLibraries(l);
      setProfiles(p);
      if (l.length > 0) setLibraryId(l[0].id);
      if (p.length > 0) setProfileId(p[0].id);
    });
  }, []);

  useEffect(() => {
    if (!libraryId) {
      setSigStats(null);
      return;
    }
    api.testModeSignatures(libraryId).then(setSigStats).catch(() => setSigStats(null));
  }, [libraryId]);

  const runBatch = async (excludeIds: number[]) => {
    if (!libraryId || !outputDir) return;
    setRunning(true);
    setErrMsg('');
    try {
      const res = await api.runTestMode({
        library_id: libraryId,
        profile_id: profileId,
        output_dir: outputDir,
        exclude_file_ids: excludeIds,
      });
      setSamples(res.samples || []);
      setSeenIds([...excludeIds, ...(res.selected_file_ids || [])]);
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Test Mode failed');
    } finally {
      setRunning(false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-base font-semibold text-white">Smart Diverse Sampling (Test Mode)</h2>
            <p className="mt-1 text-xs text-neutral-400">
              Scans the selected library for unique feature signatures (container, codec, resolution, HDR, audio, subtitle) and automatically tests one file per unique signature into a custom folder without touching originals.
            </p>
          </div>
          {sigStats && (
            <div className="rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-right">
              <div className="text-lg font-bold text-sky-300">{sigStats.unique_signatures}</div>
              <div className="text-[11px] text-neutral-400">
                Unique Signatures ({sigStats.probed_files} probed files)
              </div>
            </div>
          )}
        </div>

        <div className="mt-4 grid gap-3 sm:grid-cols-3">
          <label className="text-xs text-neutral-300">
            Library
            <select value={libraryId} onChange={(e) => { setLibraryId(Number(e.target.value)); setSeenIds([]); }} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
              {libraries.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
            </select>
          </label>
          <label className="text-xs text-neutral-300">
            Target Profile
            <select value={profileId} onChange={(e) => setProfileId(Number(e.target.value))} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
              {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select>
          </label>
          <label className="text-xs text-neutral-300">
            Custom Output Folder
            <input value={outputDir} onChange={(e) => setOutputDir(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
          </label>
        </div>

        {errMsg && <p className="mt-3 rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{errMsg}</p>}

        <div className="mt-4 flex flex-wrap gap-3">
          <button
            disabled={running || !libraryId}
            onClick={() => runBatch([])}
            className="inline-flex items-center gap-2 rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-black hover:bg-sky-400 disabled:opacity-50"
          >
            <FlaskConical className="h-4 w-4" />
            {running ? 'Running Samples...' : 'Test Profile'}
          </button>
          {seenIds.length > 0 && (
            <button
              disabled={running}
              onClick={() => runBatch(seenIds)}
              className="inline-flex items-center gap-2 rounded-lg border border-neutral-800 bg-black px-4 py-2 text-sm font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-50"
            >
              <RefreshCw className="h-4 w-4" /> Re-roll Diverse Batch
            </button>
          )}
        </div>
      </div>

      {samples.length > 0 && (
        <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 overflow-hidden">
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="border-b border-neutral-800 bg-black text-xs uppercase text-neutral-400">
                <tr>
                  <th className="px-4 py-3">Input File</th>
                  <th className="px-4 py-3">Cluster Signature</th>
                  <th className="px-4 py-3">Original</th>
                  <th className="px-4 py-3">Output</th>
                  <th className="px-4 py-3">Time</th>
                  <th className="px-4 py-3">Command / Status</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-800/60">
                {samples.map((s) => (
                  <tr key={s.file_id}>
                    <td className="max-w-xs truncate px-4 py-3 font-medium text-neutral-200" title={s.input_path}>
                      {s.input_path}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-neutral-400">
                      {s.signature.container} · {s.signature.video_codec} · {s.signature.height_bucket} · {s.signature.dynamic_range}
                    </td>
                    <td className="px-4 py-3 text-neutral-300">{formatBytes(s.original_bytes)}</td>
                    <td className="px-4 py-3 text-emerald-400">{s.output_bytes ? formatBytes(s.output_bytes) : '—'}</td>
                    <td className="px-4 py-3 text-xs text-neutral-400">{(s.elapsed_ms / 1000).toFixed(1)}s</td>
                    <td className="max-w-sm px-4 py-3">
                      {s.error ? (
                        <span className="text-xs text-rose-400">{s.error}</span>
                      ) : (
                        <code className="block truncate text-[11px] text-neutral-400" title={s.ffmpeg_command}>
                          {s.ffmpeg_command}
                        </code>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  );
}
