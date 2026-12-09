import { useEffect, useState } from 'react';
import { Clock } from 'lucide-react';
import { createDefaultNodeSchedule, NodeSchedule, NodeScheduleSlot, ScheduleSlotMode, WorkerCounts } from '../api';

// Display Monday..Sunday in the UI while keeping Go's time.Weekday (0=Sun..6=Sat) in data.
const DISPLAY_DAYS: { label: string; weekday: number }[] = [
  { label: 'Mon', weekday: 1 },
  { label: 'Tue', weekday: 2 },
  { label: 'Wed', weekday: 3 },
  { label: 'Thu', weekday: 4 },
  { label: 'Fri', weekday: 5 },
  { label: 'Sat', weekday: 6 },
  { label: 'Sun', weekday: 0 },
];

interface NodeScheduleGridProps {
  value: NodeSchedule;
  baseCaps: WorkerCounts;
  hasGPU: boolean;
  onChange: (next: NodeSchedule) => void;
}

export function normalizeSchedule(s?: NodeSchedule | null): NodeSchedule {
  const def = createDefaultNodeSchedule();
  if (!s) return def;
  return {
    enabled: Boolean(s.enabled),
    days: Array.from({ length: 7 }, (_, d) =>
      Array.from({ length: 24 }, (_, h) => {
        const slot = s.days?.[d]?.[h];
        if (!slot || (slot.mode !== 'off' && slot.mode !== 'custom')) {
          return { mode: 'full' };
        }
        if (slot.mode === 'off') return { mode: 'off' };
        return {
          mode: 'custom',
          gpu: Math.max(0, Number(slot.gpu ?? 0)),
          cpu: Math.max(0, Number(slot.cpu ?? 0)),
          io: Math.max(0, Number(slot.io ?? 0)),
        };
      }),
    ),
  };
}

export function NodeScheduleGrid({ value, baseCaps, hasGPU, onChange }: NodeScheduleGridProps) {
  const [brush, setBrush] = useState<ScheduleSlotMode>('off');
  const [customGPU, setCustomGPU] = useState<number>(() => Math.max(0, Math.min(1, baseCaps.gpu || 0)));
  const [customCPU, setCustomCPU] = useState<number>(() => Math.max(0, Math.min(2, baseCaps.cpu || 1)));
  const [customIO, setCustomIO] = useState<number>(() => Math.max(1, Math.min(2, baseCaps.io || 1)));
  const [painting, setPainting] = useState(false);

  useEffect(() => {
    const stop = () => setPainting(false);
    window.addEventListener('pointerup', stop);
    return () => window.removeEventListener('pointerup', stop);
  }, []);

  const makeSlot = (mode: ScheduleSlotMode): NodeScheduleSlot => {
    if (mode === 'off') return { mode: 'off' };
    if (mode === 'custom') {
      return {
        mode: 'custom',
        gpu: hasGPU ? Math.max(0, customGPU) : 0,
        cpu: Math.max(0, customCPU),
        io: Math.max(0, customIO),
      };
    }
    return { mode: 'full' };
  };

  const paintCell = (weekday: number, hour: number) => {
    const nextSlot = makeSlot(brush);
    const nextDays = value.days.map((row, d) =>
      d === weekday ? row.map((cell, h) => (h === hour ? nextSlot : cell)) : row,
    );
    onChange({ ...value, days: nextDays });
  };

  const applyPreset = (preset: 'all_active' | 'overnight_weekends' | 'all_off') => {
    const nextDays = Array.from({ length: 7 }, (_, d) =>
      Array.from({ length: 24 }, (_, h): NodeScheduleSlot => {
        if (preset === 'all_active') return { mode: 'full' };
        if (preset === 'all_off') return { mode: 'off' };
        // Overnight (23:00-07:59) & Sat/Sun All Day
        const isWeekend = d === 0 || d === 6;
        const isOvernight = h >= 23 || h < 8;
        return isWeekend || isOvernight ? { mode: 'full' } : { mode: 'off' };
      }),
    );
    onChange({ ...value, days: nextDays });
  };

  return (
    <div className="space-y-2.5 rounded-lg border border-neutral-800/80 bg-black/50 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <label className="flex items-center gap-2 text-xs font-medium text-neutral-200">
          <input
            type="checkbox"
            checked={value.enabled}
            onChange={(e) => onChange({ ...value, enabled: e.target.checked })}
            aria-label="Enable Node Schedule"
          />
          <Clock className="h-3.5 w-3.5 text-sky-400" />
          <span>Active Hours Schedule (7×24)</span>
        </label>
        <span className="text-[10px] text-neutral-400">
          Off hours drain gracefully (in-flight jobs finish).
        </span>
      </div>

      {value.enabled && (
        <div className="space-y-2.5 pt-1">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label="Schedule paint brush">
              <button
                type="button"
                onClick={() => setBrush('full')}
                className={`inline-flex items-center gap-1.5 rounded px-2 py-1 text-[11px] font-medium transition-colors ${
                  brush === 'full'
                    ? 'bg-emerald-500/25 text-emerald-200 ring-1 ring-emerald-500/50'
                    : 'bg-neutral-900 text-neutral-400 hover:text-neutral-200'
                }`}
              >
                <span className="h-2 w-2 rounded-sm bg-emerald-400" />
                Active (Full)
              </button>
              <button
                type="button"
                onClick={() => setBrush('off')}
                className={`inline-flex items-center gap-1.5 rounded px-2 py-1 text-[11px] font-medium transition-colors ${
                  brush === 'off'
                    ? 'bg-neutral-700 text-white ring-1 ring-neutral-500'
                    : 'bg-neutral-900 text-neutral-400 hover:text-neutral-200'
                }`}
              >
                <span className="h-2 w-2 rounded-sm bg-neutral-700" />
                Off (Drain)
              </button>
              <button
                type="button"
                onClick={() => setBrush('custom')}
                className={`inline-flex items-center gap-1.5 rounded px-2 py-1 text-[11px] font-medium transition-colors ${
                  brush === 'custom'
                    ? 'bg-amber-500/25 text-amber-200 ring-1 ring-amber-500/50'
                    : 'bg-neutral-900 text-neutral-400 hover:text-neutral-200'
                }`}
              >
                <span className="h-2 w-2 rounded-sm bg-amber-400" />
                Custom Limit
              </button>
            </div>

            <div className="flex flex-wrap items-center gap-1">
              <button
                type="button"
                onClick={() => applyPreset('all_active')}
                className="rounded bg-neutral-900 px-2 py-1 text-[10px] text-neutral-300 hover:bg-neutral-800"
              >
                All Active
              </button>
              <button
                type="button"
                onClick={() => applyPreset('overnight_weekends')}
                className="rounded bg-neutral-900 px-2 py-1 text-[10px] text-neutral-300 hover:bg-neutral-800"
              >
                Nights & Weekends
              </button>
              <button
                type="button"
                onClick={() => applyPreset('all_off')}
                className="rounded bg-neutral-900 px-2 py-1 text-[10px] text-neutral-300 hover:bg-neutral-800"
              >
                All Off
              </button>
            </div>
          </div>

          {brush === 'custom' && (
            <div className="flex flex-wrap items-center gap-3 rounded border border-amber-500/25 bg-amber-500/5 px-2.5 py-1.5 text-[11px] text-neutral-300">
              <span className="font-medium text-amber-300">Custom Brush Limits:</span>
              {hasGPU && (
                <label className="inline-flex items-center gap-1">
                  GPU
                  <input
                    type="number"
                    min={0}
                    max={baseCaps.gpu || 16}
                    value={customGPU}
                    onChange={(e) => setCustomGPU(Math.max(0, Number(e.target.value) || 0))}
                    className="w-12 rounded border border-neutral-800 bg-black px-1.5 py-0.5 text-center text-xs text-white"
                  />
                </label>
              )}
              <label className="inline-flex items-center gap-1">
                CPU
                <input
                  type="number"
                  min={0}
                  max={baseCaps.cpu || 64}
                  value={customCPU}
                  onChange={(e) => setCustomCPU(Math.max(0, Number(e.target.value) || 0))}
                  className="w-12 rounded border border-neutral-800 bg-black px-1.5 py-0.5 text-center text-xs text-white"
                />
              </label>
              <label className="inline-flex items-center gap-1">
                I/O
                <input
                  type="number"
                  min={0}
                  max={baseCaps.io || 64}
                  value={customIO}
                  onChange={(e) => setCustomIO(Math.max(0, Number(e.target.value) || 0))}
                  className="w-12 rounded border border-neutral-800 bg-black px-1.5 py-0.5 text-center text-xs text-white"
                />
              </label>
            </div>
          )}

          <div className="select-none overflow-x-auto">
            <div className="min-w-[460px] space-y-1">
              <div className="grid grid-cols-[36px_repeat(24,minmax(0,1fr))] gap-0.5 text-center text-[9px] text-neutral-500">
                <span />
                {Array.from({ length: 24 }, (_, h) => (
                  <span key={h}>{h % 3 === 0 ? String(h).padStart(2, '0') : ''}</span>
                ))}
              </div>
              {DISPLAY_DAYS.map(({ label, weekday }) => (
                <div key={weekday} className="grid grid-cols-[36px_repeat(24,minmax(0,1fr))] items-center gap-0.5">
                  <span className="text-[10px] font-medium text-neutral-400">{label}</span>
                  {Array.from({ length: 24 }, (_, hour) => {
                    const slot = value.days[weekday]?.[hour] ?? { mode: 'full' };
                    const bgClass =
                      slot.mode === 'off'
                        ? 'bg-neutral-900 hover:bg-neutral-700 border-neutral-800'
                        : slot.mode === 'custom'
                          ? 'bg-amber-500/45 hover:bg-amber-400/60 border-amber-500/60'
                          : 'bg-emerald-500/45 hover:bg-emerald-400/60 border-emerald-500/60';
                    const title =
                      slot.mode === 'off'
                        ? `${label} ${String(hour).padStart(2, '0')}:00 — Off (Drain)`
                        : slot.mode === 'custom'
                          ? `${label} ${String(hour).padStart(2, '0')}:00 — Custom (${slot.gpu ?? 0}G / ${slot.cpu ?? 0}C / ${slot.io ?? 0}I)`
                          : `${label} ${String(hour).padStart(2, '0')}:00 — Active (Full)`;
                    return (
                      <button
                        key={hour}
                        type="button"
                        aria-label={`${label} ${String(hour).padStart(2, '0')}:00`}
                        title={title}
                        onPointerDown={(e) => {
                          e.preventDefault();
                          setPainting(true);
                          paintCell(weekday, hour);
                        }}
                        onPointerEnter={() => {
                          if (painting) paintCell(weekday, hour);
                        }}
                        className={`h-4 rounded-[3px] border transition-colors ${bgClass}`}
                      />
                    );
                  })}
                </div>
              ))}
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
