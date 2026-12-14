import { useEffect, useState } from 'react';
import { Check } from 'lucide-react';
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
          <div>
            <h2 className="text-sm font-semibold text-white">Appearance</h2>
            <p className="mt-0.5 text-xs text-neutral-400">
              Select a dark or light surface palette for Squisharr.
            </p>
          </div>
          {saving && <span className="text-[11px] text-neutral-400">Saving...</span>}
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {THEMES.map((theme) => {
            const selected = activeTheme === theme.id;
            return (
              <button
                key={theme.id}
                type="button"
                aria-pressed={selected}
                onClick={() => selectTheme(theme.id)}
                className={`group rounded-lg border p-3.5 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-500 ${
                  selected
                    ? 'border-sky-500 bg-sky-500/10'
                    : 'border-neutral-800 bg-black/60 hover:border-neutral-700'
                }`}
              >
                <div className="mb-3 flex items-center justify-between gap-2">
                  <div
                    className="flex items-center gap-2 rounded border px-2.5 py-1.5"
                    style={{
                      backgroundColor: theme.swatches.bg,
                      borderColor: theme.swatches.border,
                    }}
                  >
                    <span
                      className="rounded px-1.5 py-0.5 text-[11px] font-semibold leading-none border"
                      style={{
                        backgroundColor: theme.swatches.card,
                        borderColor: theme.swatches.border,
                        color: theme.swatches.text,
                      }}
                    >
                      Aa
                    </span>
                    <span
                      className="h-3 w-3 rounded-sm border border-black/15"
                      style={{ backgroundColor: theme.swatches.card }}
                      title="Card surface"
                    />
                    <span
                      className="h-3 w-3 rounded-sm"
                      style={{ backgroundColor: theme.swatches.border }}
                      title="Border"
                    />
                    <span
                      className="h-3 w-3 rounded-sm"
                      style={{ backgroundColor: theme.swatches.accent }}
                      title="Accent"
                    />
                  </div>

                  {selected ? (
                    <span className="inline-flex h-5 w-5 items-center justify-center rounded-full bg-sky-500 text-slate-950">
                      <Check className="h-3 w-3 stroke-[3]" />
                    </span>
                  ) : (
                    <span className="text-[10px] font-medium uppercase tracking-wider text-neutral-400">
                      {theme.mode}
                    </span>
                  )}
                </div>

                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-white">{theme.name}</span>
                  {selected && (
                    <span className="text-[10px] font-medium uppercase tracking-wider text-sky-300">
                      {theme.mode}
                    </span>
                  )}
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
