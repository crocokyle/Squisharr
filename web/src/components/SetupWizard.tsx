import { useEffect, useState } from 'react';
import { AlertTriangle, FolderPlus, Play, ShieldAlert, Pencil, Trash2, Plus } from 'lucide-react';
import { api, Library, TargetProfile } from '../api';

export function SetupWizard() {
  const [profiles, setProfiles] = useState<TargetProfile[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);

  // Profile editor state (editingId === null -> creating new profile)
  const [editingProfileId, setEditingProfileId] = useState<number | null>(null);
  const [profName, setProfName] = useState('Default HEVC 1080p');
  const [container, setContainer] = useState('mkv');
  const [videoCodec, setVideoCodec] = useState('hevc');
  const [qualityPreset, setQualityPreset] = useState('balanced');
  const [resOp, setResOp] = useState('lte');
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
  const [errMsg, setErrMsg] = useState('');

  const load = async () => {
    const [p, l] = await Promise.all([api.listProfiles(), api.listLibraries()]);
    setProfiles(p);
    setLibraries(l);
    if (p.length > 0 && (selectedProfileId === 0 || !p.some((item) => item.id === selectedProfileId))) {
      setSelectedProfileId(p[0].id);
    }
  };

  useEffect(() => {
    load();
  }, []);

  const resetFormToNew = () => {
    setEditingProfileId(null);
    setProfName('New Profile');
    setContainer('mkv');
    setVideoCodec('hevc');
    setQualityPreset('balanced');
    setMaxHeight('1080');
    setConvertDV5(true);
    setAudioLangs('eng, jpn');
    setAudioCodec('aac');
    setRequireSmaller(true);
  };

  const loadProfileIntoEditor = (p: TargetProfile) => {
    setEditingProfileId(p.id);
    setProfName(p.name);
    setErrMsg('');
    try {
      const cfg = JSON.parse(p.config_json || '{}');
      setContainer(cfg.container?.mode === 'ignore' ? 'ignore' : cfg.container?.target || 'mkv');
      setVideoCodec(cfg.video?.mode === 'ignore' ? 'ignore' : cfg.video?.codecs?.[0] || 'hevc');
      setQualityPreset(cfg.video?.quality_preset || 'balanced');
      setResOp(cfg.resolution?.operator || 'lte');
      setMaxHeight(cfg.resolution?.operator === 'ignore' ? '1080' : String(cfg.resolution?.height || 1080));
      setConvertDV5(cfg.video?.convert_dv_profile5 ?? true);
      setAudioLangs(Array.isArray(cfg.audio?.keep_languages) ? cfg.audio.keep_languages.join(', ') : '');
      setAudioCodec(cfg.audio?.codec || 'aac');
      setRequireSmaller(cfg.guardrail?.require_smaller ?? true);
    } catch {
      // Keep current form defaults if JSON is empty/malformed.
    }
  };

  const buildSpecJSON = () =>
    JSON.stringify({
      container: container === 'ignore' ? { mode: 'ignore' } : { mode: 'any_of', target: container },
      video: {
        mode: videoCodec === 'ignore' ? 'ignore' : 'any_of',
        codecs: videoCodec === 'ignore' ? [] : [videoCodec],
        quality_preset: qualityPreset,
        hdr_mode: 'preserve',
        convert_dv_profile5: convertDV5,
      },
      resolution: resOp === 'ignore' ? { operator: 'ignore' } : { operator: resOp, height: Number(maxHeight) },
      audio: {
        keep_languages: audioLangs.split(',').map((s) => s.trim()).filter(Boolean),
        codec: audioCodec,
      },
      subtitles: { mode: 'ignore' },
      guardrail: { require_smaller: requireSmaller, max_size_ratio: 0.98 },
    });

  const handleSaveProfile = async (e: React.FormEvent) => {
    e.preventDefault();
    setErrMsg('');
    setStatusMsg('');
    if (!profName.trim()) {
      setErrMsg('Profile name cannot be empty.');
      return;
    }
    const specJSON = buildSpecJSON();
    try {
      if (editingProfileId !== null) {
        const updated = await api.updateProfile(editingProfileId, profName.trim(), specJSON);
        setStatusMsg(`Updated "${updated.name}" (v${updated.version})`);
      } else {
        const created = await api.createProfile(profName.trim(), specJSON);
        setSelectedProfileId(created.id);
        setEditingProfileId(created.id);
        setStatusMsg(`Created Target Profile "${created.name}"`);
      }
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to save profile');
    }
  };

  const handleRenameProfile = async (p: TargetProfile) => {
    const nextName = window.prompt('Rename profile:', p.name);
    if (!nextName || !nextName.trim() || nextName.trim() === p.name) return;
    setErrMsg('');
    try {
      const updated = await api.updateProfile(p.id, nextName.trim());
      if (editingProfileId === p.id) {
        setProfName(updated.name);
      }
      setStatusMsg(`Renamed profile to "${updated.name}"`);
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to rename profile');
    }
  };

  const handleDeleteProfile = async (p: TargetProfile) => {
    setErrMsg('');
    setStatusMsg('');
    try {
      await api.deleteProfile(p.id);
      if (editingProfileId === p.id) {
        resetFormToNew();
      }
      setStatusMsg(`Deleted profile "${p.name}"`);
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to delete profile');
    }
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
      <div className="space-y-6">
        <div className="space-y-3 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold text-white">Target Profiles</h2>
            <button
              type="button"
              onClick={resetFormToNew}
              className="inline-flex items-center gap-1 rounded-lg bg-sky-500/20 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/30"
            >
              <Plus className="h-3.5 w-3.5" /> New Profile
            </button>
          </div>
          {statusMsg && <p className="rounded-lg bg-sky-500/15 px-3 py-2 text-xs text-sky-300">{statusMsg}</p>}
          {errMsg && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{errMsg}</p>}

          <div className="space-y-2">
            {profiles.length === 0 && <p className="text-xs text-neutral-500">No profiles yet. Create one below.</p>}
            {profiles.map((p) => (
              <div
                key={p.id}
                className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3 ${
                  editingProfileId === p.id ? 'border-sky-500/50 bg-sky-500/5' : 'border-neutral-800 bg-black'
                }`}
              >
                <div>
                  <div className="text-sm font-medium text-white">
                    {p.name} <span className="ml-1 text-xs font-normal text-neutral-500">v{p.version}</span>
                  </div>
                </div>
                <div className="flex items-center gap-1.5">
                  <button
                    type="button"
                    onClick={() => handleRenameProfile(p)}
                    className="rounded-md bg-neutral-800 px-2.5 py-1 text-xs text-neutral-300 hover:bg-neutral-700"
                  >
                    Rename
                  </button>
                  <button
                    type="button"
                    onClick={() => loadProfileIntoEditor(p)}
                    className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2.5 py-1 text-xs text-sky-300 hover:bg-sky-500/25"
                  >
                    <Pencil className="h-3 w-3" /> Edit
                  </button>
                  <button
                    type="button"
                    onClick={() => handleDeleteProfile(p)}
                    className="inline-flex items-center gap-1 rounded-md bg-rose-500/15 px-2.5 py-1 text-xs text-rose-300 hover:bg-rose-500/25"
                    title="Delete Profile"
                  >
                    <Trash2 className="h-3 w-3" />
                  </button>
                </div>
              </div>
            ))}
          </div>
        </div>

        <form onSubmit={handleSaveProfile} className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <h2 className="text-base font-semibold text-white">
            {editingProfileId !== null ? `Edit Profile: ${profName}` : 'Create Target Profile'}
          </h2>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="text-xs text-neutral-300">
              Profile Name
              <input value={profName} onChange={(e) => setProfName(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
            </label>
            <label className="text-xs text-neutral-300">
              Container
              <select value={container} onChange={(e) => setContainer(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                <option value="mkv">MKV</option>
                <option value="mp4">MP4</option>
                <option value="ignore">I don&apos;t care</option>
              </select>
            </label>
            <label className="text-xs text-neutral-300">
              Video Codec
              <select value={videoCodec} onChange={(e) => setVideoCodec(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                <option value="hevc">HEVC (H.265)</option>
                <option value="av1">AV1</option>
                <option value="h264">H.264</option>
                <option value="ignore">I don&apos;t care</option>
              </select>
            </label>
            <label className="text-xs text-neutral-300">
              Quality Preset
              <select value={qualityPreset} onChange={(e) => setQualityPreset(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                <option value="smaller">Smaller</option>
                <option value="balanced">Balanced</option>
                <option value="high_quality">High Quality</option>
              </select>
            </label>
            <label className="text-xs text-neutral-300">
              Resolution Rule
              <div className="mt-1 flex gap-2">
                <select value={resOp} onChange={(e) => setResOp(e.target.value)} className="rounded-lg border border-neutral-800 bg-black px-2 py-2 text-sm text-white">
                  <option value="lte">&lt;= (Cap)</option>
                  <option value="eq">= (Exact)</option>
                  <option value="gte">&gt;= (Min)</option>
                  <option value="ignore">Ignore</option>
                </select>
                {resOp !== 'ignore' && (
                  <select value={maxHeight} onChange={(e) => setMaxHeight(e.target.value)} className="flex-1 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                    <option value="2160">2160p (4K)</option>
                    <option value="1080">1080p</option>
                    <option value="720">720p</option>
                  </select>
                )}
              </div>
            </label>
            <label className="text-xs text-neutral-300">
              Audio Codec
              <select value={audioCodec} onChange={(e) => setAudioCodec(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                <option value="aac">AAC</option>
                <option value="eac3">EAC3</option>
                <option value="opus">Opus</option>
                <option value="copy">Copy</option>
              </select>
            </label>
          </div>
          <label className="block text-xs text-neutral-300">
            Keep Audio Languages (comma-separated, blank = I don&apos;t care)
            <input value={audioLangs} onChange={(e) => setAudioLangs(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
          </label>
          <div className="flex flex-wrap gap-4 text-xs text-neutral-300">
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
            {editingProfileId !== null ? 'Save Changes' : 'Create Target Profile'}
          </button>
        </form>
      </div>

      <div className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 h-fit">
        <h2 className="text-base font-semibold text-white">Libraries</h2>
        <form onSubmit={handleCreateLibrary} className="grid gap-2 sm:grid-cols-3">
          <input placeholder="Library Name" value={libName} onChange={(e) => setLibName(e.target.value)} className="rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
          <input placeholder="Path (e.g. /media/movies)" value={libPath} onChange={(e) => setLibPath(e.target.value)} className="rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
          <div className="flex gap-2">
            <select value={selectedProfileId} onChange={(e) => setSelectedProfileId(Number(e.target.value))} className="flex-1 rounded-lg border border-neutral-800 bg-black px-2 py-2 text-sm text-white">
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
                <div className="text-xs text-neutral-400">{lib.paths.join(', ')}</div>
              </div>
              <div className="flex items-center gap-2">
                <button
                  onClick={() => toggleAutoDelete(lib)}
                  className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 text-xs font-medium ${
                    lib.auto_delete_failures
                      ? 'bg-rose-500/20 text-rose-300 border border-rose-500/40'
                      : 'bg-neutral-800 text-neutral-300 hover:bg-neutral-700'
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
            <p className="mt-2 text-xs text-neutral-300">
              Deleted files cannot be recovered. Only enable this if you intentionally want failed or corrupted files removed from disk automatically.
            </p>
            <div className="mt-5 flex justify-end gap-3">
              <button
                onClick={() => setConfirmAutoDeleteLib(null)}
                className="rounded-lg bg-neutral-800 px-4 py-2 text-sm font-medium text-neutral-200 hover:bg-neutral-700"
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
