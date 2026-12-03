import { useEffect, useState } from 'react';
import { Activity, CheckCircle2, AlertCircle, Clock, Sliders, LogOut, Lock, FlaskConical } from 'lucide-react';
import { api, AuthStatus } from './api';
import { Dashboard } from './components/Dashboard';
import { JobsView } from './components/JobsView';
import { SetupWizard } from './components/SetupWizard';
import { TestMode } from './components/TestMode';
import { HistoryDrawer } from './components/HistoryDrawer';

type NavTab = 'dashboard' | 'queue' | 'active' | 'success' | 'failures' | 'setup' | 'test';

export default function App() {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [authErr, setAuthErr] = useState('');

  const [tab, setTab] = useState<NavTab>('dashboard');
  const [historyTarget, setHistoryTarget] = useState<{ id: number; path: string } | null>(null);

  const checkAuth = () => {
    api.authStatus().then(setAuth).catch(() => {});
  };

  useEffect(() => {
    checkAuth();
  }, []);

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
    { id: 'queue', label: 'Queue', icon: Clock },
    { id: 'active', label: 'Active', icon: Activity },
    { id: 'success', label: 'Success', icon: CheckCircle2 },
    { id: 'failures', label: 'Failures', icon: AlertCircle },
    { id: 'setup', label: 'Libraries & Profiles', icon: Sliders },
    { id: 'test', label: 'Test Mode', icon: FlaskConical },
  ];

  return (
    <div className="min-h-screen bg-black text-neutral-100">
      <header className="border-b border-neutral-800/80 bg-black/90 backdrop-blur-xs">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-4 px-6 py-3.5">
          <div className="flex items-center gap-3">
            <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/20 font-bold text-sky-400">
              S
            </div>
            <div>
              <h1 className="text-base font-bold tracking-tight text-white">Squisharr</h1>
              <p className="text-[11px] text-slate-400">Declarative Media Transcoder</p>
            </div>
          </div>

          <nav className="flex flex-wrap items-center gap-1">
            {navItems.map(({ id, label, icon: Icon }) => (
              <button
                key={id}
                onClick={() => setTab(id)}
                className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                  tab === id
                    ? 'bg-sky-500/20 text-sky-300'
                    : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
                }`}
              >
                <Icon className="h-3.5 w-3.5" />
                {label}
              </button>
            ))}
            {auth?.enabled && (
              <button
                onClick={() => api.logout().then(checkAuth)}
                className="ml-2 inline-flex items-center gap-1 rounded-lg px-2.5 py-1.5 text-xs text-slate-400 hover:bg-slate-800 hover:text-white"
              >
                <LogOut className="h-3.5 w-3.5" /> Logout
              </button>
            )}
          </nav>
        </div>
      </header>

      <main className="mx-auto max-w-7xl px-6 py-6">
        {tab === 'dashboard' && <Dashboard />}
        {(tab === 'queue' || tab === 'active' || tab === 'success' || tab === 'failures') && (
          <JobsView
            tab={tab}
            onOpenHistory={(id, path) => setHistoryTarget({ id, path })}
          />
        )}
        {tab === 'setup' && <SetupWizard />}
        {tab === 'test' && <TestMode />}
      </main>

      <HistoryDrawer
        fileId={historyTarget?.id ?? null}
        filePath={historyTarget?.path ?? ''}
        onClose={() => setHistoryTarget(null)}
      />
    </div>
  );
}
