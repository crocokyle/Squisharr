import { useEffect, useState } from 'react';
import { Check, Moon, Palette, Sun } from 'lucide-react';
import { api } from '../api';
import { applyTheme, getInitialTheme, isValidThemeId, THEMES, ThemeId } from '../utils/themes';

export function AppearanceView() {
  const [activeTheme, setActiveTheme] = useState<ThemeId>(() => getInitialTheme());
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    api.getSettings()
      .then((s) => {
        if (isValidThemeId(s.ui_theme)) {
          setActiveTheme(s.ui_theme);
          applyTheme(s.ui_theme);
        }
      })
      .catch(() => {});
  }, []);

  const selectTheme = async (id: ThemeId) => {
    setActiveTheme(id);
    applyTheme(id);
    setSaving(true);
    try {
      await api.updateSettings({ ui_theme: id });
    } catch {
      // localStorage fallback already applied
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-6">
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-start gap-3">
            <div className="rounded-lg bg-sky-500/15 p-2 text-sky-300">
              <Palette className="h-4 w-4" />
            </div>
            <div>
              <h2 className="text-sm font-semibold text-white">Appearance &amp; Themes</h2>
              <p className="mt-0.5 text-xs text-neutral-400">
                Choose a dark or light color theme for the Squisharr interface.
              </p>
            </div>
          </div>
          {saving && <span className="text-[11px] text-neutral-500">Saving...</span>}
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {THEMES.map((theme) => {
            const selected = activeTheme === theme.id;
            return (
              <button
                key={theme.id}
                type="button"
                onClick={() => selectTheme(theme.id)}
                className={`group rounded-xl border p-3.5 text-left transition-all ${
                  selected
                    ? 'border-sky-500/60 bg-sky-500/10 ring-1 ring-sky-500/40'
                    : 'border-neutral-800/80 bg-black/60 hover:border-neutral-700'
                }`}
              >
                <div
                  className="mb-3 flex h-16 flex-col justify-between rounded-lg border p-2"
                  style={{
                    backgroundColor: theme.swatches.bg,
                    borderColor: theme.swatches.border,
                  }}
                >
                  <div className="flex items-center justify-between">
                    <div
                      className="h-2.5 w-12 rounded"
                      style={{ backgroundColor: theme.swatches.accent }}
                    />
                    <div
                      className="h-2 w-2 rounded-full"
                      style={{ backgroundColor: theme.swatches.text, opacity: 0.5 }}
                    />
                  </div>
                  <div
                    className="flex items-center justify-between rounded border px-2 py-1"
                    style={{
                      backgroundColor: theme.swatches.card,
                      borderColor: theme.swatches.border,
                    }}
                  >
                    <div
                      className="h-2 w-16 rounded"
                      style={{ backgroundColor: theme.swatches.text, opacity: 0.75 }}
                    />
                    <div
                      className="h-2 w-6 rounded"
                      style={{ backgroundColor: theme.swatches.accent, opacity: 0.85 }}
                    />
                  </div>
                </div>

                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5">
                    <span className="text-xs font-semibold text-white">{theme.name}</span>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <span className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium text-neutral-400 border border-neutral-800">
                      {theme.mode === 'light' ? (
                        <Sun className="h-2.5 w-2.5 text-amber-400" />
                      ) : (
                        <Moon className="h-2.5 w-2.5 text-sky-400" />
                      )}
                      {theme.mode}
                    </span>
                    {selected && (
                      <span className="inline-flex h-4 w-4 items-center justify-center rounded-full bg-sky-500 text-slate-950">
                        <Check className="h-2.5 w-2.5 stroke-[3]" />
                      </span>
                    )}
                  </div>
                </div>
                <p className="mt-1 text-[11px] leading-snug text-neutral-400">{theme.description}</p>
              </button>
            );
          })}
        </div>
      </section>
    </div>
  );
}
