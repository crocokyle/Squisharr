import { useEffect, useState } from 'react';
import { AlertTriangle, FolderPlus, Play, ShieldAlert } from 'lucide-react';
import { api, Library, TargetProfile } from '../api';

export function SetupWizard() {
  const [profiles, setProfiles] = useState<TargetProfile[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);

  // Step 1 Profile builder state
  const [profName, setProfName] = useState('Default HEVC 1080p');
  const [container, setContainer] = useState('mkv');
  const [videoCodec, setVideoCodec] = useState('hevc');
  const [qualityPreset, setQualityPreset] = useState('balanced');
  const [maxHeight, setMaxHeight] = useState('1080');
  const [convertDV5, setConvertDV5] = useState(true);
  const [audioLangs, setAudioLangs] = useState('eng, jpn');
  const [audioCodec, setAudioCodec] = useState('aac');
  const [requireSmaller, setRequireSmaller] = useState(true);

  // Library creator state
  const [libName, setLibName] = useState('');
  const [libPath, setLibPath] = useState('/media');
  const [selectedProfileId, setSelectedProfileId] = useState<number>(0);

  // Auto-delete confirmation modal
  const [confirmAutoDeleteLib, setConfirmAutoDeleteLib] = useState<Library | null>(null);
  const [statusMsg, setStatusMsg] = useState('');

  const load = async () => {
    const [p, l] = await Promise.all([api.listProfiles(), api.listLibraries()]);
    setProfiles(p);
    setLibraries(l);
    if (p.length > 0 && selectedProfileId === 0) {
      setSelectedProfileId(p[0].id);
    }
  };

  useEffect(() => {
    load();
  }, []);

  const handleCreateProfile = async (e: React.FormEvent) => {
    e.preventDefault();
    const spec = {
      container: container === 'ignore' ? { mode: 'ignore' } : { mode: 'any_of', target: container },
      video: {
        mode: videoCodec === 'ignore' ? 'ignore' : 'any_of',
        codecs: videoCodec === 'ignore' ? [] : [videoCodec],
        quality_preset: qualityPreset,
        hdr_mode: 'preserve',
        convert_dv_profile5: convertDV5,
      },
      resolution: maxHeight === 'ignore' ? { operator: 'ignore' } : { operator: 'lte', height: Number(maxHeight) },
      audio: {
        keep_languages: audioLangs.split(',').map((s) => s.trim()).filter(Boolean),
        codec: audioCodec,
      },
      subtitles: { mode: 'ignore' },
      guardrail: { require_smaller: requireSmaller, max_size_ratio: 0.98 },
    };
    const created = await api.createProfile(profName, JSON.stringify(spec));
    setSelectedProfileId(created.id);
    setStatusMsg(`Saved Target Profile "${created.name}"`);
    await load();
  };

  const handleCreateLibrary = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!libName || !libPath || !selectedProfileId) return;
    await api.createLibrary({
      name: libName,
      paths: [libPath],
      enabled: true,
      profile_id: selectedProfileId,
      auto_delete_failures: false,
    });
    setLibName('');
    setStatusMsg(`Added library "${libName}"`);
    await load();
  };

  const handleScan = async (id: number) => {
    const res = (await api.scanLibrary(id)) as { scan: { Probed: number; Cached: number }; queued: number };
    setStatusMsg(`Scan complete: probed ${res.scan.Probed}, cached ${res.scan.Cached}, queued ${res.queued} jobs.`);
  };

  const toggleAutoDelete = async (lib: Library) => {
    if (!lib.auto_delete_failures) {
      setConfirmAutoDeleteLib(lib);
      return;
    }
    await api.updateLibrary({ ...lib, auto_delete_failures: false });
    await load();
  };

  const confirmEnableAutoDelete = async () => {
    if (!confirmAutoDeleteLib) return;
    await api.updateLibrary({ ...confirmAutoDeleteLib, auto_delete_failures: true });
    setConfirmAutoDeleteLib(null);
    await load();
  };

  return (
    <div className="grid gap-6 lg:grid-cols-2">
      <form onSubmit={handleCreateProfile} className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <h2 className="text-base font-semibold text-white">Step 1: What Does Success Look Like? (Target Profile)</h2>
        {statusMsg && <p className="rounded-lg bg-sky-500/15 px-3 py-2 text-xs text-sky-300">{statusMsg}</p>}
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="text-xs text-slate-300">
            Profile Name
            <input value={profName} onChange={(e) => setProfName(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white" />
          </label>
          <label className="text-xs text-slate-300">
            Container
            <select value={container} onChange={(e) => setContainer(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white">
              <option value="mkv">MKV</option>
              <option value="mp4">MP4</option>
              <option value="ignore">I don&apos;t care</option>
            </select>
          </label>
          <label className="text-xs text-slate-300">
            Video Codec
            <select value={videoCodec} onChange={(e) => setVideoCodec(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white">
              <option value="hevc">HEVC (H.265)</option>
              <option value="av1">AV1</option>
              <option value="h264">H.264</option>
              <option value="ignore">I don&apos;t care</option>
            </select>
          </label>
          <label className="text-xs text-slate-300">
            Quality Preset
            <select value={qualityPreset} onChange={(e) => setQualityPreset(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white">
              <option value="smaller">Smaller</option>
              <option value="balanced">Balanced</option>
              <option value="high_quality">High Quality</option>
            </select>
          </label>
          <label className="text-xs text-slate-300">
            Max Resolution
            <select value={maxHeight} onChange={(e) => setMaxHeight(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white">
              <option value="2160">&lt;= 2160p (4K)</option>
              <option value="1080">&lt;= 1080p</option>
              <option value="720">&lt;= 720p</option>
              <option value="ignore">I don&apos;t care</option>
            </select>
          </label>
          <label className="text-xs text-slate-300">
            Audio Codec
            <select value={audioCodec} onChange={(e) => setAudioCodec(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white">
              <option value="aac">AAC</option>
              <option value="eac3">EAC3</option>
              <option value="opus">Opus</option>
              <option value="copy">Copy</option>
            </select>
          </label>
        </div>
        <label className="block text-xs text-slate-300">
          Keep Audio Languages (comma-separated, blank = I don&apos;t care)
          <input value={audioLangs} onChange={(e) => setAudioLangs(e.target.value)} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white" />
        </label>
        <div className="flex flex-wrap gap-4 text-xs text-slate-300">
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={convertDV5} onChange={(e) => setConvertDV5(e.target.checked)} />
            Convert Dolby Vision Profile 5 for client compatibility
          </label>
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={requireSmaller} onChange={(e) => setRequireSmaller(e.target.checked)} />
            Output must be smaller than original (&lt; 98%)
          </label>
        </div>
        <button type="submit" className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-sky-400">
          Save Target Profile
        </button>
      </form>

      <div className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
        <h2 className="text-base font-semibold text-white">Libraries</h2>
        <form onSubmit={handleCreateLibrary} className="grid gap-2 sm:grid-cols-3">
          <input placeholder="Library Name" value={libName} onChange={(e) => setLibName(e.target.value)} className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white" />
          <input placeholder="Path (e.g. /media/movies)" value={libPath} onChange={(e) => setLibPath(e.target.value)} className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white" />
          <div className="flex gap-2">
            <select value={selectedProfileId} onChange={(e) => setSelectedProfileId(Number(e.target.value))} className="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-2 py-2 text-sm text-white">
              {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select>
            <button type="submit" className="inline-flex items-center gap-1 rounded-lg bg-emerald-500 px-3 py-2 text-sm font-medium text-slate-950 hover:bg-emerald-400">
              <FolderPlus className="h-4 w-4" /> Add
            </button>
          </div>
        </form>

        <div className="space-y-2">
          {libraries.map((lib) => (
            <div key={lib.id} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-neutral-800 bg-black p-3">
              <div>
                <div className="font-medium text-white">{lib.name}</div>
                <div className="text-xs text-slate-400">{lib.paths.join(', ')}</div>
              </div>
              <div className="flex items-center gap-2">
                <button
                  onClick={() => toggleAutoDelete(lib)}
                  className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 text-xs font-medium ${
                    lib.auto_delete_failures
                      ? 'bg-rose-500/20 text-rose-300 border border-rose-500/40'
                      : 'bg-slate-800 text-slate-300 hover:bg-slate-700'
                  }`}
                >
                  <ShieldAlert className="h-3.5 w-3.5" />
                  Auto-Delete Failures: {lib.auto_delete_failures ? 'ON' : 'OFF'}
                </button>
                <button
                  onClick={() => handleScan(lib.id)}
                  className="inline-flex items-center gap-1 rounded-md bg-sky-500/20 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/30"
                >
                  <Play className="h-3.5 w-3.5" /> Scan
                </button>
              </div>
            </div>
          ))}
        </div>
      </div>

      {confirmAutoDeleteLib && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/85 p-4">
          <div className="max-w-md rounded-xl border-2 border-rose-500 bg-neutral-950 p-6 shadow-2xl">
            <div className="flex items-center gap-3 text-rose-400">
              <AlertTriangle className="h-7 w-7 shrink-0" />
              <h3 className="text-lg font-bold uppercase">Danger: Enable Auto-Delete Failures?</h3>
            </div>
            <p className="mt-3 text-sm font-bold text-rose-200">
              WARNING: Enabling Auto-Delete Failures for &ldquo;{confirmAutoDeleteLib.name}&rdquo; will PERMANENTLY DELETE original source media files whenever a transcode or verification fails!
            </p>
            <p className="mt-2 text-xs text-slate-300">
              Deleted files cannot be recovered. Only enable this if you intentionally want failed or corrupted files removed from disk automatically.
            </p>
            <div className="mt-5 flex justify-end gap-3">
              <button
                onClick={() => setConfirmAutoDeleteLib(null)}
                className="rounded-lg bg-slate-800 px-4 py-2 text-sm font-medium text-slate-200 hover:bg-slate-700"
              >
                Cancel
              </button>
              <button
                onClick={confirmEnableAutoDelete}
                className="rounded-lg bg-rose-600 px-4 py-2 text-sm font-bold text-white hover:bg-rose-500"
              >
                Yes, Permanently Delete Failed Files
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
