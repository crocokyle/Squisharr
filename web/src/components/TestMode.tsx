import { useEffect, useState } from 'react';
import { FlaskConical, FolderPlus, RefreshCw, Trash2, Square } from 'lucide-react';
import { api, Library, SampleLibraryProgress, TargetProfile } from '../api';
import { Dashboard } from './Dashboard';
import { ActiveJobsCard, JobTabsCard } from './JobsView';

interface Props {
  onOpenHistory: (fileId: number, filePath: string) => void;
}

export function TestMode({ onOpenHistory }: Props) {
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [profiles, setProfiles] = useState<TargetProfile[]>([]);
  const [libraryId, setLibraryId] = useState<number>(0);
  const [profileId, setProfileId] = useState<number>(0);
  const [outputDir, setOutputDir] = useState<string>('/cache/test-output');
  const [seenIds, setSeenIds] = useState<number[]>([]);
  const [sigStats, setSigStats] = useState<{ unique_signatures: number; probed_files: number } | null>(null);
  const [running, setRunning] = useState(false);
  const [jobCounts, setJobCounts] = useState<{ queue: number; active: number; success: number; failures: number } | undefined>();
  const [refreshKey, setRefreshKey] = useState(0);
  const [statusMsg, setStatusMsg] = useState('');
  const [errMsg, setErrMsg] = useState('');
  const [showSamplePrompt, setShowSamplePrompt] = useState(false);
  const [sampleDir, setSampleDir] = useState('/media');
  const [sampleProgress, setSampleProgress] = useState<SampleLibraryProgress | null>(null);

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
    setStatusMsg('');
    try {
      const res = await api.runTestMode({
        library_id: libraryId,
        profile_id: profileId,
        output_dir: outputDir,
        exclude_file_ids: excludeIds,
      });
      setSeenIds([...excludeIds, ...(res.selected_file_ids || [])]);
      setStatusMsg(`Queued ${res.queued} test jobs into isolated Test Mode queue.`);
      setRefreshKey((k) => k + 1);
    } catch (err) {
      setRunning(false);
      setErrMsg(err instanceof Error ? err.message : 'Test Mode failed');
    }
  };

  const handleStop = async () => {
    const res = await api.stopTestMode();
    setRunning(false);
    setStatusMsg(`Stopped Test Mode (${res.stopped_jobs} jobs stopped).`);
    setRefreshKey((k) => k + 1);
  };

  const handleClear = async () => {
    await api.clearTestJobs();
    setSeenIds([]);
    setStatusMsg('Cleared Test Mode job history.');
    setRefreshKey((k) => k + 1);
  };

  useEffect(() => {
    if (!sampleProgress?.running) return;
    const timer = window.setInterval(() => {
      api.sampleLibraryStatus().then((st) => {
        setSampleProgress(st);
        if (!st.running) {
          if (st.error) {
            setErrMsg(`Sample library generation failed: ${st.error}`);
          } else {
            setStatusMsg(`Generated ${st.completed} sample media files in ${st.dir}.`);
          }
        }
      }).catch(() => {});
    }, 1500);
    return () => window.clearInterval(timer);
  }, [sampleProgress?.running]);

  const openSamplePrompt = () => {
    const selectedLib = libraries.find((l) => l.id === libraryId);
    setSampleDir(selectedLib?.paths[0] || '/media');
    setShowSamplePrompt(true);
    setErrMsg('');
  };

  const handleGenerateSampleLibrary = async (e: React.FormEvent) => {
    e.preventDefault();
    const dir = sampleDir.trim();
    if (!dir) {
      setErrMsg('Library directory is required.');
      return;
    }
    setErrMsg('');
    setStatusMsg('');
    try {
      const st = await api.generateSampleLibrary(dir);
      setSampleProgress(st);
      setShowSamplePrompt(false);
      setStatusMsg(`Generating sample library in ${dir}...`);
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to start sample library generation');
    }
  };

  return (
    <div className="space-y-6">
      <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-base font-semibold text-white">Smart Diverse Sampling (Test Mode)</h2>
            <p className="mt-1 text-xs text-neutral-400">
              Completely isolated from production queues, workers, and logs. Scans the selected library for unique feature signatures and runs one file per unique signature into a custom folder without touching originals.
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
          <label htmlFor="test-library" className="text-xs text-neutral-300">
            Library
            <select id="test-library" name="test-library" value={libraryId} onChange={(e) => { setLibraryId(Number(e.target.value)); setSeenIds([]); }} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
              {libraries.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
            </select>
          </label>
          <label htmlFor="test-profile" className="text-xs text-neutral-300">
            Target Profile
            <select id="test-profile" name="test-profile" value={profileId} onChange={(e) => setProfileId(Number(e.target.value))} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
              {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select>
          </label>
          <label htmlFor="test-output-dir" className="text-xs text-neutral-300">
            Custom Output Folder
            <input id="test-output-dir" name="test-output-dir" value={outputDir} onChange={(e) => setOutputDir(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
          </label>
        </div>

        {statusMsg && <p className="mt-3 rounded-lg bg-sky-500/15 px-3 py-2 text-xs text-sky-300">{statusMsg}</p>}
        {errMsg && <p className="mt-3 rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{errMsg}</p>}
        {sampleProgress?.running && (
          <p className="mt-3 rounded-lg bg-amber-500/15 px-3 py-2 text-xs text-amber-300">
            Generating sample library in {sampleProgress.dir}... ({sampleProgress.completed}/{sampleProgress.total} files)
          </p>
        )}

        {showSamplePrompt && (
          <form onSubmit={handleGenerateSampleLibrary} className="mt-4 flex flex-wrap items-end gap-3 rounded-lg border border-neutral-800 bg-black p-3">
            <label htmlFor="sample-library-dir" className="min-w-[240px] flex-1 text-xs text-neutral-300">
              Library Directory
              <input
                id="sample-library-dir"
                name="sample-library-dir"
                value={sampleDir}
                onChange={(e) => setSampleDir(e.target.value)}
                placeholder="/media"
                className="mt-1 w-full rounded-lg border border-neutral-800 bg-neutral-950 px-3 py-2 text-sm text-white"
                autoFocus
              />
            </label>
            <button
              type="submit"
              className="rounded-lg bg-emerald-500 px-4 py-2 text-sm font-semibold text-black hover:bg-emerald-400"
            >
              Generate
            </button>
            <button
              type="button"
              onClick={() => setShowSamplePrompt(false)}
              className="rounded-lg bg-neutral-800 px-3 py-2 text-sm text-neutral-300 hover:bg-neutral-700"
            >
              Cancel
            </button>
          </form>
        )}

        <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap gap-3">
            {running ? (
              <button
                onClick={handleStop}
                className="inline-flex items-center gap-2 rounded-lg bg-rose-600 px-4 py-2 text-sm font-semibold text-white hover:bg-rose-500"
              >
                <Square className="h-4 w-4 fill-current" /> Stop Test
              </button>
            ) : (
              <button
                disabled={!libraryId}
                onClick={() => runBatch([])}
                className="inline-flex items-center gap-2 rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-black hover:bg-sky-400 disabled:opacity-50"
              >
                <FlaskConical className="h-4 w-4" /> Test Profile
              </button>
            )}
            {seenIds.length > 0 && !running && (
              <button
                disabled={running}
                onClick={() => runBatch(seenIds)}
                className="inline-flex items-center gap-2 rounded-lg border border-neutral-800 bg-black px-4 py-2 text-sm font-medium text-neutral-200 hover:bg-neutral-900 disabled:opacity-50"
              >
                <RefreshCw className="h-4 w-4" /> Re-roll Diverse Batch
              </button>
            )}
          </div>
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              disabled={Boolean(sampleProgress?.running)}
              onClick={openSamplePrompt}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs font-medium text-neutral-300 hover:bg-neutral-900 hover:text-white disabled:opacity-50"
            >
              <FolderPlus className="h-3.5 w-3.5" /> Generate Sample Library
            </button>
            <button
              type="button"
              onClick={handleClear}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs font-medium text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200"
            >
              <Trash2 className="h-3.5 w-3.5" /> Clear Test History
            </button>
          </div>
        </div>
      </div>

      <Dashboard
        mode="test"
        refreshKey={refreshKey}
        onStats={(s) => {
          setRunning(Boolean(s.test_running));
          if (s.job_counts) setJobCounts(s.job_counts);
        }}
      />
      <ActiveJobsCard mode="test" refreshKey={refreshKey} onOpenHistory={onOpenHistory} />
      <JobTabsCard mode="test" refreshKey={refreshKey} counts={jobCounts} onOpenHistory={onOpenHistory} />
    </div>
  );
}
