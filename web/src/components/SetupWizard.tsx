import { useEffect, useState } from 'react';
import { AlertTriangle, FolderOpen, FolderPlus, LayoutGrid, Loader2, Trash2, Pencil, Plus, RefreshCw, Save } from 'lucide-react';
import { api, Library, TargetProfile } from '../api';
import { FileBrowserModal } from './FileBrowserModal';
import { LibraryTreemap } from './LibraryTreemap';

const DEFAULT_MAX_BITRATE_BY_PRESET: Record<string, string> = {
  smaller: '12000',
  balanced: '18000',
  high_quality: '28000',
};

export function SetupWizard({ section = 'all' }: { section?: 'profiles' | 'libraries' | 'all' }) {
  const [profiles, setProfiles] = useState<TargetProfile[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);

  // Profile editor state (editingId === null -> creating new profile)
  const [showProfileEditor, setShowProfileEditor] = useState(false);
  const [advancedMode, setAdvancedMode] = useState(false);
  const [editingProfileId, setEditingProfileId] = useState<number | null>(null);
  const [renamingProfileId, setRenamingProfileId] = useState<number | null>(null);
  const [renameDraft, setRenameDraft] = useState('');
  const [profName, setProfName] = useState('Default HEVC 1080p');
  const [container, setContainer] = useState('mkv');
  const [stripMetadata, setStripMetadata] = useState(true);
  const [stripChapters, setStripChapters] = useState(false);
  const [videoMode, setVideoMode] = useState<'any_of' | 'ignore'>('any_of');
  const [videoCodecs, setVideoCodecs] = useState<string[]>(['hevc']);
  const [qualityPreset, setQualityPreset] = useState('balanced');
  const [resOp, setResOp] = useState('lte');
  const [maxHeight, setMaxHeight] = useState('1080');
  const [hdrMode, setHdrMode] = useState<'preserve' | 'tonemap_sdr' | 'ignore'>('preserve');
  const [convertDV5, setConvertDV5] = useState(true);
  const [tenBit, setTenBit] = useState<'auto' | 'true' | 'false'>('auto');
  const [cqOverride, setCqOverride] = useState('');
  const [encoderPreset, setEncoderPreset] = useState('');
  const [maxBitrateKbps, setMaxBitrateKbps] = useState(DEFAULT_MAX_BITRATE_BY_PRESET.balanced);
  const [audioLangs, setAudioLangs] = useState('eng, jpn');
  const [audioCodec, setAudioCodec] = useState('aac');
  const [audioMaxChannels, setAudioMaxChannels] = useState('0');
  const [subMode, setSubMode] = useState<'ignore' | 'keep_langs' | 'strip_all'>('keep_langs');
  const [subLangs, setSubLangs] = useState('eng, jpn');
  const [subFormat, setSubFormat] = useState('copy');
  const [requireSmaller, setRequireSmaller] = useState(true);
  const [maxSizeRatioPct, setMaxSizeRatioPct] = useState('98');

  // Library editor state
  const [showLibraryEditor, setShowLibraryEditor] = useState(false);
  const [editingLibraryId, setEditingLibraryId] = useState<number | null>(null);
  const [browseTarget, setBrowseTarget] = useState<null | 'paths' | 'output' | 'cache'>(null);
  const [renamingLibraryId, setRenamingLibraryId] = useState<number | null>(null);
  const [renameLibDraft, setRenameLibDraft] = useState('');
  const [libName, setLibName] = useState('');
  const [libPath, setLibPath] = useState('/media');
  const [libOutputDir, setLibOutputDir] = useState('');
  const [libCacheDir, setLibCacheDir] = useState('');
  const [selectedProfileId, setSelectedProfileId] = useState<number>(0);
  const [libEnabled, setLibEnabled] = useState(true);
  const [libThoroughHealthCheck, setLibThoroughHealthCheck] = useState(false);
  const [savingProfile, setSavingProfile] = useState(false);
  const [savingLibrary, setSavingLibrary] = useState(false);
  const [rescanningLib, setRescanningLib] = useState(false);
  const [treemapLibraryId, setTreemapLibraryId] = useState<number | null>(null);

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
    setShowProfileEditor(true);
    setEditingProfileId(null);
    setProfName('New Profile');
    setContainer('mkv');
    setStripMetadata(true);
    setStripChapters(false);
    setVideoMode('any_of');
    setVideoCodecs(['hevc']);
    setQualityPreset('balanced');
    setResOp('lte');
    setMaxHeight('1080');
    setHdrMode('preserve');
    setConvertDV5(true);
    setTenBit('auto');
    setCqOverride('');
    setEncoderPreset('');
    setMaxBitrateKbps(DEFAULT_MAX_BITRATE_BY_PRESET.balanced);
    setAudioLangs('eng, jpn');
    setAudioCodec('aac');
    setAudioMaxChannels('0');
    setSubMode('keep_langs');
    setSubLangs('eng, jpn');
    setSubFormat('copy');
    setRequireSmaller(true);
    setMaxSizeRatioPct('98');
  };

  const loadProfileIntoEditor = (p: TargetProfile) => {
    setShowProfileEditor(true);
    setEditingProfileId(p.id);
    setProfName(p.name);
    setErrMsg('');
    try {
      const cfg = JSON.parse(p.config_json || '{}');
      setContainer(cfg.container?.mode === 'ignore' ? 'ignore' : cfg.container?.target || 'mkv');
      setStripMetadata(Boolean(cfg.container?.strip_metadata));
      setStripChapters(Boolean(cfg.container?.strip_chapters));
      const vMode = cfg.video?.mode === 'ignore' ? 'ignore' : 'any_of';
      setVideoMode(vMode);
      setVideoCodecs(Array.isArray(cfg.video?.codecs) && cfg.video.codecs.length > 0 ? cfg.video.codecs : ['hevc']);
      const loadedPreset = cfg.video?.quality_preset || 'balanced';
      setQualityPreset(loadedPreset);
      setResOp(cfg.resolution?.operator || 'lte');
      setMaxHeight(cfg.resolution?.operator === 'ignore' ? '1080' : String(cfg.resolution?.height || 1080));
      setHdrMode(cfg.video?.hdr_mode || 'preserve');
      setConvertDV5(cfg.video?.convert_dv_profile5 ?? true);
      const adv = cfg.video?.advanced || {};
      setTenBit(adv.ten_bit === true ? 'true' : adv.ten_bit === false ? 'false' : 'auto');
      setCqOverride(adv.cq !== undefined && adv.cq !== null ? String(adv.cq) : '');
      setEncoderPreset(adv.encoder_preset || '');
      setMaxBitrateKbps(
        adv.max_bitrate_kbps !== undefined && adv.max_bitrate_kbps !== null
          ? String(adv.max_bitrate_kbps)
          : DEFAULT_MAX_BITRATE_BY_PRESET[loadedPreset] ?? DEFAULT_MAX_BITRATE_BY_PRESET.balanced
      );
      setAudioLangs(Array.isArray(cfg.audio?.keep_languages) ? cfg.audio.keep_languages.join(', ') : '');
      setAudioCodec(cfg.audio?.codec || 'aac');
      setAudioMaxChannels(String(cfg.audio?.max_channels || 0));
      setSubMode(cfg.subtitles?.mode || 'ignore');
      setSubLangs(Array.isArray(cfg.subtitles?.keep_languages) ? cfg.subtitles.keep_languages.join(', ') : '');
      setSubFormat(cfg.subtitles?.target_format || 'copy');
      setRequireSmaller(cfg.guardrail?.require_smaller ?? true);
      setMaxSizeRatioPct(String(Math.round((cfg.guardrail?.max_size_ratio ?? 0.98) * 100)));
    } catch {
      // Keep current form defaults if JSON is empty/malformed.
    }
  };

  const toggleVideoCodec = (codec: string) => {
    setVideoCodecs((prev) =>
      prev.includes(codec) ? (prev.length > 1 ? prev.filter((c) => c !== codec) : prev) : [...prev, codec]
    );
  };

  const buildSpecJSON = () => {
    const advanced: Record<string, unknown> = {};
    if (cqOverride.trim() !== '' && !Number.isNaN(Number(cqOverride))) advanced.cq = Number(cqOverride);
    if (encoderPreset.trim() !== '') advanced.encoder_preset = encoderPreset.trim();
    if (tenBit === 'true') advanced.ten_bit = true;
    else if (tenBit === 'false') advanced.ten_bit = false;
    if (maxBitrateKbps.trim() !== '' && !Number.isNaN(Number(maxBitrateKbps))) {
      advanced.max_bitrate_kbps = Number(maxBitrateKbps);
    }
    const ratioNum = Math.min(1000, Math.max(10, Number(maxSizeRatioPct) || 98)) / 100;

    return JSON.stringify({
      container: {
        mode: container === 'ignore' ? 'ignore' : 'any_of',
        ...(container !== 'ignore' ? { target: container } : {}),
        strip_metadata: stripMetadata,
        strip_chapters: stripChapters,
      },
      video: {
        mode: videoMode,
        codecs: videoMode === 'ignore' ? [] : videoCodecs,
        quality_preset: qualityPreset,
        hdr_mode: hdrMode,
        convert_dv_profile5: convertDV5,
        advanced,
      },
      resolution: resOp === 'ignore' ? { operator: 'ignore' } : { operator: resOp, height: Number(maxHeight) },
      audio: {
        keep_languages: audioLangs.split(',').map((s) => s.trim()).filter(Boolean),
        codec: audioCodec,
        max_channels: Number(audioMaxChannels) || 0,
      },
      subtitles: {
        mode: subMode,
        keep_languages: subMode === 'keep_langs' ? subLangs.split(',').map((s) => s.trim()).filter(Boolean) : [],
        target_format: subMode === 'strip_all' ? '' : subFormat,
      },
      guardrail: { require_smaller: requireSmaller, max_size_ratio: ratioNum },
    });
  };

  const handleSaveProfile = async (e: React.FormEvent) => {
    e.preventDefault();
    setErrMsg('');
    setStatusMsg('');
    if (!profName.trim()) {
      setErrMsg('Profile name cannot be empty.');
      return;
    }
    const specJSON = buildSpecJSON();
    setSavingProfile(true);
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
      setShowProfileEditor(false);
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to save profile');
    } finally {
      setSavingProfile(false);
    }
  };

  const startRenameProfile = (p: TargetProfile) => {
    setRenamingProfileId(p.id);
    setRenameDraft(p.name);
    setErrMsg('');
  };

  const submitRenameProfile = async (p: TargetProfile) => {
    const trimmed = renameDraft.trim();
    if (!trimmed || trimmed === p.name) {
      setRenamingProfileId(null);
      return;
    }
    setErrMsg('');
    try {
      const updated = await api.updateProfile(p.id, trimmed);
      if (editingProfileId === p.id) {
        setProfName(updated.name);
      }
      setRenamingProfileId(null);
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
        setShowProfileEditor(false);
        setEditingProfileId(null);
      }
      setStatusMsg(`Deleted profile "${p.name}"`);
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to delete profile');
    }
  };

  const resetLibraryToNew = () => {
    setShowLibraryEditor(true);
    setEditingLibraryId(null);
    setLibName('');
    setLibPath('/media');
    setLibOutputDir('');
    setLibCacheDir('');
    setLibEnabled(true);
    setLibThoroughHealthCheck(false);
    if (profiles.length > 0 && selectedProfileId === 0) {
      setSelectedProfileId(profiles[0].id);
    }
    setErrMsg('');
  };

  const loadLibraryIntoEditor = (lib: Library) => {
    setShowLibraryEditor(true);
    setEditingLibraryId(lib.id);
    setLibName(lib.name);
    setLibPath(lib.paths[0] || '');
    setLibOutputDir(lib.output_dir || '');
    setLibCacheDir(lib.cache_dir || '');
    setSelectedProfileId(lib.profile_id);
    setLibEnabled(lib.enabled);
    setLibThoroughHealthCheck(Boolean(lib.thorough_health_check));
    setErrMsg('');
  };

  const startRenameLibrary = (lib: Library) => {
    setRenamingLibraryId(lib.id);
    setRenameLibDraft(lib.name);
    setErrMsg('');
  };

  const submitRenameLibrary = async (lib: Library) => {
    const trimmed = renameLibDraft.trim();
    if (!trimmed || trimmed === lib.name) {
      setRenamingLibraryId(null);
      return;
    }
    setErrMsg('');
    try {
      await api.updateLibrary({ ...lib, name: trimmed });
      if (editingLibraryId === lib.id) {
        setLibName(trimmed);
      }
      setRenamingLibraryId(null);
      setStatusMsg(`Renamed library to "${trimmed}"`);
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to rename library');
    }
  };

  const handleSaveLibrary = async (e: React.FormEvent) => {
    e.preventDefault();
    setErrMsg('');
    setStatusMsg('');
    const trimmedPath = libPath.trim();
    if (!libName.trim() || !trimmedPath || !selectedProfileId) {
      setErrMsg('Library name, root path, and target profile are required.');
      return;
    }
    const paths = [trimmedPath];
    setSavingLibrary(true);
    try {
      if (editingLibraryId !== null) {
        const existing = libraries.find((l) => l.id === editingLibraryId);
        const updated = await api.updateLibrary({
          id: editingLibraryId,
          name: libName.trim(),
          paths,
          enabled: libEnabled,
          profile_id: selectedProfileId,
          auto_delete_failures: existing?.auto_delete_failures ?? false,
          thorough_health_check: libThoroughHealthCheck,
          output_dir: libOutputDir.trim(),
          cache_dir: libCacheDir.trim(),
        });
        setLibraries((prev) => prev.map((l) => (l.id === updated.id ? updated : l)));
        setStatusMsg(`Saved settings for "${libName.trim()}"`);
      } else {
        const created = await api.createLibrary({
          name: libName.trim(),
          paths,
          enabled: libEnabled,
          profile_id: selectedProfileId,
          auto_delete_failures: false,
          thorough_health_check: libThoroughHealthCheck,
          output_dir: libOutputDir.trim(),
          cache_dir: libCacheDir.trim(),
        });
        setLibraries((prev) => [...prev, created]);
        setStatusMsg(`Added library "${libName.trim()}"`);
      }
      setShowLibraryEditor(false);
      void load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to save library');
    } finally {
      setSavingLibrary(false);
    }
  };

  const handleForceRescan = async (lib: Library) => {
    setErrMsg('');
    setStatusMsg('');
    setRescanningLib(true);
    try {
      await api.scanLibrary(lib.id);
      setStatusMsg(`Started rescan for "${lib.name}"`);
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to start library rescan');
    } finally {
      setRescanningLib(false);
    }
  };

  const handleDeleteLibrary = async (lib: Library) => {
    await api.deleteLibrary(lib.id);
    if (editingLibraryId === lib.id) {
      setShowLibraryEditor(false);
      setEditingLibraryId(null);
    }
    setStatusMsg(`Deleted library "${lib.name}"`);
    await load();
  };

  const handleToggleLibrary = async (lib: Library) => {
    const nextEnabled = !lib.enabled;
    setErrMsg('');
    try {
      await api.updateLibrary({ ...lib, enabled: nextEnabled });
      if (editingLibraryId === lib.id) {
        setLibEnabled(nextEnabled);
      }
      await load();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to toggle library');
    }
  };

  const confirmEnableAutoDelete = async () => {
    if (!confirmAutoDeleteLib) return;
    await api.updateLibrary({ ...confirmAutoDeleteLib, auto_delete_failures: true });
    setConfirmAutoDeleteLib(null);
    await load();
  };

  const editingLibrary = editingLibraryId !== null ? libraries.find((l) => l.id === editingLibraryId) ?? null : null;

  return (
    <div className="space-y-6">
      {statusMsg && <p className="rounded-lg bg-sky-500/15 px-4 py-2.5 text-xs text-sky-300">{statusMsg}</p>}
      {errMsg && <p className="rounded-lg bg-rose-500/15 px-4 py-2.5 text-xs text-rose-300">{errMsg}</p>}

      {/* Top row: Profiles list, profile editor underneath */}
      {(section === 'all' || section === 'profiles') && (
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

          <div className="space-y-2">
            {profiles.length === 0 && <p className="text-xs text-neutral-500">No profiles yet. Create one below.</p>}
            {profiles.map((p) => (
              <div
                key={p.id}
                className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3 ${
                  editingProfileId === p.id ? 'border-sky-500/50 bg-sky-500/5' : 'border-neutral-800 bg-black'
                }`}
              >
                {renamingProfileId === p.id ? (
                  <div className="flex flex-1 flex-wrap items-center gap-2">
                    <input
                      id={`rename-profile-${p.id}`}
                      name={`rename-profile-${p.id}`}
                      aria-label="New profile name"
                      value={renameDraft}
                      onChange={(e) => setRenameDraft(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter') {
                          e.preventDefault();
                          void submitRenameProfile(p);
                        } else if (e.key === 'Escape') {
                          setRenamingProfileId(null);
                        }
                      }}
                      className="min-w-[160px] flex-1 rounded-md border border-neutral-700 bg-neutral-950 px-2.5 py-1 text-sm text-white"
                      autoFocus
                    />
                    <button
                      type="button"
                      onClick={() => submitRenameProfile(p)}
                      className="rounded-md bg-sky-500 px-2.5 py-1 text-xs font-medium text-slate-950 hover:bg-sky-400"
                    >
                      Save
                    </button>
                    <button
                      type="button"
                      onClick={() => setRenamingProfileId(null)}
                      className="rounded-md bg-neutral-800 px-2.5 py-1 text-xs text-neutral-300 hover:bg-neutral-700"
                    >
                      Cancel
                    </button>
                  </div>
                ) : (
                  <>
                    <div>
                      <div className="text-sm font-medium text-white">
                        {p.name} <span className="ml-1 text-xs font-normal text-neutral-500">v{p.version}</span>
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <button
                        type="button"
                        onClick={() => startRenameProfile(p)}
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
                        aria-label={`Delete ${p.name}`}
                      >
                        <Trash2 className="h-3 w-3" />
                      </button>
                    </div>
                  </>
                )}
              </div>
            ))}
          </div>
        </div>

        <div>
          {showProfileEditor && (
          <form onSubmit={handleSaveProfile} className="space-y-5 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <h2 className="text-base font-semibold text-white">
              {editingProfileId !== null ? `Edit Profile: ${profName}` : 'Create Target Profile'}
            </h2>
            <div className="flex items-center gap-2">
              <div role="group" aria-label="Profile settings mode" className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
                <button
                  type="button"
                  onClick={() => setAdvancedMode(false)}
                  className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                    !advancedMode ? 'bg-sky-500/20 text-sky-300' : 'text-neutral-400 hover:text-neutral-200'
                  }`}
                >
                  Simple
                </button>
                <button
                  type="button"
                  onClick={() => setAdvancedMode(true)}
                  className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                    advancedMode ? 'bg-sky-500/20 text-sky-300' : 'text-neutral-400 hover:text-neutral-200'
                  }`}
                >
                  Advanced
                </button>
              </div>
              <button
                type="button"
                onClick={() => setShowProfileEditor(false)}
                className="rounded-lg border border-neutral-800 bg-black px-2.5 py-1 text-xs text-neutral-400 hover:text-white"
              >
                Cancel
              </button>
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <label className="text-xs text-neutral-300">
              Profile Name
              <input value={profName} onChange={(e) => setProfName(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
            </label>
            <label className="text-xs text-neutral-300">
              Target Container
              <select value={container} onChange={(e) => setContainer(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                <option value="mkv">MKV</option>
                <option value="mp4">MP4</option>
                <option value="m4v">M4V</option>
                <option value="webm">WebM</option>
                <option value="mov">MOV</option>
                <option value="ignore">I don&apos;t care</option>
              </select>
            </label>
          </div>
          {advancedMode && (
            <div className="flex flex-wrap gap-4 text-xs text-neutral-300">
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={stripMetadata} onChange={(e) => setStripMetadata(e.target.checked)} />
                Strip Metadata Tags
              </label>
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={stripChapters} onChange={(e) => setStripChapters(e.target.checked)} />
                Strip Chapters
              </label>
            </div>
          )}

          <div className="space-y-3 border-t border-neutral-800/80 pt-4">
            <div className="text-xs font-semibold uppercase tracking-wider text-neutral-400">Video</div>
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="text-xs text-neutral-300">
                Video Codec Policy
                <select value={videoMode} onChange={(e) => setVideoMode(e.target.value as 'any_of' | 'ignore')} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                  <option value="any_of">Require Target Codec(s)</option>
                  <option value="ignore">I don&apos;t care (Copy unless scaling/HDR)</option>
                </select>
              </label>
              <label className="text-xs text-neutral-300">
                Quality Preset
                <select
                  value={qualityPreset}
                  onChange={(e) => {
                    const nextPreset = e.target.value;
                    const prevDefault = DEFAULT_MAX_BITRATE_BY_PRESET[qualityPreset] ?? '';
                    setQualityPreset(nextPreset);
                    if (maxBitrateKbps.trim() === '' || maxBitrateKbps.trim() === prevDefault) {
                      setMaxBitrateKbps(DEFAULT_MAX_BITRATE_BY_PRESET[nextPreset] ?? DEFAULT_MAX_BITRATE_BY_PRESET.balanced);
                    }
                  }}
                  className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                >
                  <option value="smaller">Smaller</option>
                  <option value="balanced">Balanced</option>
                  <option value="high_quality">High Quality</option>
                </select>
              </label>
              {videoMode === 'any_of' && (
                <div className="sm:col-span-2">
                  <span className="text-xs text-neutral-300">Accepted Video Codecs (first selected is transcode target)</span>
                  <div className="mt-1.5 flex flex-wrap gap-2">
                    {[
                      { id: 'hevc', label: 'HEVC (H.265)' },
                      { id: 'av1', label: 'AV1' },
                      { id: 'h264', label: 'H.264' },
                      { id: 'vp9', label: 'VP9' },
                    ].map((c) => {
                      const active = videoCodecs.includes(c.id);
                      return (
                        <button
                          key={c.id}
                          type="button"
                          onClick={() => toggleVideoCodec(c.id)}
                          className={`rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors ${
                            active
                              ? 'border-sky-500/50 bg-sky-500/20 text-sky-300'
                              : 'border-neutral-800 bg-black text-neutral-400 hover:text-neutral-200'
                          }`}
                        >
                          {c.label}
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}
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
                      <option value="1440">1440p</option>
                      <option value="1080">1080p</option>
                      <option value="720">720p</option>
                      <option value="480">480p</option>
                    </select>
                  )}
                </div>
              </label>
              <label className="text-xs text-neutral-300">
                HDR Handling
                <select value={hdrMode} onChange={(e) => setHdrMode(e.target.value as 'preserve' | 'tonemap_sdr' | 'ignore')} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                  <option value="preserve">Preserve HDR10</option>
                  <option value="tonemap_sdr">Tonemap HDR → SDR</option>
                  <option value="ignore">Ignore</option>
                </select>
              </label>
              {advancedMode && (
                <>
                  <label className="text-xs text-neutral-300">
                    Bit Depth (10-bit)
                    <select value={tenBit} onChange={(e) => setTenBit(e.target.value as 'auto' | 'true' | 'false')} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                      <option value="auto">Auto (Preserve / Preset)</option>
                      <option value="true">Force 10-bit</option>
                      <option value="false">Force 8-bit</option>
                    </select>
                  </label>
                  <label className="text-xs text-neutral-300">
                    CQ / CRF Override (optional)
                    <input type="number" min={0} max={51} placeholder="Auto" value={cqOverride} onChange={(e) => setCqOverride(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
                  </label>
                  <label className="text-xs text-neutral-300">
                    Encoder Preset (optional)
                    <input placeholder="e.g. p5, slow, medium" value={encoderPreset} onChange={(e) => setEncoderPreset(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
                  </label>
                  <label className="text-xs text-neutral-300">
                    Max Bitrate (kbps, 0 = unlimited)
                    <input id="profile-max-bitrate" name="profile-max-bitrate" type="number" min={0} max={200000} placeholder="0 = Unlimited" value={maxBitrateKbps} onChange={(e) => setMaxBitrateKbps(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
                  </label>
                </>
              )}
            </div>
            <label className="flex items-center gap-2 text-xs text-neutral-300">
              <input type="checkbox" checked={convertDV5} onChange={(e) => setConvertDV5(e.target.checked)} />
              Convert Dolby Vision Profile 5 to SDR for client compatibility
            </label>
          </div>

          <div className="space-y-3 border-t border-neutral-800/80 pt-4">
            <div className="text-xs font-semibold uppercase tracking-wider text-neutral-400">Audio</div>
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="text-xs text-neutral-300">
                Target Audio Codec
                <select value={audioCodec} onChange={(e) => setAudioCodec(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                  <option value="aac">AAC</option>
                  <option value="eac3">EAC3</option>
                  <option value="ac3">AC3</option>
                  <option value="opus">Opus</option>
                  <option value="flac">FLAC</option>
                  <option value="copy">Copy (No Re-encode)</option>
                  <option value="ignore">I don&apos;t care</option>
                </select>
              </label>
              {advancedMode && (
                <label className="text-xs text-neutral-300">
                  Max Audio Channels
                  <select value={audioMaxChannels} onChange={(e) => setAudioMaxChannels(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                    <option value="0">Ignore</option>
                    <option value="2">2.0 (Stereo)</option>
                    <option value="6">5.1 (6 channels)</option>
                    <option value="8">7.1 (8 channels)</option>
                  </select>
                </label>
              )}
            </div>
            <label className="block text-xs text-neutral-300">
              Keep Audio Languages (comma-separated ISO codes, blank = keep all)
              <input placeholder="e.g. eng, jpn" value={audioLangs} onChange={(e) => setAudioLangs(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
            </label>
          </div>

          <div className="space-y-3 border-t border-neutral-800/80 pt-4">
            <div className="text-xs font-semibold uppercase tracking-wider text-neutral-400">Subtitles</div>
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="text-xs text-neutral-300">
                Subtitle Policy
                <select value={subMode} onChange={(e) => setSubMode(e.target.value as 'ignore' | 'keep_langs' | 'strip_all')} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                  <option value="ignore">I don&apos;t care (Keep all)</option>
                  <option value="keep_langs">Keep Specific Languages</option>
                  <option value="strip_all">Strip All Subtitles</option>
                </select>
              </label>
              {subMode !== 'strip_all' && (
                <label className="text-xs text-neutral-300">
                  Subtitle Format
                  <select value={subFormat} onChange={(e) => setSubFormat(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white">
                    <option value="copy">Copy</option>
                    <option value="srt">SRT</option>
                    <option value="mov_text">MOV Text (MP4)</option>
                  </select>
                </label>
              )}
            </div>
            {subMode === 'keep_langs' && (
              <label className="block text-xs text-neutral-300">
                Keep Subtitle Languages (comma-separated ISO codes)
                <input placeholder="e.g. eng, jpn" value={subLangs} onChange={(e) => setSubLangs(e.target.value)} className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white" />
              </label>
            )}
          </div>

          <div className="space-y-3 border-t border-neutral-800/80 pt-4">
            <div className="text-xs font-semibold uppercase tracking-wider text-neutral-400">Guardrails</div>
            <div className="flex flex-wrap items-center gap-4 text-xs text-neutral-300">
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={requireSmaller} onChange={(e) => setRequireSmaller(e.target.checked)} />
                Enforce max output size ratio
              </label>
              {requireSmaller && (
                <label className="flex items-center gap-2">
                  Max Size Ratio (%)
                  <input type="number" min={10} max={1000} value={maxSizeRatioPct} onChange={(e) => setMaxSizeRatioPct(e.target.value)} className="w-20 rounded-lg border border-neutral-800 bg-black px-2 py-1 text-sm text-white" />
                </label>
              )}
            </div>
          </div>

          <div className="flex items-center gap-3">
            <button
              type="submit"
              disabled={savingProfile}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-sky-400 disabled:opacity-50"
            >
              {savingProfile ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
              {savingProfile ? 'Saving...' : editingProfileId !== null ? 'Save Changes' : 'Create Target Profile'}
            </button>
            <button
              type="button"
              onClick={() => setShowProfileEditor(false)}
              className="rounded-lg border border-neutral-800 bg-black px-4 py-2 text-sm font-medium text-neutral-300 hover:bg-neutral-900"
            >
              Cancel
            </button>
          </div>
        </form>
        )}
        </div>
      </div>
      )}

      {section === 'all' && <hr className="border-neutral-800/80" />}

      {/* Bottom row: Libraries list, library details editor underneath */}
      {(section === 'all' || section === 'libraries') && (
      <div className="space-y-6">
        <div className="space-y-3 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold text-white">Libraries</h2>
            <button
              type="button"
              onClick={resetLibraryToNew}
              className="inline-flex items-center gap-1 rounded-lg bg-emerald-500/20 px-3 py-1.5 text-xs font-medium text-emerald-300 hover:bg-emerald-500/30"
            >
              <Plus className="h-3.5 w-3.5" /> New Library
            </button>
          </div>

          <div className="space-y-2">
            {libraries.length === 0 && <p className="text-xs text-neutral-500">No libraries yet. Click New Library to add one.</p>}
            {libraries.map((lib) => (
              <div
                key={lib.id}
                className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3 ${
                  showLibraryEditor && editingLibraryId === lib.id
                    ? 'border-emerald-500/50 bg-emerald-500/5'
                    : 'border-neutral-800 bg-black'
                }`}
              >
                {renamingLibraryId === lib.id ? (
                  <div className="flex flex-1 flex-wrap items-center gap-2">
                    <input
                      id={`rename-library-${lib.id}`}
                      name={`rename-library-${lib.id}`}
                      aria-label="New library name"
                      value={renameLibDraft}
                      onChange={(e) => setRenameLibDraft(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter') {
                          e.preventDefault();
                          void submitRenameLibrary(lib);
                        } else if (e.key === 'Escape') {
                          setRenamingLibraryId(null);
                        }
                      }}
                      className="min-w-[160px] flex-1 rounded-md border border-neutral-700 bg-neutral-950 px-2.5 py-1 text-sm text-white"
                      autoFocus
                    />
                    <button
                      type="button"
                      onClick={() => submitRenameLibrary(lib)}
                      className="rounded-md bg-emerald-500 px-2.5 py-1 text-xs font-medium text-slate-950 hover:bg-emerald-400"
                    >
                      Save
                    </button>
                    <button
                      type="button"
                      onClick={() => setRenamingLibraryId(null)}
                      className="rounded-md bg-neutral-800 px-2.5 py-1 text-xs text-neutral-300 hover:bg-neutral-700"
                    >
                      Cancel
                    </button>
                  </div>
                ) : (
                  <>
                    <div className="flex items-center gap-3">
                      <button
                        type="button"
                        role="switch"
                        aria-checked={lib.enabled}
                        aria-label={`Toggle ${lib.name}`}
                        title={lib.enabled ? `Disable ${lib.name}` : `Enable ${lib.name}`}
                        onClick={() => handleToggleLibrary(lib)}
                        className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border transition-colors ${
                          lib.enabled
                            ? 'border-emerald-400/50 bg-emerald-500'
                            : 'border-neutral-700 bg-neutral-800'
                        }`}
                      >
                        <span
                          className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white shadow transition-transform ${
                            lib.enabled ? 'translate-x-4' : 'translate-x-0.5'
                          }`}
                        />
                      </button>
                      <div className={`text-sm font-medium ${lib.enabled ? 'text-white' : 'text-neutral-500'}`}>
                        {lib.name}
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <button
                        type="button"
                        onClick={() => setTreemapLibraryId((cur) => (cur === lib.id ? null : lib.id))}
                        className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 text-xs ${
                          treemapLibraryId === lib.id
                            ? 'bg-emerald-500/20 text-emerald-300'
                            : 'bg-neutral-800 text-neutral-300 hover:bg-neutral-700'
                        }`}
                        title="View WinDirStat-style Storage Map"
                      >
                        <LayoutGrid className="h-3 w-3" /> Storage Map
                      </button>
                      <button
                        type="button"
                        onClick={() => startRenameLibrary(lib)}
                        className="rounded-md bg-neutral-800 px-2.5 py-1 text-xs text-neutral-300 hover:bg-neutral-700"
                      >
                        Rename
                      </button>
                      <button
                        type="button"
                        onClick={() => loadLibraryIntoEditor(lib)}
                        className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2.5 py-1 text-xs text-sky-300 hover:bg-sky-500/25"
                      >
                        <Pencil className="h-3 w-3" /> Edit
                      </button>
                      <button
                        type="button"
                        onClick={() => handleDeleteLibrary(lib)}
                        className="inline-flex items-center gap-1 rounded-md bg-rose-500/15 px-2.5 py-1 text-xs text-rose-300 hover:bg-rose-500/25"
                        title="Delete Library"
                        aria-label={`Delete ${lib.name}`}
                      >
                        <Trash2 className="h-3 w-3" />
                      </button>
                    </div>
                  </>
                )}
              </div>
            ))}
          </div>
        </div>

        {treemapLibraryId !== null && (() => {
          const tLib = libraries.find((l) => l.id === treemapLibraryId);
          return tLib ? (
            <LibraryTreemap library={tLib} onClose={() => setTreemapLibraryId(null)} />
          ) : null;
        })()}

        <div>
          {showLibraryEditor && (
            <form onSubmit={handleSaveLibrary} className="space-y-4 rounded-xl border border-neutral-800/80 bg-neutral-950 p-5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h2 className="text-base font-semibold text-white">
                  {editingLibrary ? `Edit Library: ${editingLibrary.name}` : 'Add Library'}
                </h2>
                <div className="flex items-center gap-2">
                  {editingLibrary && (
                    <button
                      type="button"
                      disabled={!editingLibrary.enabled || rescanningLib}
                      title={!editingLibrary.enabled ? 'Enable this library to scan' : 'Walk library folder and enqueue pending files'}
                      onClick={() => handleForceRescan(editingLibrary)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/25 disabled:cursor-not-allowed disabled:opacity-45"
                    >
                      <RefreshCw className={`h-3.5 w-3.5 ${rescanningLib ? 'animate-spin' : ''}`} />
                      {rescanningLib ? 'Scanning...' : 'Force Rescan'}
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => setShowLibraryEditor(false)}
                    className="rounded-lg border border-neutral-800 bg-black px-2.5 py-1 text-xs text-neutral-400 hover:text-white"
                  >
                    Cancel
                  </button>
                </div>
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <label htmlFor="lib-name" className="text-xs text-neutral-300">
                  Library Name
                  <input
                    id="lib-name"
                    name="lib-name"
                    placeholder="e.g. Movies"
                    value={libName}
                    onChange={(e) => setLibName(e.target.value)}
                    className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                  />
                </label>
                <label htmlFor="lib-profile" className="text-xs text-neutral-300">
                  Target Profile
                  <select
                    id="lib-profile"
                    name="lib-profile"
                    value={selectedProfileId}
                    onChange={(e) => setSelectedProfileId(Number(e.target.value))}
                    className="mt-1 w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                  >
                    {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
                  </select>
                </label>
              </div>

              <div className="text-xs text-neutral-300">
                <label htmlFor="lib-paths" className="block">Root Path</label>
                <div className="mt-1 flex items-center gap-2">
                  <input
                    id="lib-paths"
                    name="lib-paths"
                    placeholder="/media/movies"
                    value={libPath}
                    onChange={(e) => setLibPath(e.target.value)}
                    className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                  />
                  <button
                    type="button"
                    onClick={() => setBrowseTarget('paths')}
                    aria-label="Browse library paths"
                    className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-2 text-xs text-neutral-300 hover:bg-neutral-900 hover:text-white"
                  >
                    <FolderOpen className="h-3.5 w-3.5 text-sky-400" /> Browse
                  </button>
                </div>
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div className="text-xs text-neutral-300">
                  <label htmlFor="lib-output-dir" className="block">Output Directory (optional, blank = overwrite original)</label>
                  <div className="mt-1 flex items-center gap-2">
                    <input
                      id="lib-output-dir"
                      name="lib-output-dir"
                      placeholder="Overwrite original in-place"
                      value={libOutputDir}
                      onChange={(e) => setLibOutputDir(e.target.value)}
                      className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                    />
                    <button
                      type="button"
                      onClick={() => setBrowseTarget('output')}
                      aria-label="Browse output directory"
                      className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-neutral-800 bg-black px-2.5 py-2 text-xs text-neutral-300 hover:bg-neutral-900 hover:text-white"
                    >
                      <FolderOpen className="h-3.5 w-3.5 text-sky-400" />
                    </button>
                  </div>
                </div>
                <div className="text-xs text-neutral-300">
                  <label htmlFor="lib-cache-dir" className="block">Cache Directory (optional, default /cache)</label>
                  <div className="mt-1 flex items-center gap-2">
                    <input
                      id="lib-cache-dir"
                      name="lib-cache-dir"
                      placeholder="/cache"
                      value={libCacheDir}
                      onChange={(e) => setLibCacheDir(e.target.value)}
                      className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
                    />
                    <button
                      type="button"
                      onClick={() => setBrowseTarget('cache')}
                      aria-label="Browse library cache directory"
                      className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-neutral-800 bg-black px-2.5 py-2 text-xs text-neutral-300 hover:bg-neutral-900 hover:text-white"
                    >
                      <FolderOpen className="h-3.5 w-3.5 text-sky-400" />
                    </button>
                  </div>
                </div>
              </div>

              <div className="space-y-3 rounded-lg border border-neutral-800/80 bg-black p-3.5">
                <label htmlFor="lib-enabled" className="flex items-center gap-2.5 text-xs text-neutral-200">
                  <input
                    id="lib-enabled"
                    name="lib-enabled"
                    type="checkbox"
                    checked={libEnabled}
                    onChange={(e) => setLibEnabled(e.target.checked)}
                  />
                  Enable watching &amp; automatic scanning for this library
                </label>

                <label htmlFor="lib-thorough-health-check" className="flex items-start gap-2.5 text-xs">
                  <input
                    id="lib-thorough-health-check"
                    name="lib-thorough-health-check"
                    type="checkbox"
                    checked={libThoroughHealthCheck}
                    onChange={(e) => setLibThoroughHealthCheck(e.target.checked)}
                    className="mt-0.5"
                  />
                  <span>
                    <span className="font-medium text-neutral-200">Thorough post-transcode health check</span>
                    <span className="block text-[11px] text-neutral-500">
                      Off by default. Decodes every frame of the finished output via FFmpeg before replacing the original to catch bitstream corruption.
                    </span>
                  </span>
                </label>

                {editingLibrary && (
                  <div className="border-t border-neutral-800/80 pt-3">
                    <label htmlFor="lib-autodelete" className="flex items-start gap-2.5 text-xs">
                      <input
                        id="lib-autodelete"
                        name="lib-autodelete"
                        type="checkbox"
                        checked={editingLibrary.auto_delete_failures}
                        onChange={() => {
                          if (editingLibrary.auto_delete_failures) {
                            void api.updateLibrary({ ...editingLibrary, auto_delete_failures: false }).then(load);
                          } else {
                            setConfirmAutoDeleteLib(editingLibrary);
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
                )}
              </div>

              <div className="flex items-center gap-3">
                <button
                  type="submit"
                  disabled={savingLibrary}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-emerald-400 disabled:opacity-50"
                >
                  {savingLibrary ? <Loader2 className="h-4 w-4 animate-spin" /> : editingLibrary ? <Save className="h-4 w-4" /> : <FolderPlus className="h-4 w-4" />}
                  {savingLibrary ? 'Saving...' : editingLibrary ? 'Save Library Settings' : 'Add Library'}
                </button>
                <button
                  type="button"
                  onClick={() => setShowLibraryEditor(false)}
                  className="rounded-lg border border-neutral-800 bg-black px-4 py-2 text-sm font-medium text-neutral-300 hover:bg-neutral-900"
                >
                  Cancel
                </button>
              </div>
            </form>
          )}
        </div>
      </div>
      )}

      {confirmAutoDeleteLib && (
        <div
          onClick={(e) => {
            if (e.target === e.currentTarget) setConfirmAutoDeleteLib(null);
          }}
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/85 p-4"
        >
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
      <FileBrowserModal
        open={browseTarget !== null}
        nodeId="local"
        nodeLabel="Server"
        initialPath={
          browseTarget === 'paths'
            ? libPath.trim()
            : browseTarget === 'output'
              ? libOutputDir.trim()
              : libCacheDir.trim()
        }
        title={
          browseTarget === 'paths'
            ? 'Select Library Folder'
            : browseTarget === 'output'
              ? 'Select Output Directory'
              : 'Select Cache Directory'
        }
        onSelect={(chosen) => {
          if (browseTarget === 'paths') {
            setLibPath(chosen);
          } else if (browseTarget === 'output') {
            setLibOutputDir(chosen);
          } else if (browseTarget === 'cache') {
            setLibCacheDir(chosen);
          }
        }}
        onClose={() => setBrowseTarget(null)}
      />
    </div>
  );
}
