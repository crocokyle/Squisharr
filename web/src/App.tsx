import { useEffect, useRef, useState } from 'react';
import { Activity, LogOut, Lock, Settings, Pencil, Loader2, CheckCircle2, AlertCircle, X, ArrowUpCircle, HelpCircle } from 'lucide-react';
import { api, AuthStatus, JobStatusCounts, ScanStatus } from './api';
import { Dashboard } from './components/Dashboard';
import { ActiveJobsCard, JobTabsCard } from './components/JobsView';
import { SettingsSection, SettingsView } from './components/SettingsView';
import { HistoryDrawer } from './components/HistoryDrawer';
import { MovieTriviaModal } from './components/MovieTriviaModal';
import { RunPauseControl } from './components/RunPauseControl';
import { SquisharrIcon } from './components/SquisharrIcon';
import { TriviaIcon } from './components/TriviaIcon';
import { applyTheme, getInitialTheme, isValidThemeId } from './utils/themes';

type NavTab = 'dashboard' | 'settings';

function tabFromPath(pathname: string): NavTab {
  if (
    pathname.startsWith('/settings') ||
    pathname.startsWith('/libraries') ||
    pathname.startsWith('/downloads') ||
    pathname.startsWith('/nodes')
  ) {
    return 'settings';
  }
  return 'dashboard';
}

function settingsSectionFromPath(pathname: string): SettingsSection {
  if (pathname.startsWith('/settings/libraries') || pathname.startsWith('/libraries')) return 'libraries';
  if (pathname.startsWith('/settings/nodes') || pathname.startsWith('/nodes')) return 'nodes';
  if (pathname.startsWith('/settings/downloads') || pathname.startsWith('/downloads')) return 'downloads';
  if (pathname.startsWith('/settings/subtitle-removal')) return 'subtitle-removal';
  if (pathname.startsWith('/settings/logging')) return 'logging';
  if (pathname.startsWith('/settings/appearance')) return 'appearance';
  if (pathname.startsWith('/settings/developer')) return 'developer';
  return 'profiles';
}

function pathForTab(tab: NavTab, section: SettingsSection = 'profiles'): string {
  if (tab === 'settings') return `/settings/${section}`;
  return '/';
}

export default function App() {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [authErr, setAuthErr] = useState('');

  const [tab, setTab] = useState<NavTab>(() => tabFromPath(window.location.pathname));
  const [settingsSection, setSettingsSection] = useState<SettingsSection>(() => settingsSectionFromPath(window.location.pathname));
  const [historyTarget, setHistoryTarget] = useState<{ id: number; path: string; mode: 'live' | 'test' } | null>(null);
  const [workersPaused, setWorkersPaused] = useState<boolean>(true);
  const [intelligentQueuing, setIntelligentQueuing] = useState(true);
  const [togglingIQ, setTogglingIQ] = useState(false);
  const [iqTooltipHover, setIqTooltipHover] = useState(false);
  const [iqTooltipPinned, setIqTooltipPinned] = useState(false);
  const iqTooltipRef = useRef<HTMLDivElement>(null);
  const [nodesRefreshKey, setNodesRefreshKey] = useState<number>(0);
  const [liveJobCounts, setLiveJobCounts] = useState<JobStatusCounts | undefined>();
  const [scanStatus, setScanStatus] = useState<ScanStatus | null>(null);
  const [dismissedScanAt, setDismissedScanAt] = useState<string>('');
  const [appVersion, setAppVersion] = useState<string>('');
  const [latestVersion, setLatestVersion] = useState<string>('');
  const [updateAvailable, setUpdateAvailable] = useState(false);
  const [editDashboardLayout, setEditDashboardLayout] = useState(false);
  const [triviaOpen, setTriviaOpen] = useState(false);

  const navigate = (next: NavTab, nextSection?: SettingsSection) => {
    const sec = nextSection ?? settingsSection;
    if (nextSection) setSettingsSection(nextSection);
    setTab(next);
    const targetPath = pathForTab(next, sec);
    if (window.location.pathname !== targetPath) {
      window.history.pushState({}, '', targetPath);
    }
  };

  useEffect(() => {
    const onPopState = () => {
      setTab(tabFromPath(window.location.pathname));
      setSettingsSection(settingsSectionFromPath(window.location.pathname));
    };
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, []);

  useEffect(() => {
    api.getWorkers()
      .then((w) => {
        if (typeof w.intelligent_queuing === 'boolean') {
          setIntelligentQueuing(w.intelligent_queuing);
        }
      })
      .catch(() => {});
    const onWorkersChanged = (ev: Event) => {
      const detail = (ev as CustomEvent<{ intelligent_queuing?: boolean }>).detail;
      if (detail && typeof detail.intelligent_queuing === 'boolean') {
        setIntelligentQueuing(detail.intelligent_queuing);
      }
    };
    window.addEventListener('squisharr:workers-changed', onWorkersChanged);
    return () => window.removeEventListener('squisharr:workers-changed', onWorkersChanged);
  }, []);

  useEffect(() => {
    if (!iqTooltipPinned) return;
    const onDocClick = (e: MouseEvent) => {
      if (iqTooltipRef.current && !iqTooltipRef.current.contains(e.target as Node)) {
        setIqTooltipPinned(false);
      }
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [iqTooltipPinned]);

  const checkAuth = () => {
    api.authStatus().then(setAuth).catch(() => {});
  };

  useEffect(() => {
    applyTheme(getInitialTheme());
    api.getSettings()
      .then((s) => {
        if (isValidThemeId(s.ui_theme)) {
          applyTheme(s.ui_theme);
        }
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    checkAuth();
    let retryTimer: ReturnType<typeof setTimeout> | undefined;
    const pollHealth = () =>
      api.health()
        .then((h) => {
          if (h.version) setAppVersion(h.version);
          setLatestVersion(h.latest_version || '');
          setUpdateAvailable(Boolean(h.update_available));
          if (!h.latest_version && !retryTimer) {
            retryTimer = setTimeout(() => {
              retryTimer = undefined;
              api.health()
                .then((next) => {
                  if (next.version) setAppVersion(next.version);
                  setLatestVersion(next.latest_version || '');
                  setUpdateAvailable(Boolean(next.update_available));
                })
                .catch(() => {});
            }, 3000);
          }
        })
        .catch(() => {});
    pollHealth();
    const healthTimer = setInterval(pollHealth, 60 * 1000);
    const onVisible = () => {
      if (document.visibilityState === 'visible') pollHealth();
    };
    document.addEventListener('visibilitychange', onVisible);
    const syncWorkers = () =>
      api.getWorkers().then((w) => setWorkersPaused(Boolean(w.paused))).catch(() => {});
    syncWorkers();
    const t = setInterval(syncWorkers, 5000);
    return () => {
      if (retryTimer) clearTimeout(retryTimer);
      clearInterval(healthTimer);
      document.removeEventListener('visibilitychange', onVisible);
      clearInterval(t);
    };
  }, []);

  useEffect(() => {
    if (auth?.enabled && !auth.authenticated) return;
    const pollScan = () =>
      api.getScanStatus().then((st) => setScanStatus(st)).catch(() => {});
    pollScan();
    const t = setInterval(pollScan, 1000);
    return () => clearInterval(t);
  }, [auth?.enabled, auth?.authenticated]);

  const setPaused = async (paused: boolean) => {
    const res = await api.setWorkersPaused(paused);
    setWorkersPaused(Boolean(res.paused));
    setNodesRefreshKey((k) => k + 1);
  };

  const handleLogin = async (e: React.FormEvent) => {
    e.preventDefault();
    setAuthErr('');
    try {
      await api.login(username, password);
      checkAuth();
    } catch (err) {
      setAuthErr(err instanceof Error ? err.message : 'Login failed');
    }
  };

  if (auth && auth.enabled && !auth.authenticated) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-black p-4">
        <form onSubmit={handleLogin} className="w-full max-w-sm space-y-4 rounded-2xl border border-neutral-800 bg-neutral-950 p-6 shadow-2xl">
          <div className="flex items-center gap-2 text-white">
            <Lock className="h-5 w-5 text-sky-400" />
            <h1 className="text-lg font-semibold">Squisharr Sign In</h1>
          </div>
          {authErr && <p className="rounded-lg bg-rose-500/15 px-3 py-2 text-xs text-rose-300">{authErr}</p>}
          <input
            placeholder="Username"
            value={username}
            onChange={(e) => setUsername(e.target.value)}
            className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
          />
          <input
            type="password"
            placeholder="Password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            className="w-full rounded-lg border border-neutral-800 bg-black px-3 py-2 text-sm text-white"
          />
          <button type="submit" className="w-full rounded-lg bg-sky-500 py-2 text-sm font-semibold text-slate-950 hover:bg-sky-400">
            Sign In
          </button>
        </form>
      </div>
    );
  }

  const navItems: { id: NavTab; label: string; icon: typeof Activity }[] = [
    { id: 'dashboard', label: 'Dashboard', icon: Activity },
  ];

  const openHistory = (id: number, path: string, mode: 'live' | 'test' = 'live') =>
    setHistoryTarget({ id, path, mode });

  const showScanToast =
    scanStatus &&
    (scanStatus.active || (scanStatus.done && scanStatus.updated_at !== dismissedScanAt));
  const scanPct =
    scanStatus && scanStatus.total > 0
      ? Math.min(100, Math.round((scanStatus.scanned / scanStatus.total) * 100))
      : 0;

  return (
    <div className="min-h-screen bg-black text-neutral-100">
      {showScanToast && scanStatus && (
        <div
          role="status"
          aria-live="polite"
          className="fixed bottom-4 left-1/2 z-50 w-[min(92vw,32rem)] -translate-x-1/2 rounded-xl border border-neutral-800 bg-neutral-950/95 px-4 py-3 shadow-2xl ring-1 ring-white/5 backdrop-blur-sm"
        >
          <div className="flex items-start justify-between gap-3">
            <div className="flex min-w-0 items-center gap-2.5">
              {scanStatus.active ? (
                <Loader2 className="h-4 w-4 shrink-0 animate-spin text-sky-400" />
              ) : scanStatus.error ? (
                <AlertCircle className="h-4 w-4 shrink-0 text-rose-400" />
              ) : (
                <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-400" />
              )}
              <div className="min-w-0">
                <div className="truncate text-xs font-semibold text-white">
                  {scanStatus.active
                    ? `Scanning ${scanStatus.library_name || 'library'}...`
                    : scanStatus.error
                      ? `Scan failed: ${scanStatus.library_name || 'library'}`
                      : `Scan complete: ${scanStatus.library_name || 'library'}`}
                </div>
                <div className="truncate text-[11px] text-neutral-400">
                  {scanStatus.active ? (
                    <>
                      {scanStatus.total > 0
                        ? `${scanStatus.scanned} / ${scanStatus.total} files (${scanPct}%)`
                        : `${scanStatus.scanned} files scanned`}
                      {scanStatus.queued > 0 ? ` · ${scanStatus.queued} queued` : ''}
                      {scanStatus.current_file ? ` · ${scanStatus.current_file}` : ''}
                    </>
                  ) : scanStatus.error ? (
                    scanStatus.error
                  ) : (
                    `${scanStatus.scanned} files scanned · ${scanStatus.queued} queued`
                  )}
                </div>
              </div>
            </div>
            {!scanStatus.active && (
              <button
                type="button"
                aria-label="Dismiss scan notification"
                onClick={() => setDismissedScanAt(scanStatus.updated_at)}
                className="rounded-md p-1 text-neutral-500 hover:bg-neutral-900 hover:text-white"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
          {scanStatus.active && (
            <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-neutral-800">
              <div
                className="h-full rounded-full bg-sky-500 transition-all duration-300"
                style={{ width: `${scanStatus.total > 0 ? scanPct : 100}%` }}
              />
            </div>
          )}
        </div>
      )}
      <header className="relative z-40 border-b border-neutral-800/80 bg-black/90 backdrop-blur-xs">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-4 px-6 py-3.5">
          <a
            href={pathForTab('dashboard')}
            onClick={(e) => {
              e.preventDefault();
              navigate('dashboard');
            }}
            className="flex items-center gap-3 rounded-lg transition-opacity hover:opacity-85 focus:outline-none focus-visible:ring-2 focus-visible:ring-sky-500"
          >
            <SquisharrIcon className="h-8 w-11 shrink-0" />
            <div className="flex items-center gap-2">
              <h1 className="text-base font-bold tracking-tight text-white">Squisharr</h1>
              {appVersion && (
                <span
                  title={`Squisharr v${appVersion}`}
                  className="rounded bg-neutral-900 px-1.5 py-0.5 font-mono text-[10px] font-medium text-neutral-400"
                >
                  v{appVersion}
                </span>
              )}
              {updateAvailable && latestVersion && (
                <span
                  title={`Update available: v${latestVersion} (pull latest Docker image)`}
                  className="inline-flex items-center gap-1 rounded-full border border-emerald-500/40 bg-emerald-500/15 px-2 py-0.5 font-mono text-[10px] font-medium text-emerald-300"
                >
                  <ArrowUpCircle className="h-3 w-3" />
                  <span>v{latestVersion} available</span>
                </span>
              )}
            </div>
          </a>

          <div className="flex flex-wrap items-center gap-4">
            <RunPauseControl paused={workersPaused} onSetPaused={setPaused} />
            <div ref={iqTooltipRef} className="relative inline-flex items-center gap-1.5">
              <label className="inline-flex cursor-pointer items-center gap-2 text-xs text-neutral-300 select-none">
                <button
                  type="button"
                  role="switch"
                  aria-checked={intelligentQueuing}
                  aria-label="Intelligent hardware queuing"
                  disabled={togglingIQ}
                  onClick={async () => {
                    const next = !intelligentQueuing;
                    setIntelligentQueuing(next);
                    setTogglingIQ(true);
                    try {
                      const res = await api.setIntelligentQueuing(next);
                      if (typeof res.intelligent_queuing === 'boolean') {
                        setIntelligentQueuing(res.intelligent_queuing);
                      }
                      window.dispatchEvent(new CustomEvent('squisharr:workers-changed', { detail: res }));
                    } catch {
                      setIntelligentQueuing(!next);
                    } finally {
                      setTogglingIQ(false);
                    }
                  }}
                  className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ${
                    intelligentQueuing
                      ? 'border-emerald-500/60 bg-emerald-600'
                      : 'border-neutral-700 bg-neutral-800'
                  } disabled:opacity-50`}
                >
                  <span
                    className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform ${
                      intelligentQueuing ? 'translate-x-4' : 'translate-x-0.5'
                    }`}
                  />
                </button>
                <span className="text-neutral-400 whitespace-nowrap">Intelligent hardware queuing</span>
              </label>
              <button
                type="button"
                aria-label="Intelligent hardware queuing info"
                aria-expanded={iqTooltipHover || iqTooltipPinned}
                onMouseEnter={() => setIqTooltipHover(true)}
                onMouseLeave={() => setIqTooltipHover(false)}
                onClick={() => setIqTooltipPinned((p) => !p)}
                className="inline-flex items-center justify-center rounded-full text-neutral-500 transition-colors hover:text-sky-400 focus:outline-none focus:text-sky-400"
              >
                <HelpCircle className="h-3.5 w-3.5" />
              </button>
              {(iqTooltipHover || iqTooltipPinned) && (
                <div
                  role="tooltip"
                  onMouseEnter={() => setIqTooltipHover(true)}
                  onMouseLeave={() => setIqTooltipHover(false)}
                  className="absolute left-0 top-full z-50 mt-2 w-80 rounded-xl border border-neutral-800 bg-neutral-950/95 p-3 text-xs leading-relaxed text-neutral-300 shadow-2xl ring-1 ring-white/5 backdrop-blur-sm"
                >
                  Automatically tunes each node&apos;s active workers to finish your queue as fast as possible. Squisharr watches live encoding speed, scales up when your hardware has headroom, scales back if adding a job slows things down, and mixes different task types — including CPU/GPU overflow — to keep every node busy without overloading your server. Turn off for fixed worker limits and manual queue sorting.
                </div>
              )}
            </div>
          </div>

          <nav className="flex flex-wrap items-center gap-1">
            {navItems.map(({ id, label, icon: Icon }) => (
              <a
                key={id}
                href={pathForTab(id)}
                onClick={(e) => {
                  e.preventDefault();
                  navigate(id);
                }}
                className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                  tab === id
                    ? 'bg-sky-500/20 text-sky-300'
                    : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
                }`}
              >
                <Icon className="h-3.5 w-3.5" />
                {label}
              </a>
            ))}
            <button
              type="button"
              onClick={() => setTriviaOpen(true)}
              className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                triviaOpen
                  ? 'bg-purple-500/20 text-purple-200'
                  : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
              }`}
            >
              <TriviaIcon className="h-4 w-4 shrink-0" />
              Frame Trivia
            </button>
            {tab === 'dashboard' && (
              <button
                type="button"
                onClick={() => setEditDashboardLayout((v) => !v)}
                title={editDashboardLayout ? 'Done editing layout' : 'Edit dashboard layout'}
                aria-label={editDashboardLayout ? 'Done editing layout' : 'Edit dashboard layout'}
                className={`ml-1 inline-flex items-center justify-center rounded-lg p-2 transition-colors ${
                  editDashboardLayout
                    ? 'bg-sky-500/20 text-sky-300'
                    : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
                }`}
              >
                <Pencil className="h-4 w-4" />
              </button>
            )}
            <a
              href={pathForTab('settings', settingsSection)}
              title="Settings"
              aria-label="Settings"
              onClick={(e) => {
                e.preventDefault();
                navigate('settings');
              }}
              className={`ml-1 inline-flex items-center justify-center rounded-lg p-2 transition-colors ${
                tab === 'settings'
                  ? 'bg-sky-500/20 text-sky-300'
                  : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
              }`}
            >
              <Settings className="h-4 w-4" />
            </a>
            {auth?.enabled && (
              <button
                onClick={() => api.logout().then(checkAuth)}
                className="ml-2 inline-flex items-center gap-1 rounded-lg px-2.5 py-1.5 text-xs text-neutral-400 hover:bg-neutral-900 hover:text-white"
              >
                <LogOut className="h-3.5 w-3.5" /> Logout
              </button>
            )}
          </nav>
        </div>
      </header>

      <main className="mx-auto max-w-7xl px-6 py-6">
        {tab === 'dashboard' && (
          <Dashboard
            refreshKey={nodesRefreshKey}
            editLayout={editDashboardLayout}
            onDoneEditLayout={() => setEditDashboardLayout(false)}
            onStats={(s) => { if (s.job_counts) setLiveJobCounts(s.job_counts); }}
            onNodesChange={(list) => setWorkersPaused(!list.some((n) => n.online && !n.paused))}
            activeJobsNode={<ActiveJobsCard onOpenHistory={(id, path) => openHistory(id, path, 'live')} />}
            jobTabsNode={<JobTabsCard counts={liveJobCounts} onOpenHistory={(id, path) => openHistory(id, path, 'live')} />}
          />
        )}
        {tab === 'settings' && (
          <SettingsView
            section={settingsSection}
            onSelectSection={(sec) => navigate('settings', sec)}
          />
        )}
      </main>

      <HistoryDrawer
        fileId={historyTarget?.id ?? null}
        filePath={historyTarget?.path ?? ''}
        mode={historyTarget?.mode ?? 'live'}
        onClose={() => setHistoryTarget(null)}
      />
      <MovieTriviaModal open={triviaOpen} onClose={() => setTriviaOpen(false)} />
    </div>
  );
}
