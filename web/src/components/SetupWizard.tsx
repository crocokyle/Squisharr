import { useEffect, useState } from 'react';
import { AlertTriangle, FolderPlus, Play, Trash2, Pencil, Plus, Save } from 'lucide-react';
import { api, Library, TargetProfile } from '../api';

interface LibraryCardProps {
  library: Library;
  profiles: TargetProfile[];
  onSave: (updated: Library) => Promise<void>;
  onDelete: (library: Library) => Promise<void>;
  onScan: (id: number) => Promise<void>;
  onRequestAutoDelete: (library: Library) => void;
}

function LibraryCard({ library, profiles, onSave, onDelete, onScan, onRequestAutoDelete }: LibraryCardProps) {
  const [name, setName] = useState(library.name);
  const [pathsText, setPathsText] = useState(library.paths.join(', '));
  const [profileId, setProfileId] = useState(library.profile_id);
  const [enabled, setEnabled] = useState(library.enabled);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setName(library.name);
    setPathsText(library.paths.join(', '));
    setProfileId(library.profile_id);
    setEnabled(library.enabled);
  }, [library]);

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    const paths = pathsText.split(',').map((s) => s.trim()).filter(Boolean);
    if (!name.trim() || paths.length === 0) return;
    setSaving(true);
    try {
      await onSave({
        ...library,
        name: name.trim(),
        paths,
        profile_id: profileId,
        enabled,
      });
    } finally {
      setSaving(false);
    }
  };

  return (
    <form onSubmit={handleSave} className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-neutral-800/80 pb-3">
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold text-white">{library.name}</h3>
          <span className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
            library.enabled ? 'bg-emerald-500/15 text-emerald-400' : 'bg-neutral-800 text-neutral-400'
          }`}>
            {library.enabled ? 'Enabled' : 'Paused'}
          </span>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => onScan(library.id)}
            className="inline-flex items-center gap-1 rounded-lg bg-sky-500/20 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/30"
          >
            <Play className="h-3.5 w-3.5" /> Scan Now
          </button>
          <button
            type="button"
            onClick={() => onDelete(library)}
            className="inline-flex items-center gap-1 rounded-lg bg-rose-500/15 px-2.5 py-1.5 text-xs font-medium text-rose-300 hover:bg-rose-500/25"
            title="Delete Library"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      <div className="grid gap-3 sm:grid-cols-2">
        <label className="text-xs text-neutral-300">
          Library Name
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
          />
        </label>
        <label className="text-xs text-neutral-300">
          Target Profile
          <select
            value={profileId}
            onChange={(e) => setProfileId(Number(e.target.value))}
            className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
          >
            {profiles.map((p) => (
              <option key={p.id} value={p.id}>{p.name}</option>
            ))}
          </select>
        </label>
      </div>

      <label className="block text-xs text-neutral-300">
        Root Paths (comma-separated)
        <input
          value={pathsText}
          onChange={(e) => setPathsText(e.target.value)}
          className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
        />
      </label>

      <div className="space-y-3 rounded-lg border border-neutral-800/80 bg-black p-3.5">
        <label className="flex items-center gap-2.5 text-xs text-neutral-200">
          <input
            type="checkbox"
            checked={enabled}
            onChange={(e) => setEnabled(e.target.checked)}
          />
          Enable watching &amp; automatic scanning for this library
        </label>

        <div className="border-t border-neutral-800/80 pt-3">
          <label className="flex items-start gap-2.5 text-xs">
            <input
              type="checkbox"
              checked={library.auto_delete_failures}
              onChange={() => {
                if (library.auto_delete_failures) {
                  void onSave({ ...library, auto_delete_failures: false });
                } else {
                  onRequestAutoDelete(library);
                }
              }}
              className="mt-0.5"
            />
            <span>
              <span className="font-semibold text-rose-300">Auto-Delete Failed Files</span>
              <span className="block text-neutral-400">
                Off by default. Permanently deletes source files when a transcode or verification fails.
              </span>
            </span>
          </label>
        </div>
      </div>

      <div className="flex justify-end">
        <button
          type="submit"
          disabled={saving}
          className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 px-4 py-2 text-xs font-semibold text-slate-950 hover:bg-sky-400 disabled:opacity-50"
        >
          <Save className="h-3.5 w-3.5" />
          {saving ? 'Saving...' : 'Save Library Settings'}
        </button>
      </div>
    </form>
  );
}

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
  const [allowCPUForGPU, setAllowCPUForGPU] = useState(false);
  const [allowGPUForCPU, setAllowGPUForCPU] = useState(false);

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
    setAllowCPUForGPU(false);
    setAllowGPUForCPU(false);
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
      setAllowCPUForGPU(cfg.scheduling?.allow_cpu_for_gpu ?? false);
      setAllowGPUForCPU(cfg.scheduling?.allow_gpu_for_cpu ?? false);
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
      scheduling: { allow_cpu_for_gpu: allowCPUForGPU, allow_gpu_for_cpu: allowGPUForCPU },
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
    const paths = libPath.split(',').map((s) => s.trim()).filter(Boolean);
    if (!libName.trim() || paths.length === 0 || !selectedProfileId) return;
    await api.createLibrary({
      name: libName.trim(),
      paths,
      enabled: true,
      profile_id: selectedProfileId,
      auto_delete_failures: false,
    });
    setLibName('');
    setStatusMsg(`Added library "${libName.trim()}"`);
    await load();
  };

  const handleUpdateLibrary = async (updated: Library) => {
    await api.updateLibrary(updated);
    setStatusMsg(`Saved settings for "${updated.name}"`);
    await load();
  };

  const handleDeleteLibrary = async (lib: Library) => {
    await api.deleteLibrary(lib.id);
    setStatusMsg(`Deleted library "${lib.name}"`);
    await load();
  };

  const handleScan = async (id: number) => {
    const res = (await api.scanLibrary(id)) as { scan: { Probed: number; Cached: number }; queued: number };
    setStatusMsg(`Scan complete: probed ${res.scan.Probed}, cached ${res.scan.Cached}, queued ${res.queued} jobs.`);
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
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={allowCPUForGPU} onChange={(e) => setAllowCPUForGPU(e.target.checked)} />
              Allow CPU workers to fill in for GPU tasks when idle
            </label>
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={allowGPUForCPU} onChange={(e) => setAllowGPUForCPU(e.target.checked)} />
              Allow GPU workers to fill in for CPU tasks when idle
            </label>
          </div>
          <button type="submit" className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-sky-400">
            {editingProfileId !== null ? 'Save Changes' : 'Create Target Profile'}
          </button>
        </form>
      </div>

      <div className="space-y-6">
        <form onSubmit={handleCreateLibrary} className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <h2 className="text-base font-semibold text-white">Add Library</h2>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="text-xs text-neutral-300">
              Library Name
              <input
                placeholder="e.g. Movies"
                value={libName}
                onChange={(e) => setLibName(e.target.value)}
                className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
              />
            </label>
            <label className="text-xs text-neutral-300">
              Target Profile
              <select
                value={selectedProfileId}
                onChange={(e) => setSelectedProfileId(Number(e.target.value))}
                className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
              >
                {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
              </select>
            </label>
          </div>
          <label className="block text-xs text-neutral-300">
            Root Path(s) (comma-separated)
            <input
              placeholder="/media/movies"
              value={libPath}
              onChange={(e) => setLibPath(e.target.value)}
              className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
            />
          </label>
          <div className="flex justify-end">
            <button
              type="submit"
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-emerald-400"
            >
              <FolderPlus className="h-4 w-4" /> Add Library
            </button>
          </div>
        </form>

        {libraries.map((lib) => (
          <LibraryCard
            key={lib.id}
            library={lib}
            profiles={profiles}
            onSave={handleUpdateLibrary}
            onDelete={handleDeleteLibrary}
            onScan={handleScan}
            onRequestAutoDelete={setConfirmAutoDeleteLib}
          />
        ))}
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
